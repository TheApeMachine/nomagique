package sensorium

import (
	"fmt"
	"math"
	"sort"
)

/*
AnchorCandidate advertises one local high-amplitude oscillator for global mode
anchoring and distributed spatial projection.
*/
type AnchorCandidate struct {
	Mode      int
	ContentID int64
	Amp       float32
	Pos       [3]float32
	CohPos    [3]float32
}

/*
GlobalAnchors carries the merged global top-K anchor set for every spectral
mode across all slabs, including pre- and post-motion global coordinates.
*/
type GlobalAnchors struct {
	UniquePos        []float32
	UniqueCohPos     []float32
	UniqueContentIDs []int64
	ModeSlot         []int32
	ModeWeight       []float32
}

/*
CoherenceAccumResult returns raw 32-byte mode accumulators across all 8
spectral heads from one slab for associative global reduction.
*/
type CoherenceAccumResult struct {
	RawWords []uint32
}

/*
CoherenceGPEResult returns partial per-mode reciprocal potentials and anchor
reaction forces accumulated by one slab.
*/
type CoherenceGPEResult struct {
	LocalPotential []float32
	ReactionForce  []float32
}

/*
PhaseSummary reports local phase gradient dissipation, drive work, and max
phase velocity across owned oscillators on one slab.
*/
type PhaseSummary struct {
	MaxRate        float64
	PotentialWork  float64
	DriveWork      float64
	Dissipation    float64
	PhasePotential float64
}

type slabCoherence struct {
	accums      [spectralHeads]*Buffer
	waveLedger  [spectralHeads]*Buffer
	oldRe       [spectralHeads]*Buffer
	oldIm       [spectralHeads]*Buffer
	occupation  [spectralHeads]*Buffer
	occStatus   [spectralHeads]*Buffer
	potStatus   *Buffer
	localPot    *Buffer
	anchorIdx   *Buffer
	anchorW     *Buffer
	projPos     *Buffer
	projWeight  *Buffer

	augCap     int
	augPos     *Buffer
	augCohPos  *Buffer
	augOmega   *Buffer
	augAmp     *Buffer
	augRecAmp  *Buffer
	augPhase   *Buffer
	augForce   *Buffer
	augFStatus *Buffer
	augLedger  *Buffer
	headPhase  [spectralHeads]*Buffer
	headHeat   [spectralHeads]*Buffer
	headFStat  [spectralHeads]*Buffer

	originalHeat []float32
	spent        []float64
	potential    []float32
	refPotential []float32
	stageRe      []float32
	stageIm      []float32
	headSpent    []float32
	buckets      [][]int
}

func (w *slabCoherence) allocateModes(slab *Slab, modes int) {
	w.closeModes()
	m := uint64(modes)
	for head := range spectralHeads {
		w.accums[head] = slab.gpu(m * 8 * 4)
		w.waveLedger[head] = slab.gpu(m * 6 * 4)
		w.oldRe[head] = slab.gpu(m * 4)
		w.oldIm[head] = slab.gpu(m * 4)
		w.occupation[head] = slab.gpu(m * 4)
		w.occStatus[head] = slab.gpu(m * 4)
	}
	w.potStatus = slab.gpu(m * 4)
	w.localPot = slab.gpu(m * 4)
	w.anchorIdx = slab.gpu(m * uint64(modeAnchors) * 4)
	w.anchorW = slab.gpu(m * uint64(modeAnchors) * 4)
	w.projPos = slab.gpu(m * uint64(modeAnchors) * 12)
	w.projWeight = slab.gpu(m * uint64(modeAnchors) * 4)

	w.potential = make([]float32, modes)
	w.refPotential = make([]float32, modes)
	w.stageRe = make([]float32, modes)
	w.stageIm = make([]float32, modes)
	w.buckets = make([][]int, modes)
	w.zeroModes()
}

