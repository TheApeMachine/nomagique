package sensorium

import (
	"fmt"
	"math"
	"sort"
)

// step is one transactional macro interval. Every active operator is called with
// the SAME accepted float32 substep; rejected substeps restore all reservoirs,
// phases, RNG state, fields, and source counters before retrying.
func (fluid *workspace) step() (Reading, error) {
	if fluid.particles == 0 {
		return Reading{}, fmt.Errorf("sensorium: empty material domain; no coupled trajectory advanced")
	}
	if err := fluid.validateInputs(); err != nil {
		return Reading{}, err
	}
	rollback := fluid.checkpoints.beginStep(fluid)
	defer fluid.checkpoints.endStep()
	request := fluid.rates.deltaT
	defer func() { fluid.rates.deltaT = request }()
	_, _, e, _, _ := fluid.particleTotals()
	initialMatter := fluid.materialTotal() + e
	injected := initialMatter
	if fluid.hasLastParticleEnergy {
		injected -= fluid.lastParticleEnergy
	}
	priorGravity := fluid.health.Sources.GravityFieldEnergy
	fluid.health = PhysicsHealth{UnresolvedCoupling: true}
	fluid.health.Sources.GravityFieldEnergy = priorGravity
	fluid.health.Sources.ExogenousParticleEnergy = injected
	fluid.checkpoints.invalidate()
	fluid.stability.clearBooking()
	// No external elapsed-time interval is being integrated here. Return a
	// visible state after one stability-limited numerical interval, instead of
	// withholding it until a grid-derived macro request has consumed many steps.
	bound, err := fluid.stabilityLimit()
	if err != nil {
		rollback()
		return Reading{}, err
	}
	// The controller integrates an exact float32 interval. Round the chosen
	// interval down here too, so conversion cannot create a tiny second step.
	interval := float32(math.Min(request, bound))
	if float64(interval) > math.Min(request, bound) {
		interval = math.Nextafter32(interval, 0)
	}
	h, err := advanceCoupled(float64(interval), fluid.physics, fluid.snapshotPhysics, fluid.stabilityLimit, func(dt float32) error {
		fluid.rates.deltaT = float64(dt)
		if fluid.physics.Contacts.Enabled {
			if err := fluid.contactKick(.5 * dt); err != nil {
				return err
			}
			if err := fluid.depositDual(); err != nil {
				return err
			}
		}
		if err := fluid.gasDual(dt); err != nil {
			return err
		}

		if err := fluid.gatherDual(dt); err != nil {
			return err
		}
		if err := fluid.contactKick(.5 * dt); err != nil {
			return err
		}
		if err := fluid.planckExchange(); err != nil {
			return err
		}
		fluid.seedModeAnchors()
		if err := fluid.waveStep(); err != nil {
			return err
		}
		if err := fluid.projectSpatialWave(); err != nil {
			return err
		}
		if err := fluid.gatherPilotWave(); err != nil {
			return err
		}
		return fluid.measureHealth()
	})
	if err != nil {
		rollback()
		return Reading{}, err
	}
	// Retain the stability limits measured on the last attempted state.
	limits := fluid.health.Integrator
	h.HyperbolicDT = limits.HyperbolicDT
	h.ViscousDT = limits.ViscousDT
	h.ThermalDT = limits.ThermalDT
	h.ParticleDT = limits.ParticleDT
	h.PhaseDT = limits.PhaseDT
	h.CombinedDT = limits.CombinedDT
	h.ContactDT = limits.ContactDT
	fluid.physicalTime += h.AcceptedDT
	h.Time = fluid.physicalTime
	fluid.health.Integrator = h
	_, _, e, _, _ = fluid.particleTotals()
	ledger := &fluid.health.Sources
	accounted := ledger.PICDepositEnergyResidual + ledger.GravityWork + ledger.GasEnergyResidual + ledger.PICRemapEnergy + ledger.PlanckRoundoff - ledger.CouplingHeatExport + ledger.PilotWork + ledger.CoherenceMechanicalWork + ledger.ContactMaterialWork + ledger.GravityRemapWork
	ledger.ParticleBalanceResidual = fluid.materialTotal() + e - initialMatter - accounted - ledger.MaterialRoundoff
	reading := fluid.observe()
	if !reading.IsFinite() {
		rollback()
		return Reading{}, fmt.Errorf("nonfinite committed physical diagnostic")
	}
	_, _, e, _, _ = fluid.particleTotals()
	fluid.lastParticleEnergy = fluid.materialTotal() + e
	fluid.hasLastParticleEnergy = true
	return reading, nil
}

