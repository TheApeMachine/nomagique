//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"math"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSlabParity(t *testing.T) {
	Convey("Two padded slabs exchange hydro halos and match single workspace hydro advance", t, func() {
		ref, err := newWorkspace(8, 8, 8)
		So(err, ShouldBeNil)
		Reset(ref.Close)

		s0, err := NewSlab(SlabConfig{
			Rank: 0, Ranks: 2, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
			XBegin: 0, XEnd: 5, YZBegin: 0, YZEnd: 32, Halo: 2,
		})
		So(err, ShouldBeNil)
		Reset(s0.Close)

		s1, err := NewSlab(SlabConfig{
			Rank: 1, Ranks: 2, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
			XBegin: 5, XEnd: 8, YZBegin: 32, YZEnd: 64, Halo: 2,
		})
		So(err, ShouldBeNil)
		Reset(s1.Close)

		dx := 1.0 / 8.0
		p0 := newState(1)
		p0.ContentIDs = []int64{1}
		p0.Pos = []float32{float32(4.7 * dx), 0.5, 0.5} // near boundary X=5!
		p0.Vel = []float32{0.4, -0.2, 0.1}
		p0.Mass = []float32{1.2}
		p0.Heat = []float32{0.9}
		p0.Energy = []float32{0.2}

		p1 := newState(1)
		p1.ContentIDs = []int64{2}
		p1.Pos = []float32{float32(5.2 * dx), 0.5, 0.5}
		p1.Vel = []float32{-0.3, 0.25, -0.1}
		p1.Mass = []float32{1.4}
		p1.Heat = []float32{1.1}
		p1.Energy = []float32{0.3}

		all := newState(2)
		all.ContentIDs = []int64{1, 2}
		all.Pos = append(append([]float32{}, p0.Pos...), p1.Pos...)
		all.Vel = append(append([]float32{}, p0.Vel...), p1.Vel...)
		all.Mass = append(append([]float32{}, p0.Mass...), p1.Mass...)
		all.Heat = append(append([]float32{}, p0.Heat...), p1.Heat...)
		all.Energy = append(append([]float32{}, p0.Energy...), p1.Energy...)

		ref.loadState(all)
		s0.LoadParticles(p0)
		s1.LoadParticles(p1)

		So(ref.depositDual(), ShouldBeNil)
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
		So(s0.ExportDual(), ShouldBeNil)
		So(s1.ExportDual(), ShouldBeNil)

		// Exchange 2-cell hydro halos between slabs.
		s0.ApplyHydroHalo(0, 0, s1.HydroBoundary(0, 1))
		s0.ApplyHydroHalo(0, 1, s1.HydroBoundary(0, 0))
		s1.ApplyHydroHalo(0, 0, s0.HydroBoundary(0, 1))
		s1.ApplyHydroHalo(0, 1, s0.HydroBoundary(0, 0))

		dt := float32(0.005)
		So(ref.gasDual(dt), ShouldBeNil)

		So(s0.HydroStage1(dt), ShouldBeNil)
		So(s1.HydroStage1(dt), ShouldBeNil)
		s0.ApplyHydroHalo(1, 0, s1.HydroBoundary(1, 1))
		s0.ApplyHydroHalo(1, 1, s1.HydroBoundary(1, 0))
		s1.ApplyHydroHalo(1, 0, s0.HydroBoundary(1, 1))
		s1.ApplyHydroHalo(1, 1, s0.HydroBoundary(1, 0))

		g0, err := s0.HydroStage2AndBudget(dt)
		So(err, ShouldBeNil)
		g1, err := s1.HydroStage2AndBudget(dt)
		So(err, ShouldBeNil)
		So(s0.ExportDual(), ShouldBeNil)
		So(s1.ExportDual(), ShouldBeNil)

		So(g0.EnergyAfter+g1.EnergyAfter, ShouldAlmostEqual, ref.health.Gas.Total+sumHydroEnergy(ref.hydro.Float32Slice(), dx)-ref.health.Gas.Total, 1e-5)
		So(math.Abs(g0.EnergyAfter+g1.EnergyAfter-sumHydroEnergy(ref.hydro.Float32Slice(), dx)), ShouldBeLessThan, 1e-6)
		So(math.Abs(g0.ViscousToHeat+g1.ViscousToHeat-ref.health.Sources.ViscousToHeat), ShouldBeLessThan, 1e-7)
	})
}
