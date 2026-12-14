package cluster

import (
	"fmt"
	"math"
	"sort"

	"github.com/theapemachine/nomagique/physics/sensorium"
)

const (
	clusterSpectralHeads = 8
	clusterModeAnchors   = 8
	clusterGridViscosity = 1e-4
)

/*
CompReal represents a float32+error pair matching the GPU double-float MCReal
expansion used by log-domain Sinkhorn scaling.
*/
type CompReal struct {
	Hi float32
	Lo float32
}

func (a CompReal) Add(b CompReal) CompReal {
	sum := a.Hi + b.Hi
	virtualB := sum - a.Hi
	errTerm := (a.Hi - (sum - virtualB)) + (b.Hi - virtualB) + a.Lo + b.Lo
	hi := sum + errTerm
	return CompReal{Hi: hi, Lo: errTerm - (hi - sum)}
}

func (a CompReal) Sub(b CompReal) CompReal {
	return a.Add(CompReal{Hi: -b.Hi, Lo: -b.Lo})
}

func (a CompReal) Greater(b CompReal) bool {
	return a.Hi > b.Hi || (a.Hi == b.Hi && a.Lo > b.Lo)
}

func (a CompReal) Value() float32 {
	return a.Hi + a.Lo
}

func (a CompReal) FromFloat64(x float64) CompReal {
	hi := float32(x)
	lo := float32(x - float64(hi))
	return CompReal{Hi: hi, Lo: lo}
}

/*
AndersonMix implements 8-secant Anderson multisecant acceleration for
log-domain Sinkhorn dual column potentials matching MCRemapAcceleration.
*/
type AndersonMix struct {
	outputs [][]float64
	deltas  [][]float64
}

func (m *AndersonMix) Clear() {
	m.outputs = m.outputs[:0]
	m.deltas = m.deltas[:0]
}

func (m *AndersonMix) Propose(output, delta []float64) []float64 {
	n := len(delta)
	candidate := append([]float64(nil), output...)
	basis := make([][]float64, 0, len(m.deltas))
	changes := make([][]float64, 0, len(m.deltas))

	for entry := range m.deltas {
		col := make([]float64, n)
		chg := make([]float64, n)
		original := 0.0
		for i := range n {
			col[i] = delta[i] - m.deltas[entry][i]
			chg[i] = output[i] - m.outputs[entry][i]
			original += col[i] * col[i]
		}
		for pass := 0; pass < 2; pass++ {
			for j := range basis {
				proj := 0.0
				for i := range n {
					proj += col[i] * basis[j][i]
				}
				for i := range n {
					col[i] -= proj * basis[j][i]
					chg[i] -= proj * changes[j][i]
				}
			}
		}
		norm2 := 0.0
		for _, v := range col {
			norm2 += v * v
		}
		eps := math.Nextafter(1, 2) - 1
		if norm2 <= eps*eps*original || norm2 == 0 {
			continue
		}
		norm := math.Sqrt(norm2)
		proj := 0.0
		for i := range n {
			col[i] /= norm
			chg[i] /= norm
			proj += col[i] * delta[i]
		}
		for i := range n {
			candidate[i] -= proj * chg[i]
		}
		basis = append(basis, col)
		changes = append(changes, chg)
	}

	m.outputs = append(m.outputs, append([]float64(nil), output...))
	m.deltas = append(m.deltas, append([]float64(nil), delta...))
	if len(m.outputs) > 8 {
		m.outputs = append(m.outputs[:0], m.outputs[1:]...)
		m.deltas = append(m.deltas[:0], m.deltas[1:]...)
	}
	return candidate
}

type anchorKey struct {
	id  int64
	pos [3]float32
	coh [3]float32
}

/*
Collective computes associative global reductions, 3D FFT transposes, Sinkhorn
merges, anchor selection, coherence sums, and global health/reading summaries.
*/
type Collective struct{}

func (c Collective) finite(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}