// The grid momentum and State.Vel represent TOTAL material transport velocity.
// PilotVel stores the previously imposed, externally prescribed drift component.
// Applying only new-old avoids re-adding a constant guidance velocity each frame.
// Its exact kinetic work is ledgered; no backreaction on Psi is implied.
func (fluid *workspace) gatherPilotWave() error {
	n := fluid.particles
	p := fluid.hydroParams(float32(fluid.rates.deltaT))
	if err := fluid.engine.PilotCheckedTime(fluid.pos, fluid.mass, fluid.pilotPrevious, fluid.psiStartRe, fluid.psiStartIm, fluid.psiRe, fluid.psiIm, fluid.posOut, fluid.velOut, fluid.pilotReport, fluid.particleStatus, n, p, float32(fluid.physics.Units.Hbar), float32(fluid.physics.PilotTolerance), float32(fluid.physics.ParticleCells)); err != nil {
		return err
	}
	fluid.engine.Synchronize()
	x, v, guide, old, m, report := fluid.pos.Float32Slice(), fluid.vel.Float32Slice(), fluid.velOut.Float32Slice(), fluid.pilotPrevious.Float32Slice(), fluid.mass.Float32Slice(), fluid.pilotReport.Float32Slice()
	h := PilotHealth{MinDensity: math.MaxFloat64}
	var density []float64
	if cap(fluid.coherence.pilotDensity) >= n {
		density = fluid.coherence.pilotDensity[:n]
	} else {
		density = make([]float64, n)
	}
	for i := range n {
		var work, speed2 float64
		for a := range 3 {
			j := 3*i + a
			before := float64(v[j])
			next := float32(before + float64(guide[j]) - float64(old[j]))
			if !finite(float64(next)) {
				return &CoupledStepError{"pilot velocity", i, true, "nonfinite candidate"}
			}
			work += .5 * float64(m[i]) * (float64(next) - before) * (float64(next) + before)
			v[j] = next
			old[j] = guide[j]
			speed2 += float64(guide[j]) * float64(guide[j])
		}
		if err := fluid.materialWork(i, work); err != nil {
			return err
		}
		fluid.health.Sources.PilotWork += work
		d, e, cells := float64(report[4*i]), float64(report[4*i+1]), float64(report[4*i+2])
		density[i] = d
		h.MinDensity = math.Min(h.MinDensity, d)
		h.IntegrationErrorMax = math.Max(h.IntegrationErrorMax, e)
		h.SpeedRMS += speed2
		h.SpeedMax = math.Max(h.SpeedMax, math.Sqrt(speed2))
		h.DisplacementRMS += cells * cells
		h.DisplacementMax = math.Max(h.DisplacementMax, cells)
	}
	copy(x, fluid.posOut.Float32Slice())

	if n == 0 {
		h.MinDensity = 0
	}

	if n > 0 {
		h.SpeedRMS = math.Sqrt(h.SpeedRMS / float64(n))
		h.DisplacementRMS = math.Sqrt(h.DisplacementRMS / float64(n))
		sort.Float64s(density)
		h.DensityP01 = sampleQuantile(density, .01)
		h.DensityP10 = sampleQuantile(density, .1)
		h.DensityMedian = sampleQuantile(density, .5)
	}
	fluid.health.Pilot = h
	fluid.stability.invalidate()
	fluid.checkpoints.invalidate()
	return nil
}

func sampleQuantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	x := q * float64(len(sorted)-1)
	i := int(math.Floor(x))
	if i+1 == len(sorted) {
		return sorted[i]
	}
	return sorted[i] + (x-float64(i))*(sorted[i+1]-sorted[i])
}

/*
projectSpatialWave projects the resonant mode coefficients Ψ_k into the 3D
spatial complex field Ψ(x) via their spatial anchors on the GPU.
*/
func (fluid *workspace) projectSpatialWave() error {
	if fluid.particles == 0 {
		fluid.psiRe.Zero()
		fluid.psiIm.Zero()
		return nil
	}

	sigma, err := fluid.spatialSigma()
	if err != nil {
		return err
	}

	if fluid.waveProjectionReady {
		copy(fluid.psiStartRe.UInt32Slice(), fluid.psiRe.UInt32Slice())
		copy(fluid.psiStartIm.UInt32Slice(), fluid.psiIm.UInt32Slice())
	}
	fluid.psiRe.Zero()
	fluid.psiIm.Zero()

	fluid.engine.ProjectModesToSpatial(
		fluid.psiModeReal,
		fluid.psiModeImag,
		fluid.anchorIdx,
		fluid.anchorWeight,
		fluid.pos,
		fluid.psiRe,
		fluid.psiIm,
		modeAnchors, float32(sigma),
	)
	fluid.engine.Synchronize()
	if !fluid.waveProjectionReady {
		// First projection is an initial condition, not an interpolation from
		// a fictitious zero wave (where guidance is undefined).
		copy(fluid.psiStartRe.UInt32Slice(), fluid.psiRe.UInt32Slice())
		copy(fluid.psiStartIm.UInt32Slice(), fluid.psiIm.UInt32Slice())
		fluid.waveProjectionReady = true
	}
	fluid.checkpoints.invalidate()
	return nil
}

func wrapIndex(index, extent int) int {
	if extent <= 0 {
		return 0
	}

	wrapped := index % extent

	if wrapped < 0 {
		wrapped += extent
	}

	return wrapped
}

func (fluid *workspace) meanHeads() {
	fluid.coherence.meanHeads(fluid)
}

func (fluid *workspace) seedModeAnchors() {
	fluid.coherence.seedAnchors(fluid)
}

func (fluid *workspace) planckExchange() error {
	q, e, w, m, a := fluid.heat.Float32Slice(), fluid.oscEnergy.Float32Slice(), fluid.omega.Float32Slice(), fluid.mass.Float32Slice(), fluid.amp.Float32Slice()
	for i := 0; i < fluid.particles; i++ {
		q1, e1, residual, err := PlanckTransfer(float64(q[i]), float64(e[i]), float64(m[i]), float64(w[i]), fluid.domain.CV,
			fluid.domain.KThermal, .5*fluid.domain.GridSpacing(), fluid.rates.deltaT, fluid.physics.Units)
		if err != nil {
			return &CoupledStepError{"Planck exchange", i, false, err.Error()}
		}
		fluid.health.Sources.PlanckToOscillator += float64(e1) - float64(e[i])
		fluid.health.Sources.PlanckRoundoff += residual
		if err := fluid.materialWork(i, float64(q1)-float64(q[i])); err != nil {
			return err
		}
		q[i] = q1
		e[i] = e1
		a[i] = float32(math.Sqrt(float64(e1)))
	}
	fluid.stability.invalidate()
	fluid.checkpoints.invalidate()
	return nil
}

func isPositiveFinite(value float64) bool { return value > 0 && finite(value) }

func (fluid *workspace) waveStep() error {
	return fluid.coherence.step(fluid)
}

// Canonical oscillator coordinate: A=sqrt(Eosc). There is no unexplained
// inverse-square-root frequency reweighting of an already normalized amplitude.
func (fluid *workspace) writeCouplingAmp() {
	copy(fluid.couplingAmp.Float32Slice()[:fluid.particles], fluid.amp.Float32Slice()[:fluid.particles])
}

