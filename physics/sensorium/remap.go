package sensorium

import "math"

/*
RemapCellSummary captures interior active-cell totals on one slab prior to
distributed Sinkhorn normalization.
*/
type RemapCellSummary struct {
	ActiveCount     int
	CellsMass       float64
	GridEnergy      float64
	GridMomentum    [3]float64
	AbsGridMomentum [3]float64
}

/*
RemapCommitSummary holds post-Sinkhorn per-particle error bounds broadcast by the
coordinator for ledgering onto local RemapHealth and Sources.
*/
type RemapCommitSummary struct {
	MaxMarginalResidual float64
	Iterations          int
	MassRoundoffScale   float64
	MixingTotal         float64
	EnergyResidual      float64
	MomentumResidual    [3]float64
	WidthCells          float64
	GravityFieldEnergy  float64
	GravityRemapWork    float64
	GravityRemapError   float64
}

type slabRemap struct {
	rows        *Buffer
	residual    *Buffer
	active      *Buffer
	activeCPU   []uint32
	activeCount int

	globalCap        int
	cols             *Buffer
	colPartBuf       *Buffer
	peakVel          *Buffer
	lsGlobal         *Buffer
	refVel           *Buffer
	deltaVel         *Buffer
	mom1Buf          *Buffer
	mom2Buf          *Buffer
	atParticleGlobal *Buffer
	globalPos        *Buffer
	globalFlags      *Buffer

	localCap        int
	atParticleLocal *Buffer
}

func (r *slabRemap) allocateGrid(slab *Slab, cellsPad int) {
	r.closeGrid()
	n := uint64(cellsPad)
	r.rows = slab.gpu(n * 8)
	r.residual = slab.gpu(n * 4)
	r.active = slab.gpu(n * 4)
	r.rows.Zero()
	r.residual.Zero()
	r.active.Zero()
	r.activeCPU = make([]uint32, 0, cellsPad)
}

func (r *slabRemap) allocateLocal(slab *Slab, capacity int) {
	r.closeLocal()
	if capacity <= 0 {
		return
	}
	r.atParticleLocal = slab.gpu(uint64(capacity) * 4)
	r.atParticleLocal.Zero()
	r.localCap = capacity
}

func (r *slabRemap) ensureGlobal(slab *Slab, np int) {
	if np <= r.globalCap && r.cols != nil {
		return
	}
	r.closeGlobal()
	if np <= 0 {
		return
	}
	capN := np
	if capN < 64 {
		capN = 64
	}
	u := uint64(capN)
	r.cols = slab.gpu(u * 8)
	r.colPartBuf = slab.gpu(u * 16)
	r.peakVel = slab.gpu(u * 12)
	r.lsGlobal = slab.gpu(u * 16)
	r.refVel = slab.gpu(u * 12)
	r.deltaVel = slab.gpu(u * 12)
	r.mom1Buf = slab.gpu(u * 20)
	r.mom2Buf = slab.gpu(u * 8)
	r.atParticleGlobal = slab.gpu(u * 4)
	r.globalPos = slab.gpu(u * 12)
	r.globalFlags = slab.gpu(u * 4)
	r.globalCap = capN
}

func (r *slabRemap) closeGrid() {
	for _, b := range []*Buffer{r.rows, r.residual, r.active} {
		if b != nil {
			b.Close()
		}
	}
	r.rows, r.residual, r.active = nil, nil, nil
}

func (r *slabRemap) closeLocal() {
	if r.atParticleLocal != nil {
		r.atParticleLocal.Close()
		r.atParticleLocal = nil
	}
	r.localCap = 0
}

func (r *slabRemap) closeGlobal() {
	for _, b := range []*Buffer{
		r.cols, r.colPartBuf, r.peakVel, r.lsGlobal, r.refVel, r.deltaVel,
		r.mom1Buf, r.mom2Buf, r.atParticleGlobal, r.globalPos, r.globalFlags,
	} {
		if b != nil {
			b.Close()
		}
	}
	r.cols = nil
	r.colPartBuf = nil
	r.peakVel = nil
	r.lsGlobal = nil
	r.refVel = nil
	r.deltaVel = nil
	r.mom1Buf = nil
	r.mom2Buf = nil
	r.atParticleGlobal = nil
	r.globalPos = nil
	r.globalFlags = nil
	r.globalCap = 0
}

func (r *slabRemap) close() {
	r.closeLocal()
	r.closeGlobal()
	r.closeGrid()
}

func (r *slabRemap) prepareActive(slab *Slab) RemapCellSummary {
	slab.engine.Synchronize()
	u := slab.hydro.Float32Slice()
	stride := slab.cfg.NY() * slab.cfg.GlobalZ
	begin := slab.cfg.Halo * stride
	end := (slab.cfg.Halo + slab.cfg.NXLocal()) * stride
	vol := math.Pow(slab.domain.GridSpacing(), 3)

	r.activeCPU = r.activeCPU[:0]
	var summary RemapCellSummary
	for c := begin; c < end; c++ {
		rho := u[6*c]
		if rho > 0 {
			r.activeCPU = append(r.activeCPU, uint32(c))
		}
		summary.CellsMass += float64(rho) * vol
		summary.GridEnergy += float64(u[6*c+4]) * vol
		for a := range 3 {
			mv := float64(u[6*c+1+a]) * vol
			summary.GridMomentum[a] += mv
			summary.AbsGridMomentum[a] += math.Abs(mv)
		}
	}
	r.activeCount = len(r.activeCPU)
	summary.ActiveCount = r.activeCount
	if r.activeCount > 0 {
		copy(r.active.UInt32Slice()[:r.activeCount], r.activeCPU)
	}
	r.rows.Zero()
	return summary
}

