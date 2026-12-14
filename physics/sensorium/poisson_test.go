//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSlabPoisson(t *testing.T) {
	Convey("Slab Poisson FFT stages initialize, transform along Y/Z, solve pencils, and export potential gradient", t, func() {
		slab, err := NewSlab(SlabConfig{
			Rank: 0, Ranks: 1, GlobalX: 8, GlobalY: 8, GlobalZ: 8,
			XBegin: 0, XEnd: 8, YZBegin: 0, YZEnd: 64, Halo: 0,
		})
		So(err, ShouldBeNil)
		Reset(slab.Close)

		st := newState(2)
		st.ContentIDs = []int64{1, 2}
		st.Pos = []float32{0.25, 0.5, 0.5, 0.75, 0.5, 0.5}
		st.Mass = []float32{1.0, 1.0}
		st.Heat = []float32{0.5, 0.5}
		slab.LoadParticles(st)

		_, err = slab.DepositMaterial()
		So(err, ShouldBeNil)
		So(slab.ExportDual(), ShouldBeNil)

		yzSpec, err := slab.PoissonInitAndForwardYZ(0.01)
		So(err, ShouldBeNil)
		So(len(yzSpec), ShouldEqual, 8*8*8*2)

		// Single-rank transpose identity between (x, y*z) and (x, yz).
		afterX, err := slab.PoissonPencilPass(yzSpec)
		So(err, ShouldBeNil)
		So(len(afterX), ShouldEqual, len(yzSpec))
		So(slab.PoissonBackwardYZAndExport(afterX), ShouldBeNil)

		gsum, err := slab.PoissonGradAndStats(0.001)
		So(err, ShouldBeNil)
		So(gsum.FieldEnergy, ShouldNotBeZeroValue)
		So(gsum.MaxAccel, ShouldBeGreaterThan, 0)
	})
}