func (c Collective) MergeStability(parts []sensorium.StabilitySummary) sensorium.StabilitySummary {
	var out sensorium.StabilitySummary
	for _, s := range parts {
		out.MaxRate = math.Max(out.MaxRate, s.MaxRate)
		out.HyperbolicRate = math.Max(out.HyperbolicRate, s.HyperbolicRate)
		out.ViscousRate = math.Max(out.ViscousRate, s.ViscousRate)
		out.ThermalRate = math.Max(out.ThermalRate, s.ThermalRate)
		out.MaxSpeed = math.Max(out.MaxSpeed, s.MaxSpeed)
		out.MaxPhaseRate = math.Max(out.MaxPhaseRate, s.MaxPhaseRate)
		if s.ContactDT > 0 && (out.ContactDT == 0 || s.ContactDT < out.ContactDT) {
			out.ContactDT = s.ContactDT
		}
		out.ContactElastic += s.ContactElastic
	}
	return out
}

/*
TransposeSlabsToPencils redistributes Y-Z forward-transformed X-slabs
[xLocal][ny*nz][2] into X-pencil spectra [globalX][yzCount][2].
*/
func (c Collective) TransposeSlabsToPencils(plan SlabPlan, slabSpectra [][]float32) [][]float32 {
	ranks := len(plan.Slabs)
	yzTotal := plan.GlobalY * plan.GlobalZ
	pencils := make([][]float32, ranks)
	for r, s := range plan.Slabs {
		yzCount := s.YZEnd - s.YZBegin
		pencils[r] = make([]float32, plan.GlobalX*yzCount*2)
	}
	for sr, srcSlab := range plan.Slabs {
		src := slabSpectra[sr]
		nxLocal := srcSlab.XEnd - srcSlab.XBegin
		for dr, dstSlab := range plan.Slabs {
			yzCount := dstSlab.YZEnd - dstSlab.YZBegin
			if yzCount <= 0 {
				continue
			}
			dst := pencils[dr]
			for lx := range nxLocal {
				gx := srcSlab.XBegin + lx
				srcRow := lx * yzTotal
				dstRow := gx * yzCount
				for lyz := range yzCount {
					gyZ := dstSlab.YZBegin + lyz
					si := (srcRow + gyZ) * 2
					di := (dstRow + lyz) * 2
					dst[di] = src[si]
					dst[di+1] = src[si+1]
				}
			}
		}
	}
	return pencils
}

/*
TransposePencilsToSlabs redistributes solved X-pencils [globalX][yzCount][2]
back into X-slabs [xLocal][ny*nz][2] for inverse Y-Z FFT and phi export.
*/
func (c Collective) TransposePencilsToSlabs(plan SlabPlan, pencilSpectra [][]float32) [][]float32 {
	ranks := len(plan.Slabs)
	yzTotal := plan.GlobalY * plan.GlobalZ
	slabs := make([][]float32, ranks)
	for r, s := range plan.Slabs {
		nxLocal := s.XEnd - s.XBegin
		slabs[r] = make([]float32, nxLocal*yzTotal*2)
	}
	for sr, srcSlab := range plan.Slabs {
		yzCount := srcSlab.YZEnd - srcSlab.YZBegin
		if yzCount <= 0 {
			continue
		}
		src := pencilSpectra[sr]
		for dr, dstSlab := range plan.Slabs {
			nxLocal := dstSlab.XEnd - dstSlab.XBegin
			dst := slabs[dr]
			for lx := range nxLocal {
				gx := dstSlab.XBegin + lx
				srcRow := gx * yzCount
				dstRow := lx * yzTotal
				for lyz := range yzCount {
					gyZ := srcSlab.YZBegin + lyz
					si := (srcRow + lyz) * 2
					di := (dstRow + gyZ) * 2
					dst[di] = src[si]
					dst[di+1] = src[si+1]
				}
			}
		}
	}
	return slabs
}

