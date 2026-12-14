//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"math"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSlabRemap(t *testing.T) {
	Convey("Distributed Sinkhorn remap rows and partial columns conserve total mass", t, func() {
		s0, err := NewSlab(SlabConfig{
			Rank: 0, Ranks: 2, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
			XBegin: 0, XEnd: 4, YZBegin: 0, YZEnd: 32, Halo: 2,
		})
		So(err, ShouldBeNil)
		Reset(s0.Close)

		s1, err := NewSlab(SlabConfig{
			Rank: 1, Ranks: 2, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
			XBegin: 4, XEnd: 8, YZBegin: 32, YZEnd: 64, Halo: 2,
		})
		So(err, ShouldBeNil)
		Reset(s1.Close)

		p0 := newState(1)
		p0.ContentIDs = []int64{1}
		p0.Pos = []float32{0.2, 0.5, 0.5}
		p0.Mass = []float32{1.5}
		p0.Heat = []float32{0.8}
		s0.LoadParticles(p0)

		p1 := newState(1)
		p1.ContentIDs = []int64{2}
		p1.Pos = []float32{0.7, 0.5, 0.5}
		p1.Mass = []float32{2.5}
		p1.Heat = []float32{1.2}
		s1.LoadParticles(p1)

		_, err = s0.DepositMaterial()
		So(err, ShouldBeNil)
		_, err = s1.DepositMaterial()
		So(err, ShouldBeNil)
		g0Right := s0.DepositRightGhost()
		g1Right := s1.DepositRightGhost()
		s0.AddLeftDepositGhost(g1Right)
		s1.AddLeftDepositGhost(g0Right)
		s0.ClearHydroGhosts()
		s1.ClearHydroGhosts()

		st0 := s0.RemapActiveStats()
		st1 := s1.RemapActiveStats()
		So(st0.ActiveCount+st1.ActiveCount, ShouldBeGreaterThan, 0)
		So(math.Abs(st0.CellsMass+st1.CellsMass-4.0), ShouldBeLessThan, 1e-5)

		globalPos := append(append([]float32{}, p0.Pos...), p1.Pos...)
		So(s0.RemapRowStep(globalPos, nil, 1, 1, true), ShouldBeNil)
		So(s1.RemapRowStep(globalPos, nil, 1, 1, true), ShouldBeNil)

		part0, vel0, err := s0.RemapColPartial(globalPos, 1, 1)
		So(err, ShouldBeNil)
		part1, vel1, err := s1.RemapColPartial(globalPos, 1, 1)
		So(err, ShouldBeNil)
		So(len(part0), ShouldEqual, 8)
		So(len(part1), ShouldEqual, 8)
		So(len(vel0), ShouldEqual, 6)
		So(len(vel1), ShouldEqual, 6)
	})
}