func (w *slabCoherence) zeroModes() {
	for head := range spectralHeads {
		for _, b := range []*Buffer{
			w.accums[head], w.waveLedger[head], w.oldRe[head],
			w.oldIm[head], w.occupation[head], w.occStatus[head],
		} {
			if b != nil {
				b.Zero()
			}
		}
	}
	for _, b := range []*Buffer{w.potStatus, w.localPot, w.anchorW, w.projPos, w.projWeight} {
		if b != nil {
			b.Zero()
		}
	}
	if w.anchorIdx != nil {
		fillInt32(w.anchorIdx.Int32Slice(), -1)
	}
}

func (w *slabCoherence) ensureAugmented(slab *Slab, need int) {
	if need <= w.augCap && w.augPos != nil {
		return
	}
	w.closeAugmented()
	if need <= 0 {
		need = 1
	}
	capN := max(need, int(slab.domain.MaxModes), 64)
	u := uint64(capN)
	w.augPos = slab.gpu(u * 12)
	w.augCohPos = slab.gpu(u * 12)
	w.augOmega = slab.gpu(u * 4)
	w.augAmp = slab.gpu(u * 4)
	w.augRecAmp = slab.gpu(u * 4)
	w.augPhase = slab.gpu(u * 4)
	w.augForce = slab.gpu(u * 12)
	w.augFStatus = slab.gpu(u * 4)
	w.augLedger = slab.gpu(u * 24)
	for head := range spectralHeads {
		w.headPhase[head] = slab.gpu(u * 4)
		w.headHeat[head] = slab.gpu(u * 4)
		w.headFStat[head] = slab.gpu(u * 4)
	}
	w.augCap = capN
}

func (w *slabCoherence) closeAugmented() {
	for _, b := range []*Buffer{
		w.augPos, w.augCohPos, w.augOmega, w.augAmp, w.augRecAmp,
		w.augPhase, w.augForce, w.augFStatus, w.augLedger,
	} {
		if b != nil {
			b.Close()
		}
	}
	w.augPos = nil
	w.augCohPos = nil
	w.augOmega = nil
	w.augAmp = nil
	w.augRecAmp = nil
	w.augPhase = nil
	w.augForce = nil
	w.augFStatus = nil
	w.augLedger = nil
	for head := range spectralHeads {
		for _, b := range []*Buffer{w.headPhase[head], w.headHeat[head], w.headFStat[head]} {
			if b != nil {
				b.Close()
			}
		}
		w.headPhase[head] = nil
		w.headHeat[head] = nil
		w.headFStat[head] = nil
	}
	w.augCap = 0
}

func (w *slabCoherence) closeModes() {
	for head := range spectralHeads {
		for _, b := range []*Buffer{
			w.accums[head], w.waveLedger[head], w.oldRe[head],
			w.oldIm[head], w.occupation[head], w.occStatus[head],
		} {
			if b != nil {
				b.Close()
			}
		}
		w.accums[head] = nil
		w.waveLedger[head] = nil
		w.oldRe[head] = nil
		w.oldIm[head] = nil
		w.occupation[head] = nil
		w.occStatus[head] = nil
	}
	for _, b := range []*Buffer{w.potStatus, w.localPot, w.anchorIdx, w.anchorW, w.projPos, w.projWeight} {
		if b != nil {
			b.Close()
		}
	}
	w.potStatus = nil
	w.localPot = nil
	w.anchorIdx = nil
	w.anchorW = nil
	w.projPos = nil
	w.projWeight = nil
}

func (w *slabCoherence) close() {
	w.closeAugmented()
	w.closeModes()
}

