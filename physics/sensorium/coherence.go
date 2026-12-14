package sensorium

import (
	"fmt"
	"math"
	"sort"
)

/*
spectralHeadBank parameterizes the multi-timescale spectral head bank so every
head integrates the same physical phase gauge with log-spaced effective mass
and energy damping spanning fast transient to slow inertial timescales.
*/
type spectralHeadBank struct{}

func (b spectralHeadBank) scaleFactor(head int) float64 {
	if spectralHeads <= 1 {
		return 1
	}
	return 0.25 * math.Pow(16, float64(head)/float64(spectralHeads-1))
}

func (b spectralHeadBank) massEff(head int, base float64) float64 {
	return base * b.scaleFactor(head)
}

func (b spectralHeadBank) energyDecay(head int, base float64) float64 {
	return base * b.scaleFactor(head)
}

/*
coherenceBatch owns per-head GPU scratch buffers and reusable CPU slices so
multi-head coherence integration runs in a single batched command stream
without intermediate synchronizations or heap allocations.
*/
type coherenceBatch struct {
	heads       spectralHeadBank
	accums      [spectralHeads]*Buffer
	waveLedger  [spectralHeads]*Buffer
	oldRe       [spectralHeads]*Buffer
	oldIm       [spectralHeads]*Buffer
	occupation  [spectralHeads]*Buffer
	occStatus   [spectralHeads]*Buffer
	potStatus   *Buffer
	headHeat    [spectralHeads]*Buffer
	forceStatus [spectralHeads]*Buffer

	originalHeat  []float32
	spent         []float64
	potential     []float32
	refPotential  []float32
	stageRe       []float32
	stageIm       []float32
	anchorBuckets [][]int
	pilotDensity  []float64
}

func (b *coherenceBatch) allocateModes(fluid *workspace, modes int) {
	b.closeModes()
	m := uint64(modes)
	for head := range spectralHeads {
		b.accums[head] = fluid.gpu(m * 8 * 4)
		b.waveLedger[head] = fluid.gpu(m * 6 * 4)
		b.oldRe[head] = fluid.gpu(m * 4)
		b.oldIm[head] = fluid.gpu(m * 4)
		b.occupation[head] = fluid.gpu(m * 4)
		b.occStatus[head] = fluid.gpu(m * 4)
	}
	b.potStatus = fluid.gpu(m * 4)

	b.potential = make([]float32, modes)
	b.refPotential = make([]float32, modes)
	b.stageRe = make([]float32, modes)
	b.stageIm = make([]float32, modes)
	b.anchorBuckets = make([][]int, modes)
	b.zeroModes()
}

func (b *coherenceBatch) zeroModes() {
	for head := range spectralHeads {
		for _, buf := range []*Buffer{
			b.accums[head], b.waveLedger[head], b.oldRe[head],
			b.oldIm[head], b.occupation[head], b.occStatus[head],
		} {
			if buf != nil {
				buf.Zero()
			}
		}
	}
	if b.potStatus != nil {
		b.potStatus.Zero()
	}
}

func (b *coherenceBatch) allocateParticles(fluid *workspace, capacity int) {
	b.closeParticles()
	if capacity <= 0 {
		return
	}
	p := uint64(capacity)
	for head := range spectralHeads {
		b.headHeat[head] = fluid.gpu(p * 4)
		b.forceStatus[head] = fluid.gpu(p * 4)
		b.headHeat[head].Zero()
		b.forceStatus[head].Zero()
	}
	b.originalHeat = make([]float32, capacity)
	b.spent = make([]float64, capacity)
	b.pilotDensity = make([]float64, capacity)
}

func (b *coherenceBatch) closeParticles() {
	for head := range spectralHeads {
		for _, buf := range []*Buffer{b.headHeat[head], b.forceStatus[head]} {
			if buf != nil {
				buf.Close()
			}
		}
		b.headHeat[head] = nil
		b.forceStatus[head] = nil
	}
}

func (b *coherenceBatch) closeModes() {
	for head := range spectralHeads {
		for _, buf := range []*Buffer{
			b.accums[head], b.waveLedger[head], b.oldRe[head],
			b.oldIm[head], b.occupation[head], b.occStatus[head],
		} {
			if buf != nil {
				buf.Close()
			}
		}
		b.accums[head] = nil
		b.waveLedger[head] = nil
		b.oldRe[head] = nil
		b.oldIm[head] = nil
		b.occupation[head] = nil
		b.occStatus[head] = nil
	}
	if b.potStatus != nil {
		b.potStatus.Close()
		b.potStatus = nil
	}
}

