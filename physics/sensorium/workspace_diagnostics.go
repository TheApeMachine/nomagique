package sensorium

import (
	"fmt"
	"math"
)

func (fluid *workspace) measureHealth() error {
	fluid.health.Implementation = PhysicsImplementation{ConservativeRemap: true, ReciprocalSpectralForce: true, NodeCheckedSpaceTimeGuidance: true, ProjectedSpatialWave: true, ExternalFieldDrive: true}
	fluid.engine.Synchronize()
	if err := fluid.validateInputs(); err != nil {
		return err
	}
	d := fluid.domain
	dx := d.GridSpacing()
	vol := dx * dx * dx
	n := d.CellCount()
	rho, mom, thermal, u := fluid.rho.Float32Slice(), fluid.mom.Float32Slice(), fluid.energy.Float32Slice(), fluid.hydro.Float32Slice()
	etaPressure := float32(fluid.physics.EtaPressure)
	h := GasHealth{MinDensity: math.MaxFloat64, MinPressure: math.MaxFloat64, MinTemperature: math.MaxFloat64}
	dims := [3]int{d.GridX, d.GridY, d.GridZ}
	for z := 0; z < d.GridZ; z++ {
		for y := 0; y < d.GridY; y++ {
			for x := 0; x < d.GridX; x++ {
				j := x + d.GridX*(y+d.GridY*z)
				i := z + d.GridZ*(y+d.GridY*x)
				r32 := rho[j]
				if r32 == 0 {
					for c := range 6 {
						if u[6*i+c] != 0 {
							return &CoupledStepError{"gas health", i, false, "invalid vacuum state"}
						}
					}
					h.MinDensity = 0
					h.MinPressure = 0
					h.MinTemperature = 0
					continue
				}
				r, e := float64(r32), float64(thermal[j])
				mx32, my32, mz32 := mom[3*j], mom[3*j+1], mom[3*j+2]
				ux32, uy32, uz32 := mx32/r32, my32/r32, mz32/r32
				k32 := float32(0.5)*r32*ux32*ux32 + float32(0.5)*r32*uy32*uy32 + float32(0.5)*r32*uz32*uz32
				et32 := u[6*i+4]
				ec32 := et32 - k32
				disagreement32 := ec32 - u[6*i+5]
				speed32 := float32(math.Sqrt(float64(ux32*ux32 + uy32*uy32 + uz32*uz32)))
				k, et := float64(k32), float64(et32)
				speed := float64(speed32)
				if !finite(r) || !finite(e) || !finite(k) || !finite(et) || !finite(speed) || !finite(float64(disagreement32)) {
					return &CoupledStepError{"gas health", i, false, "nonfinite gas state"}
				}
				h.Mass += r * vol
				h.Internal += e * vol
				h.Kinetic += k * vol
				h.Total += et * vol
				p := (d.Gamma - 1) * e
				t := e / (r * d.CV)
				sound := math.Sqrt(d.Gamma * p / r)
				if !finite(p) || !finite(t) || !finite(sound) {
					return &CoupledStepError{"gas health", i, false, "nonfinite gas thermodynamics"}
				}
				h.MinDensity = math.Min(h.MinDensity, r)
				h.MinPressure = math.Min(h.MinPressure, p)
				h.MinTemperature = math.Min(h.MinTemperature, t)
				h.MaxSpeed = math.Max(h.MaxSpeed, speed)
				h.MaxSound = math.Max(h.MaxSound, sound)
				if sound > 0 {
					h.MaxMach = math.Max(h.MaxMach, speed/sound)
				}
				if sound <= 0 && speed > 0 {
					h.ColdMovingCells++
				}
				difference := math.Abs(float64(disagreement32)) / math.Max(math.Abs(et), math.SmallestNonzeroFloat32)
				h.DisagreementMean += difference
				h.DisagreementMax = math.Max(h.DisagreementMax, difference)
				if difference > fluid.physics.EtaPressure {
					h.DisagreementCount++
				}
				if !(ec32 > etaPressure*et32) {
					h.AuxiliaryFraction++
				}
				var grad [3][3]float64
				c := [3]int{x, y, z}
				for a := range 3 {
					left, right := c, c
					left[a] = wrapIndex(c[a]-1, dims[a])
					right[a] = wrapIndex(c[a]+1, dims[a])
					li := left[0] + d.GridX*(left[1]+d.GridY*left[2])
					ri := right[0] + d.GridX*(right[1]+d.GridY*right[2])
					rLeft := float64(rho[li])
					rRight := float64(rho[ri])
					for b := range 3 {
						cv := float64(mom[3*j+b]) / r
						switch {
						case rLeft > 0 && rRight > 0:
							grad[b][a] = (float64(mom[3*ri+b])/rRight - float64(mom[3*li+b])/rLeft) / (2 * dx)
						case rRight > 0:
							grad[b][a] = (float64(mom[3*ri+b])/rRight - cv) / dx
						case rLeft > 0:
							grad[b][a] = (cv - float64(mom[3*li+b])/rLeft) / dx
						}
					}
				}
				wx := grad[2][1] - grad[1][2]
				wy := grad[0][2] - grad[2][0]
				wz := grad[1][0] - grad[0][1]
				vorticity := math.Sqrt(wx*wx + wy*wy + wz*wz)
				h.VorticityRMS += vorticity * vorticity
				h.VorticityMax = math.Max(h.VorticityMax, vorticity)
				div := grad[0][0] + grad[1][1] + grad[2][2]
				maxAxis := 0.0
				for a := range 3 {
					maxAxis = math.Max(maxAxis, math.Abs(float64(mom[3*j+a]))/r)
				}
				muEff := math.Min(d.Mu, r*(maxAxis+sound)*dx)
				strain2, power := 0.0, 0.0
				for a := range 3 {
					h.Momentum[a] += float64(mom[3*j+a]) * vol
					for b := range 3 {
						strain := .5 * (grad[a][b] + grad[b][a])
						strain2 += strain * strain
						dev := strain
						if a == b {
							dev -= div / 3
						}
						power += 2 * muEff * dev * dev
					}
				}
				h.StrainRMS += strain2
				h.StrainMax = math.Max(h.StrainMax, math.Sqrt(strain2))
				h.ViscousPower += power * vol
			}
		}
	}
	h.DisagreementMean /= float64(n)
	h.AuxiliaryFraction /= float64(n)
	h.VorticityRMS = math.Sqrt(h.VorticityRMS / float64(n))
	h.StrainRMS = math.Sqrt(h.StrainRMS / float64(n))
	fluid.health.Gas = h
	_, fluid.health.ParticleThermal, fluid.health.ParticleOscillator, fluid.health.ParticleKinetic, _ = fluid.particleTotals()
	fluid.health.ParticleMaterialTotal = fluid.materialTotal()
	fluid.health.ParticleEnergyDisagreement = fluid.health.ParticleMaterialTotal - fluid.health.ParticleThermal - fluid.health.ParticleKinetic
	re, im := fluid.psiRe.Float32Slice(), fluid.psiIm.Float32Slice()
	norm := 0.0
	for i := range n {
		if !finite(float64(re[i])) || !finite(float64(im[i])) {
			return &CoupledStepError{"spatial projection", i, true, "nonfinite wave"}
		}
		norm += vol * (float64(re[i])*float64(re[i]) + float64(im[i])*float64(im[i]))
	}
	fluid.health.Wave.ProjectedNorm = norm
	if !fluid.health.IsFinite() {
		return fmt.Errorf("nonfinite physical-health metric")
	}
	return nil
}