func (r *slabRemap) rowStep(slab *Slab, posGlobal, colsGlobal []float32, width, massScale float32, resetCols bool) error {
	np := len(posGlobal) / 3
	if np == 0 {
		return nil
	}
	r.ensureGlobal(slab, np)
	copy(r.globalPos.Float32Slice()[:3*np], posGlobal)
	if resetCols {
		r.cols.Zero()
	} else {
		copy(r.cols.Float32Slice()[:2*np], colsGlobal)
	}
	if r.activeCount == 0 {
		return nil
	}
	return slab.engine.RemapSlabRows(
		slab.hydro, r.globalPos, r.cols, r.rows, slab.hydroStatus, r.active,
		r.activeCount, np, slab.paddedHydroParams(1), slab.cfg.XBegin, slab.cfg.Halo, slab.cfg.GlobalX, width, massScale,
	)
}

func (r *slabRemap) colPartial(slab *Slab, posGlobal []float32, width, massScale float32) (partial, peakVel []float32, err error) {
	np := len(posGlobal) / 3
	if np == 0 {
		return nil, nil, nil
	}
	r.ensureGlobal(slab, np)
	copy(r.globalPos.Float32Slice()[:3*np], posGlobal)
	if err := slab.engine.RemapSlabColPartial(
		slab.hydro, r.globalPos, r.rows, r.colPartBuf, r.peakVel, r.globalFlags, r.active,
		r.activeCount, np, slab.paddedHydroParams(1), slab.cfg.XBegin, slab.cfg.Halo, slab.cfg.GlobalX, width, massScale,
	); err != nil {
		return nil, nil, err
	}
	partial = append([]float32(nil), r.colPartBuf.Float32Slice()[:4*np]...)
	peakVel = append([]float32(nil), r.peakVel.Float32Slice()[:3*np]...)
	return partial, peakVel, nil
}

func (r *slabRemap) maxResidual(slab *Slab, colsGlobal []float32, np int, width, massScale float32) (float32, error) {
	if r.activeCount == 0 || np == 0 {
		return 0, nil
	}
	r.ensureGlobal(slab, np)
	copy(r.cols.Float32Slice()[:2*np], colsGlobal)
	return slab.engine.RemapSlabResidual(
		slab.hydro, r.globalPos, r.rows, r.cols, r.residual, slab.hydroStatus, r.active,
		r.activeCount, np, slab.paddedHydroParams(1), slab.cfg.XBegin, slab.cfg.Halo, slab.cfg.GlobalX, width, massScale,
	)
}

func (r *slabRemap) samplePhi(slab *Slab) ([]float32, error) {
	n := slab.particles
	if n == 0 || slab.physics.GravityG == 0 {
		return nil, nil
	}
	slab.allocateLocalPos(n)
	slab.mapLocalPosAllowGhost(slab.posOut.Float32Slice()[:3*n], slab.posLocal.Float32Slice()[:3*n], n)
	if err := slab.engine.GravityRemapPhiSample(
		slab.posLocal, slab.poisson.phiPrior, slab.poisson.phiPadded, r.atParticleLocal,
		slab.particleStatus, n, slab.paddedHydroParams(1),
	); err != nil {
		return nil, err
	}
	out := make([]float32, n)
	copy(out, r.atParticleLocal.Float32Slice()[:n])
	return out, nil
}

func (r *slabRemap) moments1(slab *Slab, lsGlobal, refVel []float32, width, massScale float32) ([]float32, error) {
	np := len(refVel) / 3
	if np == 0 {
		return nil, nil
	}
	r.ensureGlobal(slab, np)
	copy(r.lsGlobal.Float32Slice()[:4*np], lsGlobal)
	copy(r.refVel.Float32Slice()[:3*np], refVel)
	if err := slab.engine.RemapSlabMoments1(
		slab.hydro, r.globalPos, r.rows, r.lsGlobal, r.refVel, r.mom1Buf, r.globalFlags, r.active,
		r.activeCount, np, slab.paddedHydroParams(1), slab.cfg.XBegin, slab.cfg.Halo, slab.cfg.GlobalX, width, massScale,
	); err != nil {
		return nil, err
	}
	out := make([]float32, 5*np)
	copy(out, r.mom1Buf.Float32Slice()[:5*np])
	return out, nil
}

func (r *slabRemap) moments2(slab *Slab, lsGlobal, refVel, deltaVel, atParticle []float32, width, massScale float32, gravity bool) ([]float32, error) {
	np := len(refVel) / 3
	if np == 0 {
		return nil, nil
	}
	r.ensureGlobal(slab, np)
	copy(r.lsGlobal.Float32Slice()[:4*np], lsGlobal)
	copy(r.refVel.Float32Slice()[:3*np], refVel)
	copy(r.deltaVel.Float32Slice()[:3*np], deltaVel)
	if gravity && len(atParticle) == np {
		copy(r.atParticleGlobal.Float32Slice()[:np], atParticle)
	}
	if err := slab.engine.RemapSlabMoments2(
		slab.hydro, r.globalPos, r.rows, r.lsGlobal, r.refVel, r.deltaVel,
		slab.poisson.phiPrior, slab.poisson.phiPadded, r.atParticleGlobal,
		r.mom2Buf, r.globalFlags, r.active,
		r.activeCount, np, slab.paddedHydroParams(1), slab.cfg.XBegin, slab.cfg.Halo, slab.cfg.GlobalX, width, massScale, gravity,
	); err != nil {
		return nil, err
	}
	out := make([]float32, 2*np)
	copy(out, r.mom2Buf.Float32Slice()[:2*np])
	return out, nil
}
