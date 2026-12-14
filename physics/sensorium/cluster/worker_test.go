//go:build (darwin && cgo) || (linux && cuda && cgo)

package cluster

import (
	"context"
	"net"
	"testing"
	"time"

	capnp "capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/physics/sensorium"
	"github.com/theapemachine/nomagique/physics/sensorium/cluster/proto"
	"golang.org/x/sync/errgroup"
)

func TestWorkerService(t *testing.T) {
	Convey("WorkerService executes slab phases, P2P halos, and particle migration over Cap'n Proto RPC", t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		Reset(cancel)

		var codec WireCodec

		serveWorker := func() (proto.Worker, string, func()) {
			pb := &PeerBus{}
			peerAddr, err := pb.Start("127.0.0.1:0")
			So(err, ShouldBeNil)

			ws := &WorkerService{peer: pb}
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			So(err, ShouldBeNil)

			boot := capnp.Client(proto.Worker_ServerToClient(ws))
			var srvConn *rpc.Conn
			go func() {
				nc, aErr := lis.Accept()
				if aErr != nil {
					return
				}
				srvConn = rpc.NewConn(codec.NewTransport(nc), &rpc.Options{
					BootstrapClient: boot.AddRef(),
				})
			}()

			nc, err := net.Dial("tcp", lis.Addr().String())
			So(err, ShouldBeNil)
			cliConn := rpc.NewConn(codec.NewTransport(nc), nil)
			client := proto.Worker(cliConn.Bootstrap(ctx))

			cleanup := func() {
				capnp.Client(client).Release()
				_ = cliConn.Close()
				if srvConn != nil {
					_ = srvConn.Close()
				}
				_ = lis.Close()
				boot.Release()
				ws.Shutdown()
			}
			return client, peerAddr, cleanup
		}

		Convey("Two configured workers exchange deposit ghosts, hydro halos, and migrating particles", func() {
			w0, addr0, clean0 := serveWorker()
			Reset(clean0)
			w1, addr1, clean1 := serveWorker()
			Reset(clean1)

			cfg0 := sensorium.SlabConfig{
				Rank: 0, Ranks: 2, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
				XBegin: 0, XEnd: 4, YZBegin: 0, YZEnd: 32, Halo: 2,
			}
			cfg1 := sensorium.SlabConfig{
				Rank: 1, Ranks: 2, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
				XBegin: 4, XEnd: 8, YZBegin: 32, YZEnd: 64, Halo: 2,
			}

			for i, item := range []struct {
				w    proto.Worker
				cfg  sensorium.SlabConfig
				peer string
			}{
				{w0, cfg0, addr1},
				{w1, cfg1, addr0},
			} {
				fut, rel := item.w.Configure(ctx, func(p proto.Worker_configure_Params) error {
					sc, err := p.NewConfig()
					if err != nil {
						return err
					}
					codec.EncodeSlabConfig(sc, item.cfg)
					tp, err := p.NewTopology()
					if err != nil {
						return err
					}
					if err := tp.SetLeftAddr(item.peer); err != nil {
						return err
					}
					return tp.SetRightAddr(item.peer)
				})
				res, err := fut.Struct()
				So(err, ShouldBeNil)
				e, _ := res.Err()
				So(codec.DecodeError(e), ShouldBeNil)
				rel()
				_ = i
			}

			dx := float32(1.0 / 8.0)
			st0 := &sensorium.State{
				N: 1, Bytes: []int64{1}, Seqs: []int64{0}, TokenIDs: []int64{1}, ContentIDs: []int64{11},
				Phase: []float32{0}, Omega: []float32{1}, Energy: []float32{0.2}, Mass: []float32{1.0},
				Heat: []float32{0.9}, Amp: []float32{0.44}, Pos: []float32{3.8 * dx, 0.5, 0.5}, Vel: []float32{0.1, 0, 0},
			}
			// Seed st1 with a particle whose X already sits in slab 0 so MigrateParticles moves it to slab 0.
			st1 := &sensorium.State{
				N: 1, Bytes: []int64{2}, Seqs: []int64{1}, TokenIDs: []int64{2}, ContentIDs: []int64{22},
				Phase: []float32{0}, Omega: []float32{1}, Energy: []float32{0.3}, Mass: []float32{1.2},
				Heat: []float32{1.1}, Amp: []float32{0.55}, Pos: []float32{0.5 * dx, 0.5, 0.5}, Vel: []float32{-0.1, 0, 0},
			}
			for _, pair := range []struct {
				w  proto.Worker
				st *sensorium.State
			}{{w0, st0}, {w1, st1}} {
				fut, rel := pair.w.LoadParticles(ctx, func(p proto.Worker_loadParticles_Params) error {
					ps, err := p.NewState()
					if err != nil {
						return err
					}
					return codec.EncodeState(ps, pair.st)
				})
				res, err := fut.Struct()
				So(err, ShouldBeNil)
				e, _ := res.Err()
				So(codec.DecodeError(e), ShouldBeNil)
				rel()
			}

			// Migrate particles over P2P PeerBus: st1's particle moves to w0 -> counts become (2, 0).
			var mg errgroup.Group
			rem := make([]int32, 2)
			for idx, w := range []proto.Worker{w0, w1} {
				r := idx
				wk := w
				mg.Go(func() error {
					fut, rel := wk.MigrateParticles(ctx, func(p proto.Worker_migrateParticles_Params) error {
						p.SetTag(1)
						return nil
					})
					defer rel()
					res, err := fut.Struct()
					if err != nil {
						return err
					}
					e, _ := res.Err()
					if dErr := codec.DecodeError(e); dErr != nil {
						return dErr
					}
					rem[r] = res.Remaining()
					return nil
				})
			}
			So(mg.Wait(), ShouldBeNil)
			So(rem, ShouldResemble, []int32{2, 0})

			// Deposit + P2P right-ghost exchange + hydro interior energy must match total particle energy.
			for _, w := range []proto.Worker{w0, w1} {
				fut, rel := w.DepositMaterial(ctx, nil)
				res, err := fut.Struct()
				So(err, ShouldBeNil)
				e, _ := res.Err()
				So(codec.DecodeError(e), ShouldBeNil)
				rel()
			}

			var hg errgroup.Group
			energies := make([]float64, 2)
			for idx, w := range []proto.Worker{w0, w1} {
				r := idx
				wk := w
				hg.Go(func() error {
					fut, rel := wk.ExchangeHalo(ctx, func(p proto.Worker_exchangeHalo_Params) error {
						p.SetKind(proto.HaloKind_depositRightGhost)
						p.SetTag(2)
						return nil
					})
					defer rel()
					res, err := fut.Struct()
					if err != nil {
						return err
					}
					e, _ := res.Err()
					if dErr := codec.DecodeError(e); dErr != nil {
						return dErr
					}
					energies[r] = res.InteriorEnergy()
					return nil
				})
			}
			So(hg.Wait(), ShouldBeNil)
			So(energies[0]+energies[1], ShouldBeGreaterThan, 1.9)
		})
	})
}