func (c Collective) MergeColPartials(np int, partials, peakVels [][]float32, masses []float32) (lsGlobal, refVel, colsGlobal []float32, err error) {
	if np == 0 {
		return nil, nil, nil, nil
	}
	lsGlobal = make([]float32, 4*np)
	refVel = make([]float32, 3*np)
	colsGlobal = make([]float32, 2*np)

	for p := range np {
		has := false
		var gMax CompReal
		gSum := float32(0)
		gCorr := float32(0)
		totalActive := float32(0)
		winRank := 0

		for r, part := range partials {
			if len(part) < 4*(p+1) {
				continue
			}
			activeCount := part[4*p+3]
			if activeCount <= 0 {
				continue
			}
			rMax := CompReal{Hi: part[4*p], Lo: part[4*p+1]}
			rSum := part[4*p+2]
			if !has {
				has = true
				gMax = rMax
				gSum = rSum
				winRank = r
			} else {
				var scale float32
				if rMax.Greater(gMax) {
					factor := float32(math.Exp(float64(gMax.Sub(rMax).Value())))
					gSum *= factor
					gCorr *= factor
					gMax = rMax
					winRank = r
					scale = 1
				} else {
					scale = float32(math.Exp(float64(rMax.Sub(gMax).Value())))
				}
				y := rSum*scale - gCorr
				t := gSum + y
				gCorr = (t - gSum) - y
				gSum = t
			}
			totalActive += activeCount
		}

		if !has || !(gSum > 0) || !c.finite(float64(gMax.Hi)) || !c.finite(float64(gSum)) {
			return nil, nil, nil, &sensorium.CoupledStepError{
				Operator: "RemapConservative",
				Index:    p,
				Retry:    true,
				Detail:   "empty or nonfinite global log-sum reduction",
			}
		}

		lsGlobal[4*p] = gMax.Hi
		lsGlobal[4*p+1] = gMax.Lo
		lsGlobal[4*p+2] = gSum
		lsGlobal[4*p+3] = totalActive

		if winRank < len(peakVels) && len(peakVels[winRank]) >= 3*(p+1) {
			copy(refVel[3*p:3*p+3], peakVels[winRank][3*p:3*p+3])
		}

		logTotal := gMax.Add(CompReal{Hi: float32(math.Log(float64(gSum)))})
		col := CompReal{Hi: float32(math.Log(float64(masses[p])))}.Sub(logTotal)
		if !c.finite(float64(col.Value())) {
			return nil, nil, nil, &sensorium.CoupledStepError{
				Operator: "RemapConservative",
				Index:    p,
				Retry:    true,
				Detail:   "nonfinite dual column potential",
			}
		}
		colsGlobal[2*p] = col.Hi
		colsGlobal[2*p+1] = col.Lo
	}
	return lsGlobal, refVel, colsGlobal, nil
}

