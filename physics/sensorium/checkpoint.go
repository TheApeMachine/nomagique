package sensorium

/*
stateSnapshot retains reusable host backing slices for only the mutable
persistent buffers required to restore a transactional step or substep.
*/
type stateSnapshot struct {
	particles         int
	waveReady         bool
	rngSeed           uint32
	health            PhysicsHealth
	physicalTime      float64
	lastPhaseRate     float64
	previousPotential []float32
	stability         stabilityCache

	hydro        []uint32
	psiRe        []uint32
	psiIm        []uint32
	psiModeReal  []uint32
	psiModeImag  []uint32
	psiRealHeads [spectralHeads][]uint32
	psiImagHeads [spectralHeads][]uint32

	pos               []uint32
	vel               []uint32
	coherencePosition []uint32
	pilotPrevious     []uint32
	heat              []uint32
	materialEnergy    []uint32
	oscEnergy         []uint32
	phase             []uint32
	amp               []uint32
	phasePrior        []uint32
}

func (s *stateSnapshot) copyWords(dst *[]uint32, src []uint32) {
	n := len(src)
	if n == 0 {
		*dst = (*dst)[:0]
		return
	}
	if cap(*dst) < n {
		*dst = make([]uint32, n)
	} else {
		*dst = (*dst)[:n]
	}
	copy(*dst, src)
}

func (s *stateSnapshot) copyFloats(dst *[]float32, src []float32) {
	n := len(src)
	if n == 0 {
		*dst = (*dst)[:0]
		return
	}
	if cap(*dst) < n {
		*dst = make([]float32, n)
	} else {
		*dst = (*dst)[:n]
	}
	copy(*dst, src)
}

func (s *stateSnapshot) capture(fluid *workspace) {
	fluid.engine.Synchronize()

	s.particles = fluid.particles
	s.waveReady = fluid.waveProjectionReady
	s.rngSeed = fluid.rngSeed
	s.health = fluid.health
	s.physicalTime = fluid.physicalTime
	s.lastPhaseRate = fluid.lastPhaseRate
	s.stability = fluid.stability
	s.copyFloats(&s.previousPotential, fluid.previousPotential)

	s.copyWords(&s.hydro, fluid.hydro.UInt32Slice())
	if fluid.waveProjectionReady {
		s.copyWords(&s.psiRe, fluid.psiRe.UInt32Slice())
		s.copyWords(&s.psiIm, fluid.psiIm.UInt32Slice())
	} else {
		s.psiRe = s.psiRe[:0]
		s.psiIm = s.psiIm[:0]
	}
	s.copyWords(&s.psiModeReal, fluid.psiModeReal.UInt32Slice())
	s.copyWords(&s.psiModeImag, fluid.psiModeImag.UInt32Slice())
	for head := range spectralHeads {
		s.copyWords(&s.psiRealHeads[head], fluid.psiRealHeads[head].UInt32Slice())
		s.copyWords(&s.psiImagHeads[head], fluid.psiImagHeads[head].UInt32Slice())
	}

	n := fluid.particles
	if n > 0 {
		s.copyWords(&s.pos, fluid.pos.UInt32Slice()[:3*n])
		s.copyWords(&s.vel, fluid.vel.UInt32Slice()[:3*n])
		s.copyWords(&s.coherencePosition, fluid.coherencePosition.UInt32Slice()[:3*n])
		s.copyWords(&s.pilotPrevious, fluid.pilotPrevious.UInt32Slice()[:3*n])
		s.copyWords(&s.heat, fluid.heat.UInt32Slice()[:n])
		s.copyWords(&s.materialEnergy, fluid.materialEnergy.UInt32Slice()[:n])
		s.copyWords(&s.oscEnergy, fluid.oscEnergy.UInt32Slice()[:n])
		s.copyWords(&s.phase, fluid.phase.UInt32Slice()[:n])
		s.copyWords(&s.amp, fluid.amp.UInt32Slice()[:n])
		s.copyWords(&s.phasePrior, fluid.phasePrior.UInt32Slice()[:n])
	}
}

