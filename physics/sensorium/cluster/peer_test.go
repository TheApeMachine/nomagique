package cluster

import (
	"context"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/physics/sensorium"
	"github.com/theapemachine/nomagique/physics/sensorium/cluster/proto"
	"golang.org/x/sync/errgroup"
)

func TestPeerBus(t *testing.T) {
	Convey("PeerBus exchanges halos, deposit ghosts, and particles without collisions across 2-rank and 3-rank rings", t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		Reset(cancel)

		Convey("2-rank wrap ring uses symmetric same-peer connections cleanly", func() {
			p0 := &PeerBus{}
			p1 := &PeerBus{}
			addr0, err := p0.Start("127.0.0.1:0")
			So(err, ShouldBeNil)
			Reset(func() { _ = p0.Close() })

			addr1, err := p1.Start("127.0.0.1:0")
			So(err, ShouldBeNil)
			Reset(func() { _ = p1.Close() })

			So(p0.Configure(ctx, 0, 2, addr1, addr1), ShouldBeNil)
			So(p1.Configure(ctx, 1, 2, addr0, addr0), ShouldBeNil)

			var g errgroup.Group
			var left0, right0, left1, right1 []float32
			g.Go(func() error {
				var exErr error
				left0, right0, exErr = p0.ExchangeHalo(ctx, proto.HaloKind_hydro, 7, []float32{1, 2}, []float32{3, 4})
				return exErr
			})
			g.Go(func() error {
				var exErr error
				left1, right1, exErr = p1.ExchangeHalo(ctx, proto.HaloKind_hydro, 7, []float32{10, 20}, []float32{30, 40})
				return exErr
			})
			So(g.Wait(), ShouldBeNil)
			So(left0, ShouldResemble, []float32{30, 40})
			So(right0, ShouldResemble, []float32{10, 20})
			So(left1, ShouldResemble, []float32{3, 4})
			So(right1, ShouldResemble, []float32{1, 2})

			var depG errgroup.Group
			var dep0, dep1 []float32
			depG.Go(func() error {
				var exErr error
				dep0, exErr = p0.ExchangeDepositRight(ctx, 8, []float32{5, 6})
				return exErr
			})
			depG.Go(func() error {
				var exErr error
				dep1, exErr = p1.ExchangeDepositRight(ctx, 8, []float32{50, 60})
				return exErr
			})
			So(depG.Wait(), ShouldBeNil)
			So(dep0, ShouldResemble, []float32{50, 60})
			So(dep1, ShouldResemble, []float32{5, 6})
		})

		Convey("3-rank ring routes left/right halos and migrating particles to distinct neighbors", func() {
			buses := []*PeerBus{{}, {}, {}}
			addrs := make([]string, 3)
			for i, b := range buses {
				addr, err := b.Start("127.0.0.1:0")
				So(err, ShouldBeNil)
				addrs[i] = addr
				bus := b
				Reset(func() { _ = bus.Close() })
			}
			for i, b := range buses {
				left := addrs[(i+2)%3]
				right := addrs[(i+1)%3]
				So(b.Configure(ctx, i, 3, left, right), ShouldBeNil)
			}

			var g errgroup.Group
			inLeft := make([]*sensorium.State, 3)
			inRight := make([]*sensorium.State, 3)
			for r := range 3 {
				rank := r
				g.Go(func() error {
					lo := &sensorium.State{N: 1, ContentIDs: []int64{int64(100 + rank)}, Pos: []float32{0.1, 0.2, 0.3}, Vel: []float32{1, 0, 0}, Mass: []float32{1}, Heat: []float32{1}, Energy: []float32{0.5}, Phase: []float32{0}, Omega: []float32{1}, Amp: []float32{0.7}}
					ro := &sensorium.State{N: 1, ContentIDs: []int64{int64(200 + rank)}, Pos: []float32{0.9, 0.2, 0.3}, Vel: []float32{-1, 0, 0}, Mass: []float32{1}, Heat: []float32{1}, Energy: []float32{0.5}, Phase: []float32{0}, Omega: []float32{1}, Amp: []float32{0.7}}
					var exErr error
					inLeft[rank], inRight[rank], exErr = buses[rank].ExchangeParticles(ctx, 11, lo, ro)
					return exErr
				})
			}
			So(g.Wait(), ShouldBeNil)
			So(inLeft[0].ContentIDs, ShouldResemble, []int64{202})
			So(inRight[0].ContentIDs, ShouldResemble, []int64{101})
			So(inLeft[1].ContentIDs, ShouldResemble, []int64{200})
			So(inRight[1].ContentIDs, ShouldResemble, []int64{102})
			So(inLeft[2].ContentIDs, ShouldResemble, []int64{201})
			So(inRight[2].ContentIDs, ShouldResemble, []int64{100})
		})
	})
}
