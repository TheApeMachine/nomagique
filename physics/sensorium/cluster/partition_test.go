package cluster

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/physics/sensorium"
)

func TestPartitioner(t *testing.T) {
	Convey("Partitioner builds single-rank and uneven heterogeneous multi-rank decompositions", t, func() {
		var p Partitioner

		Convey("Single-rank plan covers the full domain with zero halos", func() {
			plan, err := p.Build(8, 6, 4, []NodeSlot{
				{Endpoint: "node0:9000", Device: sensorium.Device{ID: 0, Weight: 1.0}},
			})
			So(err, ShouldBeNil)
			So(len(plan.Slabs), ShouldEqual, 1)
			So(plan.Slabs[0].XBegin, ShouldEqual, 0)
			So(plan.Slabs[0].XEnd, ShouldEqual, 8)
			So(plan.Slabs[0].YZBegin, ShouldEqual, 0)
			So(plan.Slabs[0].YZEnd, ShouldEqual, 24)
			So(plan.Slabs[0].Halo, ShouldEqual, 0)

			cfg := p.SlabConfig(plan, 0)
			So(cfg.GlobalX, ShouldEqual, 8)
			So(cfg.Ranks, ShouldEqual, 1)
			So(cfg.Halo, ShouldEqual, 0)
		})

		Convey("Uneven weights partition X-slabs with nxLocal >= 2, halo=2, and full Y-Z pencils", func() {
			plan, err := p.Build(16, 8, 8, []NodeSlot{
				{Endpoint: "mac:9000", Device: sensorium.Device{ID: 0, Weight: 1.0}, Weight: 1.0},
				{Endpoint: "cuda:9000", Device: sensorium.Device{ID: 1, Weight: 3.0}, Weight: 3.0},
				{Endpoint: "cuda:9001", Device: sensorium.Device{ID: 2, Weight: 2.0}, Weight: 2.0},
			})
			So(err, ShouldBeNil)
			So(len(plan.Slabs), ShouldEqual, 3)

			totalX := 0
			totalYZ := 0
			for r, s := range plan.Slabs {
				So(s.Rank, ShouldEqual, r)
				So(s.Halo, ShouldEqual, 2)
				width := s.XEnd - s.XBegin
				So(width, ShouldBeGreaterThanOrEqualTo, 2)
				totalX += width
				totalYZ += s.YZEnd - s.YZBegin
			}
			So(totalX, ShouldEqual, 16)
			So(totalYZ, ShouldEqual, 64)
			So(plan.Slabs[1].XEnd-plan.Slabs[1].XBegin, ShouldBeGreaterThan, plan.Slabs[0].XEnd-plan.Slabs[0].XBegin)

			dx := 1.0 / 16.0
			So(p.OwnerOf(plan, float32(0.1*dx), dx), ShouldEqual, 0)
			So(p.OwnerOf(plan, float32(-0.1*dx), dx), ShouldEqual, 2)
			lastMid := float32((float64(plan.Slabs[1].XBegin) + 0.5) * dx)
			So(p.OwnerOf(plan, lastMid, dx), ShouldEqual, 1)
		})

		Convey("Rejects empty slots or undersized X grids", func() {
			_, err := p.Build(8, 8, 8, nil)
			So(err, ShouldNotBeNil)

			_, err = p.Build(2, 8, 8, []NodeSlot{
				{Endpoint: "a", Device: sensorium.Device{ID: 0}},
				{Endpoint: "b", Device: sensorium.Device{ID: 1}},
				{Endpoint: "c", Device: sensorium.Device{ID: 2}},
			})
			So(err, ShouldNotBeNil)
		})
	})
}