func (w *slabCoherence) topCandidates(slab *Slab) []AnchorCandidate {
	modes := int(slab.domain.MaxModes)
	domega := slab.domain.binWidth()
	if slab.particles == 0 || !(domega > 0) {
		return nil
	}
	if len(w.buckets) < modes {
		w.buckets = make([][]int, modes)
	}
	for mode := range modes {
		w.buckets[mode] = w.buckets[mode][:0]
	}

	omega := slab.omega.Float32Slice()
	amp := slab.amp.Float32Slice()
	pos := slab.pos.Float32Slice()
	coh := slab.coherencePosition.Float32Slice()
	omegaMin := slab.domain.OmegaMin

	for p := range slab.particles {
		bin := max(int(math.Round((float64(omega[p])-omegaMin)/domega)), 0)
		if bin >= modes {
			bin = modes - 1
		}
		w.buckets[bin] = append(w.buckets[bin], p)
	}

	var out []AnchorCandidate
	for mode := range modes {
		members := w.buckets[mode]
		if len(members) == 0 {
			continue
		}
		sort.Slice(members, func(l, r int) bool {
			li, ri := members[l], members[r]
			if amp[li] != amp[ri] {
				return amp[li] > amp[ri]
			}
			return slab.contentIDs[li] < slab.contentIDs[ri]
		})
		if len(members) > modeAnchors {
			members = members[:modeAnchors]
		}
		for _, p := range members {
			out = append(out, AnchorCandidate{
				Mode:      mode,
				ContentID: slab.contentIDs[p],
				Amp:       amp[p],
				Pos:       [3]float32{pos[3*p], pos[3*p+1], pos[3*p+2]},
				CohPos:    [3]float32{coh[3*p], coh[3*p+1], coh[3*p+2]},
			})
		}
	}
	return out
}

func (w *slabCoherence) prepareAnchors(nLocal, modes int, anchors GlobalAnchors) int {
	numUnique := len(anchors.UniqueContentIDs)
	idx := w.anchorIdx.Int32Slice()
	weight := w.anchorW.Float32Slice()
	fillInt32(idx, -1)
	clear(weight)

	projPos := w.projPos.Float32Slice()
	projW := w.projWeight.Float32Slice()
	clear(projPos)
	clear(projW)

	slots := min(len(anchors.ModeSlot), modes*modeAnchors)
	for k := range slots {
		u := int(anchors.ModeSlot[k])
		wt := anchors.ModeWeight[k]
		if u < 0 || u >= numUnique || wt == 0 {
			continue
		}
		idx[k] = int32(nLocal + u)
		weight[k] = wt
		copy(projPos[3*k:3*k+3], anchors.UniquePos[3*u:3*u+3])
		projW[k] = wt
	}
	return nLocal + numUnique
}