func (s *stateSnapshot) restore(fluid *workspace) {
	fluid.engine.Synchronize()

	if fluid.particles != s.particles {
		fluid.allocateParticles(s.particles)
	}

	copy(fluid.hydro.UInt32Slice(), s.hydro)
	if s.waveReady {
		copy(fluid.psiRe.UInt32Slice(), s.psiRe)
		copy(fluid.psiIm.UInt32Slice(), s.psiIm)
	} else {
		fluid.psiRe.Zero()
		fluid.psiIm.Zero()
	}
	copy(fluid.psiModeReal.UInt32Slice(), s.psiModeReal)
	copy(fluid.psiModeImag.UInt32Slice(), s.psiModeImag)
	for head := range spectralHeads {
		copy(fluid.psiRealHeads[head].UInt32Slice(), s.psiRealHeads[head])
		copy(fluid.psiImagHeads[head].UInt32Slice(), s.psiImagHeads[head])
	}

	n := s.particles
	if n > 0 {
		copy(fluid.pos.UInt32Slice()[:3*n], s.pos)
		copy(fluid.vel.UInt32Slice()[:3*n], s.vel)
		copy(fluid.coherencePosition.UInt32Slice()[:3*n], s.coherencePosition)
		copy(fluid.pilotPrevious.UInt32Slice()[:3*n], s.pilotPrevious)
		copy(fluid.heat.UInt32Slice()[:n], s.heat)
		copy(fluid.materialEnergy.UInt32Slice()[:n], s.materialEnergy)
		copy(fluid.oscEnergy.UInt32Slice()[:n], s.oscEnergy)
		copy(fluid.phase.UInt32Slice()[:n], s.phase)
		copy(fluid.amp.UInt32Slice()[:n], s.amp)
		copy(fluid.phasePrior.UInt32Slice()[:n], s.phasePrior)
	}

	fluid.waveProjectionReady = s.waveReady
	fluid.rngSeed = s.rngSeed
	fluid.health = s.health
	fluid.physicalTime = s.physicalTime
	fluid.lastPhaseRate = s.lastPhaseRate
	copy(fluid.previousPotential, s.previousPotential)
	fluid.stability = s.stability
	_ = fluid.exportDual()
	fluid.checkpoints.invalidate()
}

/*
checkpointStack eliminates per-step heap allocations and skips redundant
captures when no state-mutating operation occurred since the previous snapshot.
*/
type checkpointStack struct {
	slots         [3]stateSnapshot
	closures      [3]func()
	slotGen       [3]uint64
	generation    uint64
	inStep        bool
	macroCaptured bool
	macroIdx      int
}

func (c *checkpointStack) ensureInit() {
	if c.generation == 0 {
		c.generation = 1
	}
}

func (c *checkpointStack) ensureClosures(fluid *workspace) {
	if c.closures[0] != nil {
		return
	}
	for i := range c.closures {
		slot := &c.slots[i]
		c.closures[i] = func() { slot.restore(fluid) }
	}
}

func (c *checkpointStack) invalidate() {
	c.ensureInit()
	c.generation++
}

func (c *checkpointStack) beginStep(fluid *workspace) func() {
	c.ensureInit()
	c.ensureClosures(fluid)
	c.inStep = true
	c.macroCaptured = false
	c.slots[0].capture(fluid)
	c.slotGen[0] = c.generation
	return c.closures[0]
}

func (c *checkpointStack) endStep() {
	c.inStep = false
	c.macroCaptured = false
}

func (c *checkpointStack) capture(fluid *workspace) func() {
	c.ensureInit()
	if !c.inStep {
		snap := &stateSnapshot{}
		snap.capture(fluid)
		return func() { snap.restore(fluid) }
	}
	c.ensureClosures(fluid)
	if !c.macroCaptured {
		c.macroCaptured = true
		if c.slotGen[0] == c.generation {
			c.macroIdx = 0
			return c.closures[0]
		}
		c.macroIdx = 1
		c.slots[1].capture(fluid)
		c.slotGen[1] = c.generation
		return c.closures[1]
	}
	if c.slotGen[c.macroIdx] == c.generation {
		return c.closures[c.macroIdx]
	}
	c.slots[2].capture(fluid)
	c.slotGen[2] = c.generation
	return c.closures[2]
}