func (b *coherenceBatch) close() {
	b.closeParticles()
	b.closeModes()
}

func (b *coherenceBatch) seedAnchors(fluid *workspace) {
	modes := int(fluid.domain.MaxModes)
	domega := fluid.domain.binWidth()
	idx := fluid.anchorIdx.Int32Slice()
	weight := fluid.anchorWeight.Float32Slice()
	fillInt32(idx, -1)

	for index := range weight {
		weight[index] = 0
	}

	if fluid.particles == 0 || !(domega > 0) {
		return
	}

	if len(b.anchorBuckets) < modes {
		b.anchorBuckets = make([][]int, modes)
	}
	for mode := range modes {
		b.anchorBuckets[mode] = b.anchorBuckets[mode][:0]
	}

	omega := fluid.omega.Float32Slice()
	amp := fluid.amp.Float32Slice()
	omegaMin := fluid.domain.OmegaMin

	for particle := 0; particle < fluid.particles; particle++ {
		bin := max(int(math.Round((float64(omega[particle])-omegaMin)/domega)), 0)
		if bin >= modes {
			bin = modes - 1
		}
		b.anchorBuckets[bin] = append(b.anchorBuckets[bin], particle)
	}

	for mode := range modes {
		members := b.anchorBuckets[mode]
		if len(members) == 0 {
			continue
		}
		sort.Slice(members, func(left, right int) bool {
			return amp[members[left]] > amp[members[right]]
		})
		chosen := members
		if len(chosen) > modeAnchors {
			chosen = chosen[:modeAnchors]
		}
		base := mode * modeAnchors
		for slot, particle := range chosen {
			idx[base+slot] = int32(particle)
			weight[base+slot] = amp[particle]
		}
	}
}

func (b *coherenceBatch) meanHeads(fluid *workspace) {
	fluid.engine.Synchronize()
	modes := int(fluid.domain.MaxModes)
	real := fluid.psiModeReal.Float32Slice()
	imag := fluid.psiModeImag.Float32Slice()
	var heads, headImag [spectralHeads][]float32

	for head := range spectralHeads {
		heads[head] = fluid.psiRealHeads[head].Float32Slice()
		headImag[head] = fluid.psiImagHeads[head].Float32Slice()
	}

	scale := float32(spectralHeads)
	for mode := range modes {
		var sumRe, sumIm float32
		for head := range spectralHeads {
			sumRe += heads[head][mode]
			sumIm += headImag[head][mode]
		}
		real[mode] = sumRe / scale
		imag[mode] = sumIm / scale
	}
}

func (b *coherenceBatch) accountHead(fluid *workspace, head, modes int, specPot, metric []float32) error {
	acc := b.accums[head].Float32Slice()
	ledger := b.waveLedger[head].Float32Slice()
	oldRe := b.oldRe[head].Float32Slice()[:modes]
	oldIm := b.oldIm[head].Float32Slice()[:modes]
	potential := b.potential[:modes]

	for i := range modes {
		for j := range 6 {
			if !finite(float64(acc[8*i+j])) {
				return &CoupledStepError{"coherence accumulation", i, true, "nonfinite accumulator"}
			}
		}
		potential[i] = -acc[8*i+2]
		if specPot != nil {
			potential[i] += specPot[i]
		}
	}

	dw := fluid.domain.binWidth()
	hbar := fluid.physics.Units.Hbar
	gInt := fluid.rates.gInteraction
	headMass := b.heads.massEff(head, massEff)

	oldPotential := fluid.previousPotential[head*modes : (head+1)*modes]
	oldH, err := spectralGeometryEnergy(oldRe, oldIm, oldPotential, metric, dw, hbar, headMass, gInt, 0)
	if err != nil {
		return err
	}
	currentH, err := spectralGeometryEnergy(oldRe, oldIm, potential, metric, dw, hbar, headMass, gInt, 0)
	if err != nil {
		return err
	}

	var stages [3]waveEnergy
	re, im := b.stageRe[:modes], b.stageIm[:modes]
	for stage := range 3 {
		for i := range modes {
			re[i] = ledger[6*i+2*stage]
			im[i] = ledger[6*i+2*stage+1]
		}
		stages[stage], err = spectralGeometryEnergy(re, im, potential, metric, dw, hbar, headMass, gInt, 0)
		if err != nil {
			return &CoupledStepError{"GPE stage ledger", stage, true, err.Error()}
		}
	}

	referenceH, err := spectralGeometryEnergy(oldRe, oldIm, b.refPotential[:modes], metric, dw, hbar, headMass, gInt, 0)
	if err != nil {
		return err
	}

	s := &fluid.health.Sources
	s.CoherenceParameterWork += referenceH.total() - oldH.total()
	s.CoherenceMotionPotentialChange += currentH.total() - referenceH.total()
	s.CoherencePotentialWork += currentH.total() - oldH.total()
	s.ConservativeWaveError += stages[0].total() - currentH.total()
	s.CoherenceDampingWork += stages[1].total() - stages[0].total()
	s.CoherenceDriveWork += stages[2].total() - stages[1].total()
	s.CoherenceDampingNorm += stages[1].Norm - stages[0].Norm
	s.CoherenceDriveNorm += stages[2].Norm - stages[1].Norm

	w := &fluid.health.Wave
	last := stages[2]
	w.Norm += last.Norm
	w.Kinetic += last.Kinetic
	w.Potential += last.Potential
	w.Nonlinear += last.Nonlinear
	w.Chemical += last.Chemical
	copy(oldPotential, potential)
	return nil
}