func (w *slabCoherence) accumulate(slab *Slab, dt float32, globalSigma float64, anchors GlobalAnchors) (CoherenceAccumResult, error) {
	slab.engine.Synchronize()
	modes := int(slab.domain.MaxModes)
	n := slab.particles
	numUnique := len(anchors.UniqueContentIDs)
	nAug := w.prepareAnchors(n, modes, anchors)

	wordsPerHead := modes * 8
	rawWords := make([]uint32, spectralHeads*wordsPerHead)
	if n == 0 {
		w.zeroModes()
		return CoherenceAccumResult{RawWords: rawWords}, nil
	}

	w.ensureAugmented(slab, nAug)
	if cap(w.originalHeat) < n {
		w.originalHeat = make([]float32, n)
		w.spent = make([]float64, n)
		w.headSpent = make([]float32, n)
	}
	originalHeat := w.originalHeat[:n]
	copy(originalHeat, slab.heat.Float32Slice()[:n])
	clear(w.spent[:n])
	clear(w.headSpent[:n])

	ampSrc := slab.amp.Float32Slice()[:n]
	omegaSrc := slab.omega.Float32Slice()[:n]
	phaseSrc := slab.phase.Float32Slice()[:n]
	posSrc := slab.pos.Float32Slice()[:3*n]
	cohSrc := slab.coherencePosition.Float32Slice()[:3*n]

	augPos := w.augPos.Float32Slice()[:3*nAug]
	augCoh := w.augCohPos.Float32Slice()[:3*nAug]
	augOmega := w.augOmega.Float32Slice()[:nAug]
	augAmp := w.augAmp.Float32Slice()[:nAug]
	augRec := w.augRecAmp.Float32Slice()[:nAug]
	augPhase := w.augPhase.Float32Slice()[:nAug]

	copy(augPos[:3*n], posSrc)
	copy(augPos[3*n:3*nAug], anchors.UniquePos[:3*numUnique])
	copy(augCoh[:3*n], cohSrc)
	copy(augCoh[3*n:3*nAug], anchors.UniqueCohPos[:3*numUnique])
	copy(augOmega[:n], omegaSrc)
	clear(augOmega[n:nAug])
	copy(augAmp[:n], ampSrc)
	clear(augAmp[n:nAug])
	copy(augPhase[:n], phaseSrc)
	clear(augPhase[n:nAug])

	budget := 1 / float32(spectralHeads)
	for i := range n {
		required := ((float32(slab.rates.metabolicRate) * dt) * ampSrc[i]) * ampSrc[i]
		available := originalHeat[i] * budget
		if !finite(float64(required)) || required < 0 {
			return CoherenceAccumResult{}, &CoupledStepError{"reciprocal coefficient", i, false, "invalid budget"}
		}
		fraction := float32(1)
		if required > 0 {
			fraction = min(required, available) / required
		}
		augRec[i] = ampSrc[i] * float32(math.Sqrt(float64(fraction)))
	}
	clear(augRec[n:nAug])

	gateMin := float32(slab.domain.linewidthMin())
	gateMax := float32(slab.domain.linewidthMax())
	for head := range spectralHeads {
		offset := float64(head) * (2 * math.Pi) / float64(spectralHeads)
		w.accums[head].Zero()
		hh := w.headHeat[head].Float32Slice()[:nAug]
		hp := w.headPhase[head].Float32Slice()[:nAug]
		clear(hh[n:nAug])
		clear(hp[n:nAug])
		for p := range n {
			hh[p] = originalHeat[p] * budget
			hp[p] = float32(wrapPhase(float64(phaseSrc[p]) + offset))
		}
		slab.engine.CoherenceAccumulateForces(
			w.headPhase[head], w.augOmega, w.augAmp, w.augPos,
			slab.omegaLattice, slab.gateWidth, w.anchorIdx, w.anchorW,
			w.accums[head], slab.binStarts, slab.binnedIdx, slab.binParams,
			modes, w.headHeat[head], nAug, slab.numCarriers, modes,
			dt, float32(slab.rates.metabolicRate), gateMin, gateMax, 0, float32(globalSigma),
		)
	}
	slab.engine.Synchronize()
	for head := range spectralHeads {
		copy(rawWords[head*wordsPerHead:(head+1)*wordsPerHead], w.accums[head].UInt32Slice()[:wordsPerHead])
	}
	return CoherenceAccumResult{RawWords: rawWords}, nil
}