func (c Collective) AssembleRemapOutputs(
	masses, refVel []float32,
	moments1, moments2 [][]float32,
	gravity bool,
	stats sensorium.RemapCellSummary,
	tol, oldU, newU, worst float64,
	iterations int,
	massRoundoff, widthCells float64,
) (vel, heat, total, gravWork []float32, summary sensorium.RemapCommitSummary, err error) {
	np := len(masses)
	vel = make([]float32, 3*np)
	heat = make([]float32, np)
	total = make([]float32, np)
	gravWork = make([]float32, np)

	var sumE, mixTotal, gravTotal float64
	var sumP, absP [3]float64

	for p := range np {
		var d0, d1, d2, therm, tot, varSum, gw float64
		for r := range moments1 {
			if len(moments1[r]) >= 5*(p+1) {
				m1 := moments1[r][5*p : 5*p+5]
				d0 += float64(m1[0])
				d1 += float64(m1[1])
				d2 += float64(m1[2])
				therm += float64(m1[3])
				tot += float64(m1[4])
			}
			if r < len(moments2) && len(moments2[r]) >= 2*(p+1) {
				m2 := moments2[r][2*p : 2*p+2]
				varSum += float64(m2[0])
				gw += float64(m2[1])
			}
		}
		v0 := float32(float64(refVel[3*p]) + d0)
		v1 := float32(float64(refVel[3*p+1]) + d1)
		v2 := float32(float64(refVel[3*p+2]) + d2)
		q := masses[p] * float32(therm+varSum)
		baseE := masses[p] * float32(tot)
		mixP := masses[p] * float32(varSum)

		if !c.finite(float64(v0)) || !c.finite(float64(v1)) || !c.finite(float64(v2)) ||
			!c.finite(float64(q)) || q < 0 || !c.finite(float64(baseE)) || baseE < 0 {
			return nil, nil, nil, nil, sensorium.RemapCommitSummary{}, &sensorium.CoupledStepError{
				Operator: "RemapConservative",
				Index:    p,
				Retry:    true,
				Detail:   "negative or nonfinite remapped particle moments",
			}
		}

		eOut := baseE
		if gravity {
			next := baseE + masses[p]*float32(gw)
			if !c.finite(float64(next)) || next < 0 {
				return nil, nil, nil, nil, sensorium.RemapCommitSummary{}, &sensorium.CoupledStepError{
					Operator: "RemapConservative",
					Index:    p,
					Retry:    true,
					Detail:   "negative or nonfinite gravity-adjusted particle energy",
				}
			}
			gravWork[p] = next - baseE
			eOut = next
			gravTotal += float64(gravWork[p])
		}

		vel[3*p] = v0
		vel[3*p+1] = v1
		vel[3*p+2] = v2
		heat[p] = q
		total[p] = eOut

		sumE += float64(eOut)
		mixTotal += float64(mixP)
		for a := range 3 {
			pa := float64(masses[p]) * float64(vel[3*p+a])
			sumP[a] += pa
			absP[a] += math.Abs(pa)
		}
	}

	if gravity {
		gErr := math.Abs(gravTotal + newU - oldU)
		gBound := 16 * tol * (math.Abs(oldU) + math.Abs(newU) + math.Abs(stats.GridEnergy))
		if gErr > gBound {
			return nil, nil, nil, nil, sensorium.RemapCommitSummary{}, &sensorium.CoupledStepError{
				Operator: "RemapConservative",
				Index:    -1,
				Retry:    true,
				Detail:   fmt.Sprintf("gravity remap balance error %g > %g", gErr, gBound),
			}
		}
	}

	eRes := sumE - stats.GridEnergy - gravTotal
	eBound := 8 * tol * math.Max(math.Abs(stats.GridEnergy), 1e-30)
	if math.Abs(eRes) > eBound {
		return nil, nil, nil, nil, sensorium.RemapCommitSummary{}, &sensorium.CoupledStepError{
			Operator: "RemapConservative",
			Index:    -1,
			Retry:    true,
			Detail:   fmt.Sprintf("remap energy conservation error %g > %g", eRes, eBound),
		}
	}

	var pRes [3]float64
	for a := range 3 {
		pRes[a] = sumP[a] - stats.GridMomentum[a]
		pScale := math.Max(stats.AbsGridMomentum[a], math.Max(absP[a], 1e-30))
		if math.Abs(pRes[a]) > 8*tol*pScale {
			return nil, nil, nil, nil, sensorium.RemapCommitSummary{}, &sensorium.CoupledStepError{
				Operator: "RemapConservative",
				Index:    -1,
				Retry:    true,
				Detail:   fmt.Sprintf("remap momentum axis %d conservation error %g", a, pRes[a]),
			}
		}
	}

	summary = sensorium.RemapCommitSummary{
		MaxMarginalResidual: worst,
		Iterations:          iterations,
		MassRoundoffScale:   massRoundoff,
		MixingTotal:         mixTotal,
		EnergyResidual:      eRes,
		MomentumResidual:    pRes,
		WidthCells:          widthCells,
		GravityFieldEnergy:  newU,
		GravityRemapWork:    gravTotal,
		GravityRemapError:   gravTotal + newU - oldU,
	}
	if !gravity {
		summary.GravityFieldEnergy = 0
		summary.GravityRemapWork = 0
		summary.GravityRemapError = 0
	}
	return vel, heat, total, gravWork, summary, nil
}

