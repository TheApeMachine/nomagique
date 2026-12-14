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
)

func TestNodeDaemon(t *testing.T) {
	Convey("NodeDaemon discovers GPUs, exposes virtual weighted slots, and spawns workers over Cap'n Proto", t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		Reset(cancel)

		var codec WireCodec
		daemon := &NodeDaemon{}
		addr, err := daemon.Start(NodeConfig{
			BindAddr:            "127.0.0.1:0",
			AllowVirtualDevices: true,
			VirtualDeviceCount:  2,
			Weights:             []float64{1.0, 2.0},
		})
		So(err, ShouldBeNil)
		So(addr, ShouldNotBeEmpty)
		Reset(func() { _ = daemon.Close() })

		nc, err := net.Dial("tcp", addr)
		So(err, ShouldBeNil)
		cliConn := rpc.NewConn(codec.NewTransport(nc), nil)
		Reset(func() { _ = cliConn.Close() })

		mgr := proto.NodeManager(cliConn.Bootstrap(ctx))
		Reset(func() { capnp.Client(mgr).Release() })

		lfut, lrel := mgr.ListDevices(ctx, nil)
		lres, err := lfut.Struct()
		So(err, ShouldBeNil)
		devs, err := lres.Devices()
		So(err, ShouldBeNil)
		So(devs.Len(), ShouldBeGreaterThanOrEqualTo, 2)
		So(devs.At(0).Weight(), ShouldEqual, 1.0)
		So(devs.At(1).Weight(), ShouldEqual, 2.0)
		dev0ID := devs.At(0).Id()
		dev1ID := devs.At(1).Id()
		lrel()

		sfut, srel := mgr.SpawnWorker(ctx, func(p proto.NodeManager_spawnWorker_Params) error {
			p.SetDeviceID(dev1ID)
			sc, err := p.NewConfig()
			if err != nil {
				return err
			}
			codec.EncodeSlabConfig(sc, sensorium.SlabConfig{
				DeviceID: int(dev1ID),
				Rank:     0, Ranks: 1,
				GlobalX: 8, GlobalY: 8, GlobalZ: 8,
				XBegin: 0, XEnd: 8, YZBegin: 0, YZEnd: 64,
			})
			return nil
		})
		sres, err := sfut.Struct()
		So(err, ShouldBeNil)
		se, _ := sres.Err()
		So(codec.DecodeError(se), ShouldBeNil)
		peerAddr, err := sres.PeerAddr()
		So(err, ShouldBeNil)
		So(peerAddr, ShouldNotBeEmpty)
		worker := sres.Worker().AddRef()
		srel()
		Reset(func() { capnp.Client(worker).Release() })

		cfut, crel := worker.Configure(ctx, func(p proto.Worker_configure_Params) error {
			sc, err := p.NewConfig()
			if err != nil {
				return err
			}
			codec.EncodeSlabConfig(sc, sensorium.SlabConfig{
				DeviceID: int(dev1ID),
				Rank:     0, Ranks: 1,
				GlobalX: 8, GlobalY: 8, GlobalZ: 8,
				XBegin: 0, XEnd: 8, YZBegin: 0, YZEnd: 64,
			})
			tp, err := p.NewTopology()
			if err != nil {
				return err
			}
			if err := tp.SetLeftAddr(peerAddr); err != nil {
				return err
			}
			return tp.SetRightAddr(peerAddr)
		})
		cres, err := cfut.Struct()
		So(err, ShouldBeNil)
		ce, _ := cres.Err()
		So(codec.DecodeError(ce), ShouldBeNil)
		crel()

		_ = dev0ID
	})
}