func (w *slabCoherence) gpeAndReciprocal(slab *Slab, dt float32, globalWords []uint32, globalSigma float64, anchors GlobalAnchors, rngSeed uint32) (CoherenceGPEResult, error) {
	slab.engine.Synchronize()
	modes := int(slab.domain.MaxModes)
	n := slab.particles
	numUnique := len(anchors.UniqueContentIDs)
	nAug := w.prepareAnchors(n, modes, anchors)
	wordsPerHead := modes * 8

	anchorEps := float32(math.Sqrt(1.0 / float64(uint32(1)<<23)))
	gateMin := float32(slab.domain.linewidthMin())
	gateMax := float32(slab.domain.linewidthMax())

	w.ensureAugmented(slab, nAug)
	for head := range spectralHeads {
		copy(w.accums[head].UInt32Slice()[:wordsPerHead], globalWords[head*wordsPerHead:(head+1)*wordsPerHead])
		copy(w.oldRe[head].Float32Slice()[:modes], slab.psiRealHeads[head].Float32Slice()[:modes])
		copy(w.oldIm[head].Float32Slice()[:modes], slab.psiImagHeads[head].Float32Slice()[:modes])

		slab.engine.CoherenceGPEStepWithLedger(
			w.headPhase[head], w.augOmega, w.augAmp,
			slab.psiRealHeads[head], slab.psiImagHeads[head],
			slab.omegaLattice, slab.gateWidth,
			slab.kineticReal, slab.kineticImag,
			w.anchorIdx, w.anchorW, w.accums[head],
			slab.numCarriers, w.augPos,
			slab.spectralPotential, slab.spectralMetric, w.waveLedger[head],
			nAug, modes, dt,
			float32(slab.physics.Units.Hbar), float32(massEff),
			float32(slab.rates.gInteraction), float32(slab.rates.energyDecay), 0,
			float32(slab.domain.invDomega2()), rngSeed+uint32(2*head), anchorEps, 0,
			float32(slab.rates.metabolicRate), gateMin, gateMax, 0, float32(globalSigma),
		)
	}
	slab.rngSeed = rngSeed + spectralHeads

	res := CoherenceGPEResult{
		LocalPotential: make([]float32, modes),
		ReactionForce:  make([]float32, 3*numUnique),
	}
	if n == 0 {
		slab.engine.Synchronize()
		return res, nil
	}

	w.augForce.Zero()
	if err := slab.engine.ReciprocalBatch(
		w.augPos, w.augCohPos, w.augRecAmp, w.augOmega,
		slab.omegaLattice, slab.gateWidth, w.anchorIdx, w.anchorW,
		w.oldRe[:], w.oldIm[:], w.waveLedger[:], w.occupation[:],
		w.augForce, w.localPot,
		w.occStatus[:], w.potStatus, w.headFStat[:], w.augFStatus,
		nAug, modes, modeAnchors, float32(globalSigma), float32(slab.domain.binWidth()),
		slab.globalHydroParams(dt),
	); err != nil {
		return CoherenceGPEResult{}, err
	}
	copy(res.LocalPotential, w.localPot.Float32Slice()[:modes])
	if numUnique > 0 {
		copy(res.ReactionForce, w.augForce.Float32Slice()[3*n:3*nAug])
	}
	return res, nil
}

func (w *slabCoherence) commit(slab *Slab, dt float32, globalPot, globalReaction []float32, globalSigma float64, anchors GlobalAnchors, countWaveLedger bool) error {
	slab.engine.Synchronize()
	modes := int(slab.domain.MaxModes)
	n := slab.particles
	numUnique := len(anchors.UniqueContentIDs)
	nAug := n + numUnique

	var specPot, metric []float32
	if slab.spectralPotential != nil {
		specPot = slab.spectralPotential.Float32Slice()[:modes]
	}
	if slab.spectralMetric != nil {
		metric = slab.spectralMetric.Float32Slice()[:modes]
	}

	copy(w.refPotential[:modes], globalPot[:modes])
	if specPot != nil {
		for i := range w.refPotential[:modes] {
			w.refPotential[i] += specPot[i]
		}
	}

	if countWaveLedger {
		slab.health.Wave = WaveHealth{}
		for head := range spectralHeads {
			if err := w.accountHead(slab, head, modes, specPot, metric); err != nil {
				return err
			}
		}
	}

	if n > 0 {
		budget := 1 / float32(spectralHeads)
		originalHeat := w.originalHeat[:n]
		spent := w.spent[:n]
		for head := range spectralHeads {
			hh := w.headHeat[head].Float32Slice()[:n]
			for i := range n {
				supplied := float64(originalHeat[i] * budget)
				remaining := float64(hh[i])
				if !finite(remaining) || remaining < 0 || remaining > supplied {
					return &CoupledStepError{"coherence heat budget", i, false, fmt.Sprintf("budget=%g remaining=%g", supplied, remaining)}
				}
				spent[i] += supplied - remaining
			}
		}
		heat := slab.heat.Float32Slice()[:n]
		for i := range n {
			remaining, err := debitHeadBudget(originalHeat[i], spent[i])
			if err != nil {
				return &CoupledStepError{"head reconciliation", i, false, err.Error()}
			}
			slab.health.Sources.CouplingHeatExport += float64(originalHeat[i]) - float64(remaining)
			if err := slab.materialWork(i, float64(remaining)-float64(heat[i])); err != nil {
				return err
			}
			heat[i] = remaining
		}

		// Apply local direct forces + anchor reaction forces routed back by ContentID.
		force := w.augForce.Float32Slice()[:3*n]
		if numUnique > 0 && len(globalReaction) == 3*numUnique {
			owned := make(map[int64]int, n)
			for i, cid := range slab.contentIDs {
				owned[cid] = i
			}
			for u, cid := range anchors.UniqueContentIDs {
				if idx, ok := owned[cid]; ok {
					force[3*idx+0] += globalReaction[3*u+0]
					force[3*idx+1] += globalReaction[3*u+1]
					force[3*idx+2] += globalReaction[3*u+2]
				}
			}
		}
		if err := w.applyImpulse(slab, force, dt); err != nil {
			return err
		}
		copy(slab.coherencePosition.Float32Slice()[:3*n], slab.pos.Float32Slice()[:3*n])
	}

	w.meanHeads(slab)

	if n > 0 {
		gateMin := float32(slab.domain.linewidthMin())
		gateMax := float32(slab.domain.linewidthMax())
		slab.engine.CoherenceUpdateOscillatorPhases(
			w.augPhase, w.augOmega, w.augAmp,
			slab.psiModeReal, slab.psiModeImag, slab.omegaLattice, slab.gateWidth,
			w.anchorIdx, w.anchorW, slab.numCarriers,
			nAug, modes, dt, 1.0, gateMin, gateMax,
			slab.binStarts, slab.binnedIdx, slab.binParams, modes,
			w.augPos, float32(globalSigma), float32(slab.rates.metabolicRate), 0,
		)
		if err := slab.engine.ReadPhaseLedger(w.augLedger, nAug); err != nil {
			return err
		}
		copy(slab.phase.Float32Slice()[:n], w.augPhase.Float32Slice()[:n])
		if err := w.accountPhase(slab); err != nil {
			return err
		}
	}

	slab.stability.invalidate()
	slab.checkpoints.invalidate()
	return nil
}