func (c Collective) MergeTopAnchors(modes int, perRank [][]sensorium.AnchorCandidate) sensorium.GlobalAnchors {
	out := sensorium.GlobalAnchors{
		ModeSlot:   make([]int32, modes*clusterModeAnchors),
		ModeWeight: make([]float32, modes*clusterModeAnchors),
	}
	for i := range out.ModeSlot {
		out.ModeSlot[i] = -1
	}

	buckets := make([][]sensorium.AnchorCandidate, modes)
	for _, rankCands := range perRank {
		for _, cand := range rankCands {
			if cand.Mode >= 0 && cand.Mode < modes {
				buckets[cand.Mode] = append(buckets[cand.Mode], cand)
			}
		}
	}

	uniqueMap := make(map[anchorKey]int32)
	for mode := range modes {
		members := buckets[mode]
		if len(members) == 0 {
			continue
		}
		sort.Slice(members, func(i, j int) bool {
			if members[i].Amp != members[j].Amp {
				return members[i].Amp > members[j].Amp
			}
			return members[i].ContentID < members[j].ContentID
		})
		if len(members) > clusterModeAnchors {
			members = members[:clusterModeAnchors]
		}
		base := mode * clusterModeAnchors
		for slot, cand := range members {
			k := anchorKey{id: cand.ContentID, pos: cand.Pos, coh: cand.CohPos}
			uIdx, ok := uniqueMap[k]
			if !ok {
				uIdx = int32(len(out.UniqueContentIDs))
				uniqueMap[k] = uIdx
				out.UniqueContentIDs = append(out.UniqueContentIDs, cand.ContentID)
				out.UniquePos = append(out.UniquePos, cand.Pos[0], cand.Pos[1], cand.Pos[2])
				out.UniqueCohPos = append(out.UniqueCohPos, cand.CohPos[0], cand.CohPos[1], cand.CohPos[2])
			}
			out.ModeSlot[base+slot] = uIdx
			out.ModeWeight[base+slot] = cand.Amp
		}
	}
	return out
}

func (c Collective) MergeCoherenceAccums(perRank [][]uint32) []uint32 {
	if len(perRank) == 0 {
		return nil
	}
	words := 0
	for _, r := range perRank {
		if len(r) > words {
			words = len(r)
		}
	}
	if words == 0 {
		return nil
	}
	out := make([]uint32, words)
	slots := words / 8
	for s := range slots {
		base := s * 8
		var f [6]float32
		var bestKey uint64
		for _, rw := range perRank {
			if len(rw) < base+8 {
				continue
			}
			for k := range 6 {
				f[k] += math.Float32frombits(rw[base+k])
			}
			key := uint64(rw[base+6]) | (uint64(rw[base+7]) << 32)
			if key > bestKey {
				bestKey = key
			}
		}
		for k := range 6 {
			out[base+k] = math.Float32bits(f[k])
		}
		out[base+6] = uint32(bestKey)
		out[base+7] = uint32(bestKey >> 32)
	}
	return out
}

func (c Collective) ThermalSigma(particles int, tempSum, massSum float64, units sensorium.ModelUnits, domain [3]float64) (used, raw float64, uniform bool, err error) {
	if particles == 0 {
		return 0, 0, false, nil
	}
	tm := tempSum / float64(particles)
	mm := massSum / float64(particles)
	if !c.finite(tm) || !(mm > 0 && c.finite(mm)) {
		return 0, 0, false, fmt.Errorf("nonfinite effective thermal bath")
	}
	uniform = tm == 0
	if tm > 0 {
		raw = units.Hbar / math.Sqrt(2*mm*units.Boltzmann*tm)
		if !(raw > 0 && c.finite(raw)) {
			return 0, 0, false, fmt.Errorf("invalid thermal coherence scale")
		}
		maxExtent := math.Max(domain[0], math.Max(domain[1], domain[2]))
		uniform = raw >= maxExtent
		if !uniform {
			used = float64(float32(raw))
			if !(used > 0 && c.finite(used)) {
				return 0, 0, false, fmt.Errorf("thermal coherence scale is not representable in float32")
			}
		}
	}
	return used, raw, uniform, nil
}