// The normalized free-particle thermal density matrix is exp(-r^2/(4*sigma^2)),
// sigma^2=hbar^2/(2*m*kB*T). The native overlap periodizes that heat kernel;
// there is NO grid-spacing or half-box clamp. Mean m,T define an explicit
// homogeneous effective bath, not a per-particle microscopic derivation.
func (fluid *workspace) spatialSigma() (float64, error) {
	if fluid.particles == 0 {
		return 0, nil
	}
	q, m := fluid.heat.Float32Slice(), fluid.mass.Float32Slice()
	ts, ms := 0.0, 0.0
	for i := 0; i < fluid.particles; i++ {
		if !isPositiveFinite(float64(m[i])) || !finite(float64(q[i])) || q[i] < 0 {
			return 0, fmt.Errorf("invalid thermal coherence sample %d", i)
		}
		ts += float64(q[i]) / (float64(m[i]) * fluid.domain.CV)
		ms += float64(m[i])
	}
	tm, mm := ts/float64(fluid.particles), ms/float64(fluid.particles)
	if !finite(tm) || !isPositiveFinite(mm) {
		return 0, fmt.Errorf("nonfinite effective thermal bath")
	}
	raw, used := 0.0, 0.0
	uniform := tm == 0
	if tm > 0 {
		raw = fluid.physics.Units.Hbar / math.Sqrt(2*mm*fluid.physics.Units.Boltzmann*tm)
		if !isPositiveFinite(raw) {
			return 0, fmt.Errorf("invalid thermal coherence scale")
		}
		// For sigma>=every box extent the first nonconstant Fourier coefficient
		// is < exp(-4*pi^2), far below float32 resolution. 0 explicitly denotes
		// this uniform limit in the kernel; it never denotes a density floor.
		uniform = raw >= max(fluid.domain.DomainX, fluid.domain.DomainY, fluid.domain.DomainZ)
		if !uniform {
			used = float64(float32(raw))
			if !isPositiveFinite(used) {
				return 0, fmt.Errorf("thermal coherence scale is not representable in float32")
			}
		}
	}
	fluid.health.SpatialSigmaRaw = raw
	fluid.health.SpatialSigmaUsed = used
	fluid.health.SigmaUnderResolved = tm > 0 && raw < fluid.domain.GridSpacing()
	fluid.health.SigmaUniformLimit = uniform
	return used, nil
}

