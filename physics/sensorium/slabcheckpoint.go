package sensorium

/*
slabSnapshot stores reusable host backing slices for a distributed slab's
mutable state, including per-particle identity metadata that can shift during
cross-slab migration.
*/
type slabSnapshot struct {
	particles         int
	waveReady         bool
	rngSeed           uint32
	health            PhysicsHealth
	physicalTime      float64
	lastPhaseRate     float64
	previousPotential []float32
	stability         stabilityCache

	bytesCol   []int64
	seqs       []int64
	tokenIDs   []int64
	contentIDs []int64
	clamped    []bool
	dark       []bool

	hydro             []uint32
	gravity           []uint32
	psiRe             []uint32
	psiIm             []uint32
	psiStartRe        []uint32
	psiStartIm        []uint32
	psiModeReal       []uint32
	psiModeImag       []uint32
	psiRealHeads      [spectralHeads][]uint32
	psiImagHeads      [spectralHeads][]uint32
	pos               []uint32
	vel               []uint32
	mass              []uint32
	coherencePosition []uint32
	pilotPrevious     []uint32
	heat              []uint32
	materialEnergy    []uint32
	oscEnergy         []uint32
	phase             []uint32
	omega             []uint32
	amp               []uint32
	phasePrior        []uint32
}

func (s *slabSnapshot) copyWords(dst *[]uint32, src []uint32) {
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

func (s *slabSnapshot) copyFloats(dst *[]float32, src []float32) {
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

func (s *slabSnapshot) copyInt64s(dst *[]int64, src []int64) {
	n := len(src)
	if n == 0 {
		*dst = (*dst)[:0]
		return
	}
	if cap(*dst) < n {
		*dst = make([]int64, n)
	} else {
		*dst = (*dst)[:n]
	}
	copy(*dst, src)
}

func (s *slabSnapshot) copyBools(dst *[]bool, src []bool) {
	n := len(src)
	if n == 0 {
		*dst = (*dst)[:0]
		return
	}
	if cap(*dst) < n {
		*dst = make([]bool, n)
	} else {
		*dst = (*dst)[:n]
	}
	copy(*dst, src)
}

func (s *slabSnapshot) copyFrom(src *slabSnapshot) {
	s.particles = src.particles
	s.waveReady = src.waveReady
	s.rngSeed = src.rngSeed
	s.health = src.health
	s.physicalTime = src.physicalTime
	s.lastPhaseRate = src.lastPhaseRate
	s.stability = src.stability
	s.copyFloats(&s.previousPotential, src.previousPotential)

	s.copyInt64s(&s.bytesCol, src.bytesCol)
	s.copyInt64s(&s.seqs, src.seqs)
	s.copyInt64s(&s.tokenIDs, src.tokenIDs)
	s.copyInt64s(&s.contentIDs, src.contentIDs)
	s.copyBools(&s.clamped, src.clamped)
	s.copyBools(&s.dark, src.dark)

	s.copyWords(&s.hydro, src.hydro)
	s.copyWords(&s.gravity, src.gravity)
	s.copyWords(&s.psiRe, src.psiRe)
	s.copyWords(&s.psiIm, src.psiIm)
	s.copyWords(&s.psiStartRe, src.psiStartRe)
	s.copyWords(&s.psiStartIm, src.psiStartIm)
	s.copyWords(&s.psiModeReal, src.psiModeReal)
	s.copyWords(&s.psiModeImag, src.psiModeImag)
	for head := range spectralHeads {
		s.copyWords(&s.psiRealHeads[head], src.psiRealHeads[head])
		s.copyWords(&s.psiImagHeads[head], src.psiImagHeads[head])
	}

	s.copyWords(&s.pos, src.pos)
	s.copyWords(&s.vel, src.vel)
	s.copyWords(&s.mass, src.mass)
	s.copyWords(&s.coherencePosition, src.coherencePosition)
	s.copyWords(&s.pilotPrevious, src.pilotPrevious)
	s.copyWords(&s.heat, src.heat)
	s.copyWords(&s.materialEnergy, src.materialEnergy)
	s.copyWords(&s.oscEnergy, src.oscEnergy)
	s.copyWords(&s.phase, src.phase)
	s.copyWords(&s.omega, src.omega)
	s.copyWords(&s.amp, src.amp)
	s.copyWords(&s.phasePrior, src.phasePrior)
}

func (s *slabSnapshot) capture(slab *Slab) {
	slab.engine.Synchronize()

	s.particles = slab.particles
	s.waveReady = slab.waveProjectionReady
	s.rngSeed = slab.rngSeed
	s.health = slab.health
	s.physicalTime = slab.physicalTime
	s.lastPhaseRate = slab.lastPhaseRate
	s.stability = slab.stability
	s.copyFloats(&s.previousPotential, slab.previousPotential)

	s.copyInt64s(&s.bytesCol, slab.bytesCol)
	s.copyInt64s(&s.seqs, slab.seqs)
	s.copyInt64s(&s.tokenIDs, slab.tokenIDs)
	s.copyInt64s(&s.contentIDs, slab.contentIDs)
	s.copyBools(&s.clamped, slab.clamped)
	s.copyBools(&s.dark, slab.dark)

	s.copyWords(&s.hydro, slab.hydro.UInt32Slice())
	s.copyWords(&s.gravity, slab.poisson.phiPadded.UInt32Slice())
	if slab.waveProjectionReady {
		s.copyWords(&s.psiRe, slab.psiRe.UInt32Slice())
		s.copyWords(&s.psiIm, slab.psiIm.UInt32Slice())
		s.copyWords(&s.psiStartRe, slab.psiStartRe.UInt32Slice())
		s.copyWords(&s.psiStartIm, slab.psiStartIm.UInt32Slice())
	} else {
		s.psiRe = s.psiRe[:0]
		s.psiIm = s.psiIm[:0]
		s.psiStartRe = s.psiStartRe[:0]
		s.psiStartIm = s.psiStartIm[:0]
	}
	s.copyWords(&s.psiModeReal, slab.psiModeReal.UInt32Slice())
	s.copyWords(&s.psiModeImag, slab.psiModeImag.UInt32Slice())
	for head := range spectralHeads {
		s.copyWords(&s.psiRealHeads[head], slab.psiRealHeads[head].UInt32Slice())
		s.copyWords(&s.psiImagHeads[head], slab.psiImagHeads[head].UInt32Slice())
	}

	n := slab.particles
	if n > 0 {
		s.copyWords(&s.pos, slab.pos.UInt32Slice()[:3*n])
		s.copyWords(&s.vel, slab.vel.UInt32Slice()[:3*n])
		s.copyWords(&s.mass, slab.mass.UInt32Slice()[:n])
		s.copyWords(&s.coherencePosition, slab.coherencePosition.UInt32Slice()[:3*n])
		s.copyWords(&s.pilotPrevious, slab.pilotPrevious.UInt32Slice()[:3*n])
		s.copyWords(&s.heat, slab.heat.UInt32Slice()[:n])
		s.copyWords(&s.materialEnergy, slab.materialEnergy.UInt32Slice()[:n])
		s.copyWords(&s.oscEnergy, slab.oscEnergy.UInt32Slice()[:n])
		s.copyWords(&s.phase, slab.phase.UInt32Slice()[:n])
		s.copyWords(&s.omega, slab.omega.UInt32Slice()[:n])
		s.copyWords(&s.amp, slab.amp.UInt32Slice()[:n])
		s.copyWords(&s.phasePrior, slab.phasePrior.UInt32Slice()[:n])
	}
}

func (s *slabSnapshot) restore(slab *Slab) {
	slab.engine.Synchronize()

	slab.allocateParticles(s.particles)
	slab.particles = s.particles

	slab.bytesCol = append(slab.bytesCol[:0], s.bytesCol...)
	slab.seqs = append(slab.seqs[:0], s.seqs...)
	slab.tokenIDs = append(slab.tokenIDs[:0], s.tokenIDs...)
	slab.contentIDs = append(slab.contentIDs[:0], s.contentIDs...)
	slab.clamped = append(slab.clamped[:0], s.clamped...)
	slab.dark = append(slab.dark[:0], s.dark...)

	copy(slab.hydro.UInt32Slice(), s.hydro)
	copy(slab.poisson.phiPadded.UInt32Slice(), s.gravity)
	if s.waveReady {
		copy(slab.psiRe.UInt32Slice(), s.psiRe)
		copy(slab.psiIm.UInt32Slice(), s.psiIm)
		copy(slab.psiStartRe.UInt32Slice(), s.psiStartRe)
		copy(slab.psiStartIm.UInt32Slice(), s.psiStartIm)
	} else {
		slab.psiRe.Zero()
		slab.psiIm.Zero()
		slab.psiStartRe.Zero()
		slab.psiStartIm.Zero()
	}
	copy(slab.psiModeReal.UInt32Slice(), s.psiModeReal)
	copy(slab.psiModeImag.UInt32Slice(), s.psiModeImag)
	for head := range spectralHeads {
		copy(slab.psiRealHeads[head].UInt32Slice(), s.psiRealHeads[head])
		copy(slab.psiImagHeads[head].UInt32Slice(), s.psiImagHeads[head])
	}

	n := s.particles
	if n > 0 {
		copy(slab.pos.UInt32Slice()[:3*n], s.pos)
		copy(slab.vel.UInt32Slice()[:3*n], s.vel)
		copy(slab.mass.UInt32Slice()[:n], s.mass)
		copy(slab.coherencePosition.UInt32Slice()[:3*n], s.coherencePosition)
		copy(slab.pilotPrevious.UInt32Slice()[:3*n], s.pilotPrevious)
		copy(slab.heat.UInt32Slice()[:n], s.heat)
		copy(slab.materialEnergy.UInt32Slice()[:n], s.materialEnergy)
		copy(slab.oscEnergy.UInt32Slice()[:n], s.oscEnergy)
		copy(slab.phase.UInt32Slice()[:n], s.phase)
		copy(slab.omega.UInt32Slice()[:n], s.omega)
		copy(slab.amp.UInt32Slice()[:n], s.amp)
		copy(slab.phasePrior.UInt32Slice()[:n], s.phasePrior)
	}

	slab.waveProjectionReady = s.waveReady
	slab.rngSeed = s.rngSeed
	slab.health = s.health
	slab.physicalTime = s.physicalTime
	slab.lastPhaseRate = s.lastPhaseRate
	copy(slab.previousPotential, s.previousPotential)
	slab.stability = s.stability
	_ = slab.ExportDual()
	slab.checkpoints.invalidate()
}

/*
slabCheckpoint provides reusable 2-level transactional rollback (macro step and
substep attempt) identified by explicit slot index for remote coordination.
*/
type slabCheckpoint struct {
	slots      [2]slabSnapshot
	slotGen    [2]uint64
	generation uint64
}

func (c *slabCheckpoint) ensureInit() {
	if c.generation == 0 {
		c.generation = 1
	}
}

func (c *slabCheckpoint) invalidate() {
	c.ensureInit()
	c.generation++
}

func (c *slabCheckpoint) captureSlot(slab *Slab, slot int) {
	c.ensureInit()
	if slot < 0 || slot >= len(c.slots) {
		slot = 1
	}
	if slot == 1 && c.slotGen[0] == c.generation {
		c.slots[1].copyFrom(&c.slots[0])
		c.slotGen[1] = c.generation
		return
	}
	c.slots[slot].capture(slab)
	c.slotGen[slot] = c.generation
}

func (c *slabCheckpoint) restoreSlot(slab *Slab, slot int) {
	c.ensureInit()
	if slot < 0 || slot >= len(c.slots) {
		slot = 1
	}
	c.slots[slot].restore(slab)
}
