//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSlabWave(t *testing.T) {
	Convey("Slab coherence accumulates, steps GPE, projects spatial wave, and updates phases", t, func() {
		slab, err := NewSlab(SlabConfig{
			Rank: 0, Ranks: 1, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
			XBegin: 0, XEnd: 8, YZBegin: 0, YZEnd: 64, Halo: 0,
		})
		So(err, ShouldBeNil)
		Reset(slab.Close)

		st := newState(2)
		st.ContentIDs = []int64{10, 20}
		st.Pos = []float32{0.25, 0.5, 0.5, 0.75, 0.5, 0.5}
		st.Mass = []float32{1.0, 1.0}
		st.Heat = []float32{0.4, 0.6}
		st.Energy = []float32{0.2, 0.3}
		st.Omega = []float32{-1.0, 1.0}
		slab.LoadParticles(st)

		cands := slab.TopAnchorCandidates()
		So(len(cands), ShouldEqual, 2)

		anchors := GlobalAnchors{
			UniquePos:        []float32{0.25, 0.5, 0.5, 0.75, 0.5, 0.5},
			UniqueCohPos:     []float32{0.25, 0.5, 0.5, 0.75, 0.5, 0.5},
			UniqueContentIDs: []int64{10, 20},
			ModeSlot:         make([]int32, 8*modeAnchors),
			ModeWeight:       make([]float32, 8*modeAnchors),
		}
		for i := range anchors.ModeSlot {
			anchors.ModeSlot[i] = -1
		}
		anchors.ModeSlot[cands[0].Mode*modeAnchors] = 0
		anchors.ModeWeight[cands[0].Mode*modeAnchors] = cands[0].Amp

		acc, err := slab.CoherenceAccumulate(0.005, 0.05, anchors)
		So(err, ShouldBeNil)
		gpe, err := slab.CoherenceGPEAndReciprocal(0.005, acc.RawWords, 0.05, anchors, 1)
		So(err, ShouldBeNil)
		So(len(gpe.LocalPotential), ShouldEqual, 8)
		So(len(gpe.ReactionForce), ShouldEqual, 6)
		So(slab.CoherenceCommit(0.005, gpe.LocalPotential, gpe.ReactionForce, 0.05, anchors, true), ShouldBeNil)
		So(slab.ProjectSpatialWave(2, 0.05, anchors), ShouldBeNil)
	})
}