func (c Collective) MergePilotHealth(summaries []sensorium.PilotSummary) sensorium.PilotHealth {
	total := 0
	for _, s := range summaries {
		total += len(s.Densities)
	}
	if total == 0 {
		return sensorium.PilotHealth{}
	}
	dens := make([]float64, 0, total)
	h := sensorium.PilotHealth{MinDensity: math.MaxFloat64}
	var speed2, disp2 float64
	for _, s := range summaries {
		dens = append(dens, s.Densities...)
		h.IntegrationErrorMax = math.Max(h.IntegrationErrorMax, s.MaxErr)
		h.SpeedMax = math.Max(h.SpeedMax, s.MaxSpeed)
		h.DisplacementMax = math.Max(h.DisplacementMax, s.MaxDisp)
		speed2 += s.Speed2Sum
		disp2 += s.Disp2Sum
	}
	sort.Float64s(dens)
	h.MinDensity = dens[0]
	h.SpeedRMS = math.Sqrt(speed2 / float64(total))
	h.DisplacementRMS = math.Sqrt(disp2 / float64(total))
	h.DensityP01 = c.quantile(dens, 0.01)
	h.DensityP10 = c.quantile(dens, 0.10)
	h.DensityMedian = c.quantile(dens, 0.50)
	return h
}

func (c Collective) quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	position := q * float64(len(sorted)-1)
	lo := int(math.Floor(position))
	hi := int(math.Ceil(position))
	if lo < 0 {
		lo = 0
	}
	if hi >= len(sorted) {
		hi = len(sorted) - 1
	}
	if lo == hi {
		return sorted[lo]
	}
	weight := position - float64(lo)
	return sorted[lo]*(1-weight) + sorted[hi]*weight
}

