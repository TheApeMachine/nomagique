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
		var bank spectralHeadBank
		initialH := 0.0
		for head := range spectralHeads {
			re := fluid.psiRealHeads[head].Float32Slice()[:modes]
			im := fluid.psiImagHeads[head].Float32Slice()[:modes]
			pot := fluid.previousPotential[head*modes : (head+1)*modes]
			e, err := spectralGeometryEnergy(re, im, pot, metric, dw, hbar, bank.massEff(head, massEff), gInt, 0)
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
				e, err := spectralGeometryEnergy(re, im, pot, metric, dw, hbar, bank.massEff(head, massEff), gInt, 0)
				So(err, ShouldBeNil)
				totalH += e.total()
			}
			accountedH := s.CoherencePotentialWork + s.ConservativeWaveError + s.CoherenceDampingWork + s.CoherenceDriveWork
			So(math.Abs((totalH-initialH)-accountedH), ShouldBeLessThan, 1e-4)
		})
	})

	Convey("Zero-initialized spectral heads combine constructively as a multi-timescale bank", t, func() {
		fluid := remapWorkspace(t, 8, 6)
		manifold := &Manifold{work: fluid}
		modes := fluid.domain.MaxModes
		metric := make([]float32, modes)
		for i := range modes {
			metric[i] = 1
		}
		So(manifold.SetSpectralGeometry(make([]float32, modes), metric), ShouldBeNil)
		for i := range fluid.particles {
			fluid.heat.Float32Slice()[i] = 1.0
			fluid.oscEnergy.Float32Slice()[i] = 1.0
			fluid.amp.Float32Slice()[i] = 1.0
			fluid.omega.Float32Slice()[i] = float32(i)*0.5 - 1.5
			fluid.phase.Float32Slice()[i] = float32(i) * 0.25
		}
		fluid.seedModeAnchors()
		for range 3 {
			So(fluid.waveStep(), ShouldBeNil)
		}

		meanRe := fluid.psiModeReal.Float32Slice()[:modes]
		meanIm := fluid.psiModeImag.Float32Slice()[:modes]
		meanMag2 := 0.0
		for i := range modes {
			meanMag2 += float64(meanRe[i])*float64(meanRe[i]) + float64(meanIm[i])*float64(meanIm[i])
		}
		headNorm := func(head int) float64 {
			re := fluid.psiRealHeads[head].Float32Slice()[:modes]
			im := fluid.psiImagHeads[head].Float32Slice()[:modes]
			sum := 0.0
			for i := range modes {
				sum += float64(re[i])*float64(re[i]) + float64(im[i])*float64(im[i])
			}
			return sum
		}
		So(meanMag2, ShouldBeGreaterThan, 1e-6)
		So(headNorm(0), ShouldBeGreaterThan, headNorm(spectralHeads-1))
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

	Convey("Offender key packing deterministically selects the lowest particle index under contention", t, func() {
		const n = 256
		fluid := remapWorkspace(t, 8, n)
		modes := int(fluid.domain.MaxModes)
		heat := fluid.coherence.headHeat[0]
		heatSlice := heat.Float32Slice()[:n]
		phase := fluid.phase.Float32Slice()[:n]
		omega := fluid.omega.Float32Slice()[:n]
		amp := fluid.amp.Float32Slice()[:n]
		pos := fluid.pos.Float32Slice()[:3*n]

		targetMode := modes / 2
		targetOmega := fluid.omegaLattice.Float32Slice()[targetMode]
		for i := range n {
			heatSlice[i] = 10.0
			phase[i] = 0.25
			omega[i] = targetOmega
			amp[i] = 1.0
			pos[3*i+0] = 0.5
			pos[3*i+1] = 0.5
			pos[3*i+2] = 0.5
		}
		fluid.seedModeAnchors()

		for range 5 {
			for i := range n {
				heatSlice[i] = 10.0
			}
			fluid.coherence.accums[0].Zero()
			fluid.engine.CoherenceAccumulateForces(
				fluid.phase, fluid.omega, fluid.amp, fluid.pos,
				fluid.omegaLattice, fluid.gateWidth, fluid.anchorIdx, fluid.anchorWeight,
				fluid.coherence.accums[0], fluid.binStarts, fluid.binnedIdx, fluid.binParams,
				modes, heat, n, fluid.numCarriers, modes,
				0.001, float32(fluid.rates.metabolicRate),
				float32(fluid.domain.linewidthMin()), float32(fluid.domain.linewidthMax()),
				0, 0.1,
			)
			fluid.engine.Synchronize()
			words := fluid.coherence.accums[0].UInt32Slice()
			offenderIdxInv := words[targetMode*8+6]
			scoreU32 := words[targetMode*8+7]
			So(scoreU32, ShouldBeGreaterThan, uint32(0))
			So(^offenderIdxInv, ShouldEqual, uint32(0))
		}
	})
}