func (b *coherenceBatch) step(fluid *workspace) error {
	fluid.engine.Synchronize()
	dt := float32(fluid.rates.deltaT)
	modes := int(fluid.domain.MaxModes)
	n := fluid.particles
	sigma, err := fluid.spatialSigma()
	if err != nil {
		return err
	}

	var specPot, metric []float32
	if fluid.spectralPotential != nil {
		specPot = fluid.spectralPotential.Float32Slice()[:modes]
		for i, v := range specPot {
			if !finite(float64(v)) {
				return fmt.Errorf("invalid scalar potential node %d", i)
			}
		}
	}
	if fluid.spectralMetric != nil {
		metric = fluid.spectralMetric.Float32Slice()[:modes]
		for i, v := range metric {
			if !isPositiveFinite(float64(v)) {
				return fmt.Errorf("nonpositive metric volume node %d", i)
			}
		}
	}

	weightFloor := float32(0)
	anchorEps := float32(math.Sqrt(1.0 / float64(uint32(1)<<23)))
	gateMin := float32(fluid.domain.linewidthMin())
	gateMax := float32(fluid.domain.linewidthMax())
	fluid.writeCouplingAmp()

	heat := fluid.heat.Float32Slice()
	phase := fluid.phase.Float32Slice()
	budget := 1 / float32(spectralHeads)
	originalHeat := b.originalHeat[:n]
	copy(originalHeat, heat[:n])
	spent := b.spent[:n]
	clear(spent)

	fluid.health.Wave = WaveHealth{}
	fluid.reciprocalForce.Zero()
	effective := fluid.reciprocalAmplitude.Float32Slice()
	amplitudes := fluid.couplingAmp.Float32Slice()
	for i := range n {
		required := ((float32(fluid.rates.metabolicRate) * dt) * amplitudes[i]) * amplitudes[i]
		available := originalHeat[i] * budget
		if !finite(float64(required)) || required < 0 {
			return &CoupledStepError{"reciprocal coefficient", i, false, "invalid budget"}
		}
		fraction := float32(1)
		if required > 0 {
			fraction = min(required, available) / required
		}
		effective[i] = amplitudes[i] * float32(math.Sqrt(float64(fraction)))
	}

	for head := range spectralHeads {
		b.accums[head].Zero()
		headHeat := b.headHeat[head].Float32Slice()
		for particle := range n {
			headHeat[particle] = originalHeat[particle] * budget
		}
		copy(b.oldRe[head].Float32Slice()[:modes], fluid.psiRealHeads[head].Float32Slice()[:modes])
		copy(b.oldIm[head].Float32Slice()[:modes], fluid.psiImagHeads[head].Float32Slice()[:modes])
	}

	for head := range spectralHeads {
		headMass := b.heads.massEff(head, massEff)
		headDecay := b.heads.energyDecay(head, fluid.rates.energyDecay)
		fluid.engine.CoherenceAccumulateForces(
			fluid.phase, fluid.omega, fluid.couplingAmp, fluid.pos,
			fluid.omegaLattice, fluid.gateWidth, fluid.anchorIdx, fluid.anchorWeight,
			b.accums[head], fluid.binStarts, fluid.binnedIdx, fluid.binParams,
			modes,
			b.headHeat[head],
			n,
			fluid.numCarriers,
			modes,
			dt,
			float32(fluid.rates.metabolicRate),
			gateMin, gateMax, weightFloor,
			float32(sigma),
		)

		fluid.engine.CoherenceGPEStepWithLedger(
			fluid.phase, fluid.omega, fluid.couplingAmp,
			fluid.psiRealHeads[head], fluid.psiImagHeads[head],
			fluid.omegaLattice, fluid.gateWidth,
			fluid.kineticReal, fluid.kineticImag,
			fluid.anchorIdx, fluid.anchorWeight, b.accums[head],
			fluid.numCarriers, fluid.pos,
			fluid.spectralPotential, fluid.spectralMetric, b.waveLedger[head],
			n, modes,
			dt,
			float32(fluid.physics.Units.Hbar), float32(headMass),
			float32(fluid.rates.gInteraction),
			float32(headDecay),
			0,
			float32(fluid.domain.invDomega2()),
			fluid.rngSeed+uint32(2*head),
			anchorEps,
			0,
			float32(fluid.rates.metabolicRate),
			gateMin, gateMax, weightFloor, float32(sigma),
		)
	}

	if err := fluid.engine.ReciprocalBatch(
		fluid.pos, fluid.coherencePosition, fluid.reciprocalAmplitude, fluid.omega,
		fluid.omegaLattice, fluid.gateWidth, fluid.anchorIdx, fluid.anchorWeight,
		b.oldRe[:], b.oldIm[:], b.waveLedger[:], b.occupation[:],
		fluid.reciprocalForce, fluid.reciprocalPotential,
		b.occStatus[:], b.potStatus, b.forceStatus[:], fluid.reciprocalStatus,
		n, modes, modeAnchors, float32(sigma), float32(fluid.domain.binWidth()),
		fluid.hydroParams(dt),
	); err != nil {
		return err
	}

	fluid.rngSeed += spectralHeads

	refPot := b.refPotential[:modes]
	copy(refPot, fluid.reciprocalPotential.Float32Slice()[:modes])
	if specPot != nil {
		for i := range refPot {
			refPot[i] += specPot[i]
		}
	}

	for head := range spectralHeads {
		if err := b.accountHead(fluid, head, modes, specPot, metric); err != nil {
			return err
		}
		headHeat := b.headHeat[head].Float32Slice()
		for i := range n {
			supplied := float64(originalHeat[i] * budget)
			remaining := float64(headHeat[i])
			if !finite(remaining) || remaining < 0 || remaining > supplied {
				return &CoupledStepError{"coherence heat budget", i, false, fmt.Sprintf("budget=%g remaining=%g", supplied, remaining)}
			}
			spent[i] += supplied - remaining
		}
	}

	for i := range n {
		remaining, err := debitHeadBudget(originalHeat[i], spent[i])
		if err != nil {
			return &CoupledStepError{"head reconciliation", i, false, err.Error()}
		}
		fluid.health.Sources.CouplingHeatExport += float64(originalHeat[i]) - float64(remaining)
		if err := fluid.materialWork(i, float64(remaining)-float64(heat[i])); err != nil {
			return err
		}
		heat[i] = remaining
	}

	if err := fluid.applyCoherenceImpulse(dt); err != nil {
		return err
	}
	copy(fluid.coherencePosition.Float32Slice()[:3*n], fluid.pos.Float32Slice()[:3*n])
	b.meanHeads(fluid)

	fluid.engine.CoherenceUpdateOscillatorPhases(
		fluid.phase, fluid.omega, fluid.amp,
		fluid.psiModeReal, fluid.psiModeImag, fluid.omegaLattice, fluid.gateWidth,
		fluid.anchorIdx, fluid.anchorWeight, fluid.numCarriers,
		n, modes,
		dt,
		1.0,
		gateMin, gateMax,
		fluid.binStarts, fluid.binnedIdx, fluid.binParams,
		modes,
		fluid.pos,
		float32(sigma),
		float32(fluid.rates.metabolicRate),
		weightFloor,
	)
	if err := fluid.engine.ReadPhaseLedger(fluid.phaseLedger, n); err != nil {
		return err
	}
	for i, value := range phase[:n] {
		if !finite(float64(value)) {
			return &CoupledStepError{"phase synchronization", i, true, "nonfinite phase"}
		}
	}
	fluid.stability.invalidate()
	fluid.checkpoints.invalidate()
	return fluid.accountPhase()
}
