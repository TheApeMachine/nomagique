//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"math"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestAccountPhase(t *testing.T) {
	Convey("Phase dissipation uses the forcing amplitude as its rounding scale", t, func() {
		fluid := remapWorkspace(t, 8, 1)
		ledger := fluid.phaseLedger.Float32Slice()
		ledger[5] = 1e-10

		Convey("Cancellation near quadrature retains signed roundoff", func() {
			ledger[1], ledger[2] = 1e-18, 8e-18
			So(fluid.accountPhase(), ShouldBeNil)
			So(fluid.health.Sources.PhaseDissipation, ShouldBeLessThan, 0)
		})

		Convey("An increase exceeding forcing roundoff is rejected", func() {
			ledger[1], ledger[2] = 0, 1e-11
			So(fluid.accountPhase(), ShouldNotBeNil)
		})
	})
}

func TestMeasureHealthParity(t *testing.T) {
	Convey("measureHealth matches GPU HydroRates diagnostics on dense and sparse grids", t, func() {
		assertParity := func(fluid *workspace) {
			So(fluid.measureHealth(), ShouldBeNil)
			So(fluid.engine.HydroRates(fluid.hydro, fluid.acceleration, fluid.hydroDiagnostics, fluid.hydroStatus, fluid.hydroParams(1)), ShouldBeNil)
			So(checkFlags("parity", fluid.hydroStatus, fluid.domain.CellCount()), ShouldBeNil)

			d := fluid.domain
			vol := math.Pow(d.GridSpacing(), 3)
			n := d.CellCount()
			diag := fluid.hydroDiagnostics.Float32Slice()
			u := fluid.hydro.Float32Slice()

			var kinetic, disMean, disMax, auxFrac, maxSpeed, vortRMS, vortMax float64
			var disCount int
			for i := range n {
				et := float64(u[6*i+4])
				kinetic += float64(diag[8*i+1]) * vol
				diff := math.Abs(float64(diag[8*i+2])) / math.Max(math.Abs(et), math.SmallestNonzeroFloat32)
				disMean += diff
				disMax = math.Max(disMax, diff)
				if diff > fluid.physics.EtaPressure {
					disCount++
				}
				auxFrac += float64(diag[8*i+7])
				maxSpeed = math.Max(maxSpeed, float64(diag[8*i+3]))
				vort := float64(diag[8*i+4])
				vortRMS += vort * vort
				vortMax = math.Max(vortMax, vort)
			}
			disMean /= float64(n)
			auxFrac /= float64(n)
			vortRMS = math.Sqrt(vortRMS / float64(n))

			g := fluid.health.Gas
			So(g.Kinetic, ShouldAlmostEqual, kinetic, 1e-5)
			So(g.DisagreementMean, ShouldAlmostEqual, disMean, 1e-5)
			So(g.DisagreementMax, ShouldAlmostEqual, disMax, 1e-5)
			So(g.DisagreementCount, ShouldEqual, disCount)
			So(g.AuxiliaryFraction, ShouldAlmostEqual, auxFrac, 1e-5)
			So(g.MaxSpeed, ShouldAlmostEqual, maxSpeed, 1e-5)
			So(g.VorticityRMS, ShouldAlmostEqual, vortRMS, 1e-5)
			So(g.VorticityMax, ShouldAlmostEqual, vortMax, 1e-5)
		}

		Convey("On a fully populated non-uniform 8^3 grid", func() {
			fluid := remapWorkspace(t, 8, 1)
			d := fluid.domain
			u := fluid.hydro.Float32Slice()
			for x := range d.GridX {
				for y := range d.GridY {
					for z := range d.GridZ {
						i := z + d.GridZ*(y+d.GridY*x)
						rho := float32(1.0 + 0.2*math.Sin(float64(x+y)))
						vx := float32(0.3 * math.Cos(float64(y+1)))
						vy := float32(-0.2 * math.Sin(float64(z+1)))
						vz := float32(0.1 * math.Cos(float64(x+2)))
						eInt := float32(2.0 + 0.1*math.Cos(float64(x*y+z)))
						kin := 0.5 * rho * (vx*vx + vy*vy + vz*vz)
						u[6*i+0] = rho
						u[6*i+1] = rho * vx
						u[6*i+2] = rho * vy
						u[6*i+3] = rho * vz
						u[6*i+4] = eInt + kin
						u[6*i+5] = eInt
					}
				}
			}
			So(fluid.exportDual(), ShouldBeNil)
			assertParity(fluid)
		})

		Convey("On the sparse captured 2026-10-02 64^3 grid after gas advance", func() {
			fluid, err := newWorkspace(64, 64, 64)
			So(err, ShouldBeNil)
			Reset(fluid.Close)
			fluid.loadState(capturedBootState(t))
			bound, err := fluid.stabilityLimit()
			So(err, ShouldBeNil)
			So(fluid.gasDual(float32(bound/2)), ShouldBeNil)
			assertParity(fluid)
		})
	})
}