func (w *slabCoherence) meanHeads(slab *Slab) {
	slab.engine.Synchronize()
	modes := int(slab.domain.MaxModes)
	realSlice := slab.psiModeReal.Float32Slice()
	imagSlice := slab.psiModeImag.Float32Slice()
	var heads, headImag [spectralHeads][]float32
	for head := range spectralHeads {
		heads[head] = slab.psiRealHeads[head].Float32Slice()
		headImag[head] = slab.psiImagHeads[head].Float32Slice()
	}
	scale := float32(spectralHeads)
	for mode := range modes {
		var sumRe, sumIm float32
		for head := range spectralHeads {
			sumRe += heads[head][mode]
			sumIm += headImag[head][mode]
		}
		realSlice[mode] = sumRe / scale
		imagSlice[mode] = sumIm / scale
	}
}

func (w *slabCoherence) accountHead(slab *Slab, head, modes int, specPot, metric []float32) error {
	acc := w.accums[head].Float32Slice()
	ledger := w.waveLedger[head].Float32Slice()
	oldRe := w.oldRe[head].Float32Slice()[:modes]
	oldIm := w.oldIm[head].Float32Slice()[:modes]
	potential := w.potential[:modes]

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

	dw := slab.domain.binWidth()
	hbar := slab.physics.Units.Hbar
	gInt := slab.rates.gInteraction

	oldPotential := slab.previousPotential[head*modes : (head+1)*modes]
	oldH, err := spectralGeometryEnergy(oldRe, oldIm, oldPotential, metric, dw, hbar, massEff, gInt, 0)
	if err != nil {
		return err
	}
	currentH, err := spectralGeometryEnergy(oldRe, oldIm, potential, metric, dw, hbar, massEff, gInt, 0)
	if err != nil {
		return err
	}

	var stages [3]waveEnergy
	re, im := w.stageRe[:modes], w.stageIm[:modes]
	for stage := range 3 {
		for i := range modes {
			re[i] = ledger[6*i+2*stage]
			im[i] = ledger[6*i+2*stage+1]
		}
		stages[stage], err = spectralGeometryEnergy(re, im, potential, metric, dw, hbar, massEff, gInt, 0)
		if err != nil {
			return &CoupledStepError{"GPE stage ledger", stage, true, err.Error()}
		}
	}

	referenceH, err := spectralGeometryEnergy(oldRe, oldIm, w.refPotential[:modes], metric, dw, hbar, massEff, gInt, 0)
	if err != nil {
		return err
	}

	s := &slab.health.Sources
	s.CoherenceParameterWork += referenceH.total() - oldH.total()
	s.CoherenceMotionPotentialChange += currentH.total() - referenceH.total()
	s.CoherencePotentialWork += currentH.total() - oldH.total()
	s.ConservativeWaveError += stages[0].total() - currentH.total()
	s.CoherenceDampingWork += stages[1].total() - stages[0].total()
	s.CoherenceDriveWork += stages[2].total() - stages[1].total()
	s.CoherenceDampingNorm += stages[1].Norm - stages[0].Norm
	s.CoherenceDriveNorm += stages[2].Norm - stages[1].Norm

	hWave := &slab.health.Wave
	last := stages[2]
	hWave.Norm += last.Norm
	hWave.Kinetic += last.Kinetic
	hWave.Potential += last.Potential
	hWave.Nonlinear += last.Nonlinear
	hWave.Chemical += last.Chemical
	copy(oldPotential, potential)
	return nil
}