func (fluid *workspace) observe() Reading {
	fluid.engine.Synchronize()
	rho := fluid.rho.Float32Slice()
	mom := fluid.mom.Float32Slice()
	energy := fluid.energy.Float32Slice()
	gx := int(fluid.domain.GridX)
	gy := int(fluid.domain.GridY)
	gz := int(fluid.domain.GridZ)
	dx := fluid.domain.GridSpacing()
	gamma := fluid.domain.Gamma
	var speed2, divAbs, press2, strain2 float64
	cells := gx * gy * gz

	for z := range gz {
		for y := range gy {
			for x := range gx {
				cell := x + gx*(y+gy*z)
				density := float64(rho[cell])
				xp := (x + 1) % gx
				xm := (x - 1 + gx) % gx
				yp := (y + 1) % gy
				ym := (y - 1 + gy) % gy
				zp := (z + 1) % gz
				zm := (z - 1 + gz) % gz
				cXP := xp + gx*(y+gy*z)
				cXM := xm + gx*(y+gy*z)
				cYP := x + gx*(yp+gy*z)
				cYM := x + gx*(ym+gy*z)
				cZP := x + gx*(y+gy*zp)
				cZM := x + gx*(y+gy*zm)

				if density == 0 && rho[cXP] == 0 && rho[cXM] == 0 && rho[cYP] == 0 && rho[cYM] == 0 && rho[cZP] == 0 && rho[cZM] == 0 &&
					energy[cXP] == 0 && energy[cXM] == 0 && energy[cYP] == 0 && energy[cYM] == 0 && energy[cZP] == 0 && energy[cZM] == 0 {
					continue
				}

				if density != 0 {
					ux := float64(mom[cell*3+0]) / density
					uy := float64(mom[cell*3+1]) / density
					uz := float64(mom[cell*3+2]) / density
					speed2 += ux*ux + uy*uy + uz*uz
				}

				dudx := (cellVelocity(rho, mom, xp, y, z, gx, gy, 0) - cellVelocity(rho, mom, xm, y, z, gx, gy, 0)) / (2 * dx)
				dvdy := (cellVelocity(rho, mom, x, yp, z, gx, gy, 1) - cellVelocity(rho, mom, x, ym, z, gx, gy, 1)) / (2 * dx)
				dwdz := (cellVelocity(rho, mom, x, y, zp, gx, gy, 2) - cellVelocity(rho, mom, x, y, zm, gx, gy, 2)) / (2 * dx)

				divAbs += math.Abs(dudx + dvdy + dwdz)

				px := cellPressure(energy, xp, y, z, gx, gy, gamma) - cellPressure(energy, xm, y, z, gx, gy, gamma)
				py := cellPressure(energy, x, yp, z, gx, gy, gamma) - cellPressure(energy, x, ym, z, gx, gy, gamma)
				pz := cellPressure(energy, x, y, zp, gx, gy, gamma) - cellPressure(energy, x, y, zm, gx, gy, gamma)

				press2 += (px*px + py*py + pz*pz) / (4 * dx * dx)
				strain2 += dudx*dudx + dvdy*dvdy + dwdz*dwdz
			}
		}
	}

	count := float64(cells)
	var coherence float64

	for head := range spectralHeads {
		real := fluid.psiRealHeads[head].Float32Slice()
		imag := fluid.psiImagHeads[head].Float32Slice()

		for mode, value := range real {
			coherence += float64(value)*float64(value) + float64(imag[mode])*float64(imag[mode])
		}
	}

	modes := float64(fluid.domain.MaxModes * spectralHeads)
	kuramotoR, kuramotoPsi := kuramotoFromPhase(fluid.phase, fluid.particles)

	return Reading{
		Health:           fluid.health,
		GuidanceSpeed:    math.Sqrt(speed2 / count),
		Divergence:       divAbs / count,
		PressureGradNorm: math.Sqrt(press2 / count),
		ViscosityProxy:   fluid.domain.Mu * math.Sqrt(strain2/count),
		CoherenceMag2:    coherence / modes,
		KuramotoR:        kuramotoR,
		KuramotoPsi:      kuramotoPsi,
	}
}

func cellVelocity(rho, mom []float32, x, y, z, gx, gy, axis int) float64 {
	cell := x + gx*(y+gy*z)
	density := float64(rho[cell])

	if density == 0 {
		return 0
	}

	return float64(mom[cell*3+axis]) / density
}

func cellPressure(energy []float32, x, y, z, gx, gy int, gamma float64) float64 {
	cell := x + gx*(y+gy*z)
	return (gamma - 1) * float64(energy[cell])
}

func kuramotoFromPhase(phase *Buffer, particles int) (float64, float64) {
	if phase == nil || particles == 0 {
		return 0, 0
	}

	values := phase.Float32Slice()[:particles]

	var sumCos, sumSin float64

	for _, value := range values {
		sumCos += math.Cos(float64(value))
		sumSin += math.Sin(float64(value))
	}

	count := float64(len(values))
	meanCos := sumCos / count
	meanSin := sumSin / count
	kuramotoR := math.Sqrt(meanCos*meanCos + meanSin*meanSin)
	kuramotoPsi := math.Atan2(meanSin, meanCos)

	return kuramotoR, kuramotoPsi
}

func wrapPhase(phase float64) float64 {
	twoPi := 2 * math.Pi
	wrapped := math.Mod(phase, twoPi)

	if wrapped < 0 {
		wrapped += twoPi
	}

	return wrapped
}
