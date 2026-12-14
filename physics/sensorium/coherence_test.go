//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"math"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestCoherenceBatch(t *testing.T) {
	Convey("Given an initialized workspace with external spectral potential and positive metric", t, func() {
		fluid := remapWorkspace(t, 8, 4)
		manifold := &Manifold{work: fluid}
		modes := fluid.domain.MaxModes
		potential := make([]float32, modes)
		metric := make([]float32, modes)
		for i := range modes {
			potential[i] = 0.05 * float32(math.Cos(float64(i)*0.5))
			metric[i] = 0.85 + 0.1*float32(i%4)
		}
		So(manifold.SetSpectralGeometry(potential, metric), ShouldBeNil)

		for i := range fluid.particles {
			fluid.oscEnergy.Float32Slice()[i] = 1.0
			fluid.amp.Float32Slice()[i] = 1.0
			fluid.omega.Float32Slice()[i] = float32(i) - 1.5
			fluid.phase.Float32Slice()[i] = float32(i) * 0.4
		}
		fluid.psiRealHeads[0].Float32Slice()[modes/2] = 0.5
		fluid.psiImagHeads[2].Float32Slice()[modes/3] = 0.25

		dw := fluid.domain.binWidth()
		hbar := fluid.physics.Units.Hbar
		gInt := fluid.rates.gInteraction
		initialH := 0.0
		for head := range spectralHeads {
			re := fluid.psiRealHeads[head].Float32Slice()[:modes]
			im := fluid.psiImagHeads[head].Float32Slice()[:modes]
			pot := fluid.previousPotential[head*modes : (head+1)*modes]
			e, err := spectralGeometryEnergy(re, im, pot, metric, dw, hbar, massEff, gInt, 0)
			So(err, ShouldBeNil)
			initialH += e.total()
		}

		fluid.seedModeAnchors()
		So(fluid.waveStep(), ShouldBeNil)

		Convey("Wave Hamiltonian sources balance the total spectral energy change across heads", func() {
			s := fluid.health.Sources
			So(fluid.health.IsFinite(), ShouldBeTrue)
			So(fluid.health.Wave.Norm, ShouldBeGreaterThan, 0)
			So(s.CouplingHeatExport, ShouldBeGreaterThanOrEqualTo, 0)

			totalH := 0.0
			for head := range spectralHeads {
				re := fluid.psiRealHeads[head].Float32Slice()[:modes]
				im := fluid.psiImagHeads[head].Float32Slice()[:modes]
				pot := fluid.previousPotential[head*modes : (head+1)*modes]
				e, err := spectralGeometryEnergy(re, im, pot, metric, dw, hbar, massEff, gInt, 0)
				So(err, ShouldBeNil)
				totalH += e.total()
			}
			accountedH := s.CoherencePotentialWork + s.ConservativeWaveError + s.CoherenceDampingWork + s.CoherenceDriveWork
			So(math.Abs((totalH-initialH)-accountedH), ShouldBeLessThan, 1e-4)
		})
	})

	Convey("Zero-allocation coherence step after warmup", t, func() {
		fluid := remapWorkspace(t, 8, 8)
		for i := range fluid.particles {
			fluid.oscEnergy.Float32Slice()[i] = 1.0
			fluid.amp.Float32Slice()[i] = 1.0
			fluid.omega.Float32Slice()[i] = float32(i)*0.5 - 2.0
		}
		fluid.seedModeAnchors()
		So(fluid.waveStep(), ShouldBeNil)

		allocs := testing.AllocsPerRun(5, func() {
			if err := fluid.waveStep(); err != nil {
				t.Fatal(err)
			}
		})
		So(allocs, ShouldEqual, 0)
	})
}