func (w *slabCoherence) applyImpulse(slab *Slab, force []float32, dt float32) error {
	velocity, mass := slab.vel.Float32Slice(), slab.mass.Float32Slice()
	for i := range slab.particles {
		var f2 float64
		for a := range 3 {
			f := float64(force[3*i+a])
			if !finite(f) {
				return &CoupledStepError{"coherence force", i, true, "nonfinite force"}
			}
			f2 += f * f
		}
		displacement := 0.5 * float64(dt) * float64(dt) * math.Sqrt(f2) / float64(mass[i])
		if displacement > slab.physics.ParticleCells*slab.domain.GridSpacing() {
			return &CoupledStepError{"coherence impulse", i, true, "unresolved force displacement"}
		}
	}
	for i := range slab.particles {
		var work float64
		for a := range 3 {
			j := 3*i + a
			old := float64(velocity[j])
			next := float32(old + float64(dt)*float64(force[j])/float64(mass[i]))
			if !finite(float64(next)) {
				return &CoupledStepError{"coherence impulse", i, true, "velocity overflow"}
			}
			work += 0.5 * float64(mass[i]) * (float64(next) - old) * (float64(next) + old)
			velocity[j] = next
		}
		if err := slab.materialWork(i, work); err != nil {
			return err
		}
		slab.health.Sources.CoherenceMechanicalWork += work
	}
	return nil
}

func (w *slabCoherence) accountPhase(slab *Slab) error {
	values, prior := w.augLedger.Float32Slice(), slab.phasePrior.Float32Slice()
	rate := 0.0
	for i := range slab.particles {
		v := values[6*i : 6*i+6]
		for _, x := range v {
			if !finite(float64(x)) {
				return &CoupledStepError{"phase ledger", i, false, "nonfinite potential/work"}
			}
		}
		u0, u1, u2, u3 := float64(v[0]), float64(v[1]), float64(v[2]), float64(v[3])
		dissipation := u1 - u2
		tol := 32 * math.Ldexp(1, -23) * float64(v[5])
		if dissipation < -tol {
			return &CoupledStepError{"phase gradient flow", i, true, fmt.Sprintf("potential increased by %g", -dissipation)}
		}
		slab.health.Sources.PhasePotentialWork += u0 - float64(prior[i])
		slab.health.Sources.PhaseDriveWork += (u1 - u0) + (u3 - u2)
		slab.health.Sources.PhaseDissipation += dissipation
		slab.health.Wave.PhasePotential += u3
		prior[i] = v[3]
		rate = math.Max(rate, float64(v[4]))
	}
	slab.lastPhaseRate = rate
	if rate*slab.rates.deltaT > slab.physics.PhaseRadians*(1+8*math.Ldexp(1, -23)) {
		return &CoupledStepError{"phase resolution", -1, true, "accepted phase path exceeds configured angular accuracy bound"}
	}
	return nil
}
