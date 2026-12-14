package sensorium

import "math"

/*
GravitySummary reports local Poisson field energy, acceleration peak, and
kinetic kick work on one slab.
*/
type GravitySummary struct {
	MaxAccel    float64
	FieldEnergy float64
	WorkDelta   float64
}

type slabPoisson struct {
	spectrum       *Buffer
	pencilSpectrum *Buffer
	pencilFlags    *Buffer
	phiPadded      *Buffer
	phiPrior       *Buffer
	fluxBase       *Buffer
	kickWork       *Buffer
	accel          *Buffer
	oldEnergy      []float32
}

func (p *slabPoisson) allocate(slab *Slab) {
	p.close()
	cellsPad := uint64(slab.cfg.PaddedCells())
	cellsInt := uint64(slab.cfg.InteriorCells())
	yzCount := max(1, slab.cfg.YZEnd-slab.cfg.YZBegin)
	pencilElems := uint64(slab.cfg.GlobalX) * uint64(yzCount)

	p.spectrum = slab.gpu(cellsInt * 8)
	p.pencilSpectrum = slab.gpu(pencilElems * 8)
	p.pencilFlags = slab.gpu(pencilElems * 4)
	p.phiPadded = slab.gpu(cellsPad * 4)
	p.phiPrior = slab.gpu(cellsPad * 4)
	p.fluxBase = slab.gpu(cellsPad * 24)
	p.kickWork = slab.gpu(cellsPad * 4)
	p.accel = slab.gpu(cellsPad * 12)
	p.oldEnergy = make([]float32, slab.cfg.InteriorCells())
	p.zero()
}

func (p *slabPoisson) zero() {
	for _, b := range []*Buffer{
		p.spectrum, p.pencilSpectrum, p.pencilFlags,
		p.phiPadded, p.phiPrior, p.fluxBase, p.kickWork, p.accel,
	} {
		if b != nil {
			b.Zero()
		}
	}
}

func (p *slabPoisson) close() {
	for _, b := range []*Buffer{
		p.spectrum, p.pencilSpectrum, p.pencilFlags,
		p.phiPadded, p.phiPrior, p.fluxBase, p.kickWork, p.accel,
	} {
		if b != nil {
			b.Close()
		}
	}
	p.spectrum = nil
	p.pencilSpectrum = nil
	p.pencilFlags = nil
	p.phiPadded = nil
	p.phiPrior = nil
	p.fluxBase = nil
	p.kickWork = nil
	p.accel = nil
}

func (p *slabPoisson) initAndForwardYZ(slab *Slab, gravityG float32) ([]float32, error) {
	hp := slab.interiorHydroParams(1)
	if err := slab.engine.PoissonInitSlab(slab.hydro, p.spectrum, slab.hydroStatus, hp, gravityG, slab.cfg.Halo); err != nil {
		return nil, err
	}
	if err := slab.engine.PoissonAxis(p.spectrum, slab.hydroStatus, hp, 2, -1); err != nil {
		return nil, err
	}
	if err := slab.engine.PoissonAxis(p.spectrum, slab.hydroStatus, hp, 1, -1); err != nil {
		return nil, err
	}
	slab.engine.Synchronize()
	out := make([]float32, slab.cfg.InteriorCells()*2)
	copy(out, p.spectrum.Float32Slice()[:len(out)])
	return out, nil
}

func (p *slabPoisson) pencilPass(slab *Slab, pencils []float32) ([]float32, error) {
	yzCount := slab.cfg.YZEnd - slab.cfg.YZBegin
	if yzCount <= 0 {
		return nil, nil
	}
	totalComplex := slab.cfg.GlobalX * yzCount
	copy(p.pencilSpectrum.Float32Slice()[:totalComplex*2], pencils)
	p.pencilFlags.Zero()

	d := slab.domain
	hp := hydroParameters{
		N:           uint32(totalComplex),
		NX:          uint32(slab.cfg.GlobalX),
		NY:          1,
		NZ:          uint32(yzCount),
		DX:          float32(d.GridSpacing()),
		DT:          1,
		Gamma:       float32(d.Gamma),
		CV:          float32(d.CV),
		EtaPressure: float32(slab.physics.EtaPressure),
		EtaSync:     float32(slab.physics.EtaSync),
		CFL:         float32(slab.physics.CFL),
	}
	if err := slab.engine.PoissonAxis(p.pencilSpectrum, p.pencilFlags, hp, 0, -1); err != nil {
		return nil, err
	}
	if err := slab.engine.PoissonSpectralPencils(
		p.pencilSpectrum, p.pencilFlags,
		slab.cfg.GlobalX, slab.cfg.GlobalY, slab.cfg.GlobalZ,
		float32(d.GridSpacing()), slab.cfg.YZBegin, yzCount,
	); err != nil {
		return nil, err
	}
	if err := slab.engine.PoissonAxis(p.pencilSpectrum, p.pencilFlags, hp, 0, +1); err != nil {
		return nil, err
	}
	slab.engine.Synchronize()
	out := make([]float32, totalComplex*2)
	copy(out, p.pencilSpectrum.Float32Slice()[:len(out)])
	return out, nil
}