// The phase subflow is a driven overdamped rotor in a frozen effective potential.
// Its bath dissipation and drive work are distinct from oscillator thermal energy.
func (fluid *workspace) accountPhase() error {
	values, prior := fluid.phaseLedger.Float32Slice(), fluid.phasePrior.Float32Slice()
	rate := 0.0
	for i := 0; i < fluid.particles; i++ {
		v := values[6*i : 6*i+6]
		for _, x := range v {
			if !finite(float64(x)) {
				return &CoupledStepError{"phase ledger", i, false, "nonfinite potential/work"}
			}
		}
		u0, u1, u2, u3 := float64(v[0]), float64(v[1]), float64(v[2]), float64(v[3])
		dissipation := u1 - u2
		// U is a dot product with the complex forcing. Near quadrature its
		// terms cancel: |U| is not the rounding-error scale. The ledger carries
		// the forcing amplitude in slot 5, bounding error in both evaluations.
		tol := 32 * math.Ldexp(1, -23) * float64(v[5])
		if dissipation < -tol {
			return &CoupledStepError{"phase gradient flow", i, true, fmt.Sprintf("potential increased by %g", -dissipation)}
		}
		fluid.health.Sources.PhasePotentialWork += u0 - float64(prior[i])
		fluid.health.Sources.PhaseDriveWork += (u1 - u0) + (u3 - u2)
		fluid.health.Sources.PhaseDissipation += dissipation // tiny negative roundoff is measured, not clamped
		fluid.health.Wave.PhasePotential += u3
		prior[i] = v[3]
		rate = math.Max(rate, float64(v[4]))
	}
	fluid.lastPhaseRate = rate
	if rate*fluid.rates.deltaT > fluid.physics.PhaseRadians*(1+8*math.Ldexp(1, -23)) {
		return &CoupledStepError{"phase resolution", -1, true, "accepted phase path exceeds configured angular accuracy bound"}
	}
	return nil
}
