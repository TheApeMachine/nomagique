//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSlabCheckpoint(t *testing.T) {
	Convey("slabCheckpoint restores GPU fields, particles, and metadata after migration/mutation", t, func() {
		slab, err := NewSlab(SlabConfig{
			Rank: 0, Ranks: 2, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
			XBegin: 0, XEnd: 4, YZBegin: 0, YZEnd: 32, Halo: 2,
		})
		So(err, ShouldBeNil)
		Reset(slab.Close)

		st := newState(2)
		st.ContentIDs = []int64{101, 102}
		st.Pos = []float32{0.1, 0.2, 0.3, 0.3, 0.4, 0.5}
		st.Mass = []float32{1.0, 2.0}
		st.Heat = []float32{0.5, 0.6}
		st.Energy = []float32{0.1, 0.2}
		st.Omega = []float32{0.3, 0.4}
		slab.LoadParticles(st)

		_, err = slab.DepositMaterial()
		So(err, ShouldBeNil)
		slab.CaptureCheckpoint(0)

		extra := newState(1)
		extra.ContentIDs = []int64{999}
		extra.Pos = []float32{0.2, 0.5, 0.5}
		extra.Mass = []float32{3.0}
		extra.Heat = []float32{0.9}
		slab.AbsorbParticles(extra)
		So(slab.ParticleCount(), ShouldEqual, 3)

		slab.RestoreCheckpoint(0)
		So(slab.ParticleCount(), ShouldEqual, 2)
		So(slab.StoreParticles().ContentIDs, ShouldResemble, []int64{101, 102})

		allocs := testing.AllocsPerRun(5, func() {
			slab.CaptureCheckpoint(1)
		})
		So(allocs, ShouldEqual, 0)
	})
}