func (p *slabPoisson) backwardYZAndExport(slab *Slab, transposed []float32) error {
	hp := slab.interiorHydroParams(1)
	copy(p.spectrum.Float32Slice()[:slab.cfg.InteriorCells()*2], transposed)
	if err := slab.engine.PoissonAxis(p.spectrum, slab.hydroStatus, hp, 1, +1); err != nil {
		return err
	}
	if err := slab.engine.PoissonAxis(p.spectrum, slab.hydroStatus, hp, 2, +1); err != nil {
		return err
	}
	return slab.engine.PoissonExportSlab(p.spectrum, p.phiPadded, slab.hydroStatus, hp, slab.cfg.Halo)
}

func (p *slabPoisson) gradAndStats(slab *Slab, dt float32) (GravitySummary, error) {
	hp := slab.paddedHydroParams(dt)
	xBegin := slab.cfg.Halo
	xEnd := slab.cfg.Halo + slab.cfg.NXLocal()
	if err := slab.engine.PoissonGradSlab(p.phiPadded, p.accel, slab.hydroStatus, hp, xBegin, xEnd); err != nil {
		return GravitySummary{}, err
	}
	slab.engine.Synchronize()
	u := slab.hydro.Float32Slice()
	phi := p.phiPadded.Float32Slice()
	g := p.accel.Float32Slice()
	stride := slab.cfg.NY() * slab.cfg.GlobalZ
	cBegin := xBegin * stride
	cEnd := xEnd * stride
	vol := math.Pow(slab.domain.GridSpacing(), 3)

	var out GravitySummary
	for i := cBegin; i < cEnd; i++ {
		out.FieldEnergy += 0.5 * vol * float64(u[6*i]) * float64(phi[i])
		var a2 float64
		for a := range 3 {
			v := float64(g[3*i+a])
			a2 += v * v
		}
		if s := math.Sqrt(a2); s > out.MaxAccel {
			out.MaxAccel = s
		}
	}
	return out, nil
}

func (p *slabPoisson) kickInterior(slab *Slab, dt float32) (float64, error) {
	slab.engine.Synchronize()
	u := slab.hydro.Float32Slice()
	xBegin := slab.cfg.Halo
	xEnd := slab.cfg.Halo + slab.cfg.NXLocal()
	stride := slab.cfg.NY() * slab.cfg.GlobalZ
	cBegin := xBegin * stride
	cEnd := xEnd * stride
	dx := slab.domain.GridSpacing()

	var before float64
	vol := dx * dx * dx
	for i := cBegin; i < cEnd; i++ {
		p.oldEnergy[i-cBegin] = u[6*i+4]
		before += float64(u[6*i+4]) * vol
	}
	if err := slab.engine.GravityKickSlab(slab.hydro, p.accel, slab.hydroStatus, slab.paddedHydroParams(dt), xBegin, xEnd); err != nil {
		return 0, err
	}
	slab.engine.Synchronize()
	var after float64
	work := p.kickWork.Float32Slice()
	for i := cBegin; i < cEnd; i++ {
		e := u[6*i+4]
		work[i] += e - p.oldEnergy[i-cBegin]
		after += float64(e) * vol
	}
	return after - before, nil
}

func (p *slabPoisson) saveStage(slab *Slab) {
	copy(p.phiPrior.UInt32Slice(), p.phiPadded.UInt32Slice())
	copy(p.fluxBase.UInt32Slice(), slab.hydro.UInt32Slice())
}

func (p *slabPoisson) compatible(slab *Slab, dt float32) (float64, error) {
	xBegin := slab.cfg.Halo
	xEnd := slab.cfg.Halo + slab.cfg.NXLocal()
	stride := slab.cfg.NY() * slab.cfg.GlobalZ
	cBegin := xBegin * stride
	cEnd := xEnd * stride
	dx := slab.domain.GridSpacing()
	vol := dx * dx * dx

	slab.engine.Synchronize()
	u := slab.hydro.Float32Slice()
	var before float64
	for i := cBegin; i < cEnd; i++ {
		before += float64(u[6*i+4]) * vol
	}
	if err := slab.engine.GravityCompatibleSlab(
		p.fluxBase, slab.hydroWork1, slab.hydro, p.phiPrior, p.phiPadded, p.kickWork,
		slab.hydroOut, slab.hydroStatus, slab.paddedHydroParams(dt), xBegin, xEnd,
	); err != nil {
		return 0, err
	}
	slab.engine.Synchronize()
	p.copyInteriorHydro(slab.hydro.UInt32Slice(), slab.hydroOut.UInt32Slice(), cBegin, cEnd)
	var after float64
	u = slab.hydro.Float32Slice()
	for i := cBegin; i < cEnd; i++ {
		after += float64(u[6*i+4]) * vol
	}
	return after - before, nil
}

func (p *slabPoisson) copyInteriorHydro(dst, src []uint32, cBegin, cEnd int) {
	copy(dst[6*cBegin:6*cEnd], src[6*cBegin:6*cEnd])
}
