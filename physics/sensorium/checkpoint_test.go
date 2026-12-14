//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestCheckpointStack(t *testing.T) {
	Convey("Given a workspace with resident particles and wave fields", t, func() {
		fluid := remapWorkspace(t, 8, 4)
		fluid.waveProjectionReady = true
		fluid.rngSeed = 42
		fluid.physicalTime = 0.25
		fluid.lastPhaseRate = 1.5
		fluid.previousPotential[0] = 0.75
		fluid.psiRe.Float32Slice()[3] = 2.5
		fluid.psiIm.Float32Slice()[3] = -1.25
		fluid.psiModeReal.Float32Slice()[2] = 0.5
		fluid.psiModeImag.Float32Slice()[2] = 0.25
		fluid.psiRealHeads[1].Float32Slice()[4] = 1.1
		fluid.psiImagHeads[1].Float32Slice()[4] = -0.9
		fluid.coherencePosition.Float32Slice()[0] = 0.4
		fluid.pilotPrevious.Float32Slice()[1] = 0.2
		fluid.phasePrior.Float32Slice()[0] = -0.3
		fluid.oscEnergy.Float32Slice()[0] = 1.6
		fluid.phase.Float32Slice()[0] = 0.8
		fluid.amp.Float32Slice()[0] = 1.26

		origHydro := append([]float32(nil), fluid.hydro.Float32Slice()...)
		origRho := append([]float32(nil), fluid.rho.Float32Slice()...)
		origPos := append([]float32(nil), fluid.pos.Float32Slice()[:12]...)
		origVel := append([]float32(nil), fluid.vel.Float32Slice()[:12]...)
		origHeat := append([]float32(nil), fluid.heat.Float32Slice()[:4]...)

		Convey("Rollback restores mutated state, scalars, and exported primitives", func() {
			rollback := fluid.checkpoints.beginStep(fluid)
			macroRollback := fluid.checkpoints.capture(fluid)
			So(fluid.checkpoints.macroIdx, ShouldEqual, 0)

			// Mutate fields and scalars, forcing attempt capture into slot 2.
			fluid.checkpoints.invalidate()
			fluid.hydro.Float32Slice()[0] = 555
			attemptRollback := fluid.checkpoints.capture(fluid)

			fluid.hydro.Float32Slice()[0] = 999
			fluid.rho.Float32Slice()[0] = 999
			fluid.pos.Float32Slice()[0] = 0.99
			fluid.vel.Float32Slice()[0] = 88
			fluid.heat.Float32Slice()[0] = 77
			fluid.psiRe.Float32Slice()[3] = 0
			fluid.psiIm.Float32Slice()[3] = 0
			fluid.psiModeReal.Float32Slice()[2] = 0
			fluid.psiRealHeads[1].Float32Slice()[4] = 0
			fluid.rngSeed = 999
			fluid.physicalTime = 9.9
			fluid.lastPhaseRate = 9.9
			fluid.previousPotential[0] = 9.9
			fluid.waveProjectionReady = false

			attemptRollback()
			So(fluid.hydro.Float32Slice()[0], ShouldEqual, float32(555))

			macroRollback()
			rollback()
			fluid.checkpoints.endStep()

			So(fluid.hydro.Float32Slice(), ShouldResemble, origHydro)
			So(fluid.rho.Float32Slice(), ShouldResemble, origRho)
			So(fluid.pos.Float32Slice()[:12], ShouldResemble, origPos)
			So(fluid.vel.Float32Slice()[:12], ShouldResemble, origVel)
			So(fluid.heat.Float32Slice()[:4], ShouldResemble, origHeat)
			So(fluid.psiRe.Float32Slice()[3], ShouldEqual, float32(2.5))
			So(fluid.psiIm.Float32Slice()[3], ShouldEqual, float32(-1.25))
			So(fluid.psiModeReal.Float32Slice()[2], ShouldEqual, float32(0.5))
			So(fluid.psiRealHeads[1].Float32Slice()[4], ShouldEqual, float32(1.1))
			So(fluid.rngSeed, ShouldEqual, uint32(42))
			So(fluid.physicalTime, ShouldEqual, 0.25)
			So(fluid.lastPhaseRate, ShouldEqual, 1.5)
			So(fluid.previousPotential[0], ShouldEqual, float32(0.75))
			So(fluid.waveProjectionReady, ShouldBeTrue)
		})

		Convey("Unprojected wave fields are zeroed when rolling back before waveReady", func() {
			fluid.waveProjectionReady = false
			fluid.psiRe.Zero()
			fluid.psiIm.Zero()

			rollback := fluid.checkpoints.beginStep(fluid)
			fluid.psiRe.Float32Slice()[1] = 4.2
			fluid.psiIm.Float32Slice()[2] = -3.1
			fluid.waveProjectionReady = true

			rollback()
			fluid.checkpoints.endStep()

			So(fluid.waveProjectionReady, ShouldBeFalse)
			So(fluid.psiRe.Float32Slice()[1], ShouldEqual, float32(0))
			So(fluid.psiIm.Float32Slice()[2], ShouldEqual, float32(0))
		})

		Convey("Standalone snapshotPhysics outside step restores cleanly without touching stack", func() {
			rollback := fluid.snapshotPhysics()
			fluid.rngSeed = 777
			fluid.heat.Float32Slice()[0] = 123
			rollback()
			So(fluid.rngSeed, ShouldEqual, uint32(42))
			So(fluid.heat.Float32Slice()[0], ShouldEqual, origHeat[0])
		})

		Convey("Repeated step cycles reuse checkpoint backing slices with zero heap allocations", func() {
			// Warm up slots[0] and slots[1].
			rb := fluid.checkpoints.beginStep(fluid)
			_ = rb
			fluid.checkpoints.invalidate()
			_ = fluid.checkpoints.capture(fluid)
			fluid.checkpoints.invalidate()
			_ = fluid.checkpoints.capture(fluid)
			fluid.checkpoints.endStep()

			allocs := testing.AllocsPerRun(5, func() {
				_ = fluid.checkpoints.beginStep(fluid)
				_ = fluid.checkpoints.capture(fluid)
				_ = fluid.checkpoints.capture(fluid)
				fluid.checkpoints.endStep()
			})
			So(allocs, ShouldEqual, 0)
		})
	})
}