func (c Collective) MergeHealthAndReading(
	summaries []sensorium.SlabHealthSummary,
	primaryIdx int,
	globalCells int,
	maxModes int,
	integ sensorium.IntegratorHealth,
	balanceResidual, gravityBalanceResidual float64,
) (sensorium.PhysicsHealth, sensorium.Reading) {
	if len(summaries) == 0 {
		return sensorium.PhysicsHealth{}, sensorium.Reading{}
	}
	prim := summaries[primaryIdx].Health
	health := prim
	gas := sensorium.GasHealth{
		MinDensity:     math.MaxFloat64,
		MinPressure:    math.MaxFloat64,
		MinTemperature: math.MaxFloat64,
	}

	var src sensorium.SourceLedger
	pSrc := prim.Sources
	src.PICDepositEnergyResidual = pSrc.PICDepositEnergyResidual
	src.GravityFieldEnergy = pSrc.GravityFieldEnergy
	src.GravityRebuildChange = pSrc.GravityRebuildChange
	src.GravityRemapWork = pSrc.GravityRemapWork
	src.GravityRemapResidual = pSrc.GravityRemapResidual
	src.RemapMixingToAuxiliary = pSrc.RemapMixingToAuxiliary
	src.CoherenceParameterWork = pSrc.CoherenceParameterWork
	src.CoherenceMotionPotentialChange = pSrc.CoherenceMotionPotentialChange
	src.CoherencePotentialWork = pSrc.CoherencePotentialWork
	src.ConservativeWaveError = pSrc.ConservativeWaveError
	src.CoherenceDampingWork = pSrc.CoherenceDampingWork
	src.CoherenceDriveWork = pSrc.CoherenceDriveWork
	src.CoherenceDampingNorm = pSrc.CoherenceDampingNorm
	src.CoherenceDriveNorm = pSrc.CoherenceDriveNorm
	src.ExogenousParticleEnergy = pSrc.ExogenousParticleEnergy
	src.ParticleBalanceResidual = balanceResidual
	src.GravityBalanceResidual = gravityBalanceResidual

	var (
		totalParticles                                        int
		vort2, strain2, disSum                                float64
		disCount, auxCount                                    int
		pTherm, pOsc, pKin, pMat, projNorm                    float64
		phasePot                                              float64
		speed2Obs, divAbsObs, press2Obs, strainObs, cosS, sinS float64
	)

	for _, s := range summaries {
		totalParticles += s.Particles
		gas.Mass += s.GasMass
		gas.Internal += s.GasInternal
		gas.Kinetic += s.GasKinetic
		gas.Total += s.GasTotal
		for a := range 3 {
			gas.Momentum[a] += s.GasMomentum[a]
		}
		gas.MinDensity = math.Min(gas.MinDensity, s.MinDensity)
		gas.MinPressure = math.Min(gas.MinPressure, s.MinPressure)
		gas.MinTemperature = math.Min(gas.MinTemperature, s.MinTemperature)
		gas.MaxSpeed = math.Max(gas.MaxSpeed, s.MaxSpeed)
		gas.MaxSound = math.Max(gas.MaxSound, s.MaxSound)
		gas.MaxMach = math.Max(gas.MaxMach, s.MaxMach)
		gas.ViscousPower += s.ViscousPower
		gas.ColdMovingCells += s.ColdMovingCells
		vort2 += s.Vorticity2Sum
		gas.VorticityMax = math.Max(gas.VorticityMax, s.VorticityMax)
		strain2 += s.Strain2Sum
		gas.StrainMax = math.Max(gas.StrainMax, s.StrainMax)
		disSum += s.DisagreementSum
		gas.DisagreementMax = math.Max(gas.DisagreementMax, s.DisagreementMax)
		disCount += s.DisagreementCount
		auxCount += s.AuxCount

		pTherm += s.ParticleThermal
		pOsc += s.ParticleOsc
		pKin += s.ParticleKinetic
		pMat += s.ParticleMaterialTotal
		projNorm += s.ProjectedNorm

		ls := s.Health.Sources
		src.PICRemapMass += ls.PICRemapMass
		src.PICRemapEnergy += ls.PICRemapEnergy
		for a := range 3 {
			src.PICRemapMomentum[a] += ls.PICRemapMomentum[a]
		}
		src.GravityWork += ls.GravityWork
		src.ViscousToHeat += ls.ViscousToHeat
		src.ThermalConductionNet += ls.ThermalConductionNet
		src.GasEnergyResidual += ls.GasEnergyResidual
		src.PlanckToOscillator += ls.PlanckToOscillator
		src.PlanckRoundoff += ls.PlanckRoundoff
		src.CoherenceMechanicalWork += ls.CoherenceMechanicalWork
		src.CouplingHeatExport += ls.CouplingHeatExport
		src.PilotWork += ls.PilotWork
		src.ContactToHeat += ls.ContactToHeat
		src.ContactMaterialWork += ls.ContactMaterialWork
		src.PhasePotentialWork += ls.PhasePotentialWork
		src.PhaseDriveWork += ls.PhaseDriveWork
		src.PhaseDissipation += ls.PhaseDissipation
		src.MaterialRoundoff += ls.MaterialRoundoff
		phasePot += s.Health.Wave.PhasePotential

		speed2Obs += s.Speed2Sum
		divAbsObs += s.DivAbsSum
		press2Obs += s.Press2Sum
		strainObs += s.StrainObsSum
		cosS += s.CosSum
		sinS += s.SinSum
	}

	cells := float64(max(globalCells, 1))
	gas.DisagreementMean = disSum / cells
	gas.DisagreementCount = disCount
	gas.AuxiliaryFraction = float64(auxCount) / cells
	gas.VorticityRMS = math.Sqrt(vort2 / cells)
	gas.StrainRMS = math.Sqrt(strain2 / cells)

	health.Gas = gas
	health.Sources = src
	health.ParticleThermal = pTherm
	health.ParticleOscillator = pOsc
	health.ParticleKinetic = pKin
	health.ParticleMaterialTotal = pMat
	health.ParticleEnergyDisagreement = pMat - pTherm - pKin
	health.Wave.ProjectedNorm = projNorm
	health.Wave.PhasePotential = phasePot
	health.Integrator = integ

	var kurR, kurPsi float64
	if totalParticles > 0 {
		cm := cosS / float64(totalParticles)
		sm := sinS / float64(totalParticles)
		kurR = math.Hypot(cm, sm)
		kurPsi = math.Atan2(sm, cm)
	}

	modesDenom := float64(max(maxModes, 1) * clusterSpectralHeads)
	reading := sensorium.Reading{
		Health:           health,
		GuidanceSpeed:    math.Sqrt(speed2Obs / cells),
		Divergence:       divAbsObs / cells,
		PressureGradNorm: math.Sqrt(press2Obs / cells),
		ViscosityProxy:   clusterGridViscosity * math.Sqrt(strainObs/cells),
		CoherenceMag2:    summaries[primaryIdx].CoherenceMag2Sum / modesDenom,
		KuramotoR:        kurR,
		KuramotoPsi:      kurPsi,
	}
	return health, reading
}
