package sensorium

import (
	"fmt"
	"math"
	"slices"

	"github.com/theapemachine/errnie"
)

/*
SlabConfig describes one spatial X-slab and transposed Poisson pencil
partition assigned to a single GPU Engine.
*/
type SlabConfig struct {
	DeviceID int
	Rank     int
	Ranks    int
	GlobalX  int
	GlobalY  int
	GlobalZ  int
	XBegin   int
	XEnd     int
	YZBegin  int
	YZEnd    int
	Halo     int
}

func (c SlabConfig) NXLocal() int       { return c.XEnd - c.XBegin }
func (c SlabConfig) NXPad() int         { return c.NXLocal() + 2*c.Halo }
func (c SlabConfig) NY() int            { return c.GlobalY }
func (c SlabConfig) NZ() int            { return c.GlobalZ }
func (c SlabConfig) PlaneFloats() int   { return c.GlobalY * c.GlobalZ }
func (c SlabConfig) InteriorCells() int { return c.NXLocal() * c.GlobalY * c.GlobalZ }
func (c SlabConfig) PaddedCells() int   { return c.NXPad() * c.GlobalY * c.GlobalZ }

/*
ContactSummary reports per-slab Hertz contact rates or energy increments.
*/
type ContactSummary struct {
	Enabled             bool
	LimitedDT           float64
	ElasticEnergy       float64
	ContactToHeat       float64
	ContactMaterialWork float64
}

/*
DepositSummary reports interior PIC deposited energy and particle material
energy on one slab prior to global residual accounting.
*/
type DepositSummary struct {
	DepositedEnergy float64
	MaterialTotal   float64
}

/*
StabilitySummary holds local stability rate maxima for global CFL reduction.
*/
type StabilitySummary struct {
	MaxRate        float64
	HyperbolicRate float64
	ViscousRate    float64
	ThermalRate    float64
	MaxSpeed       float64
	MaxPhaseRate   float64
	ContactDT      float64
	ContactElastic float64
}

/*
GasSummary reports interior hydro energy bounds and irreversible sources.
*/
type GasSummary struct {
	EnergyBefore         float64
	EnergyAfter          float64
	ViscousToHeat        float64
	ThermalConductionNet float64
	GravityWork          float64
	GravityRebuildChange float64
	GravityFieldEnergy   float64
}

/*
PlanckSummary reports per-slab Planck thermal-to-oscillator exchange totals.
*/
type PlanckSummary struct {
	ToOscillator float64
	Roundoff     float64
}

/*
PilotSummary reports per-slab pilot-wave work and sample diagnostics.
*/
type PilotSummary struct {
	PilotWork float64
	Densities []float64
	Speed2Sum float64
	Disp2Sum  float64
	MaxErr    float64
	MaxSpeed  float64
	MaxDisp   float64
}

/*
SlabHealthSummary holds per-slab unnormalized diagnostic sums so the
coordinator can assemble exact global GasHealth, SourceLedger, and Reading.
*/
type SlabHealthSummary struct {
	Particles                  int
	InteriorCells              int
	GasMass                    float64
	GasInternal                float64
	GasKinetic                 float64
	GasTotal                   float64
	GasMomentum                [3]float64
	MinDensity                 float64
	MinPressure                float64
	MinTemperature             float64
	MaxSpeed                   float64
	MaxSound                   float64
	MaxMach                    float64
	Vorticity2Sum              float64
	VorticityMax               float64
	Strain2Sum                 float64
	StrainMax                  float64
	ViscousPower               float64
	DisagreementSum            float64
	DisagreementMax            float64
	DisagreementCount          int
	AuxCount                   int
	ColdMovingCells            int
	ParticleThermal            float64
	ParticleOsc                float64
	ParticleKinetic            float64
	ParticleMaterialTotal      float64
	ParticleEnergyDisagreement float64
	ProjectedNorm              float64
	DivAbsSum                  float64
	Speed2Sum                  float64
	Press2Sum                  float64
	StrainObsSum               float64
	CoherenceMag2Sum           float64
	CosSum                     float64
	SinSum                     float64
	Health                     PhysicsHealth
}

/*
Slab owns one X-slab GPU Engine, its padded hydro/wave fields, its resident
owned particles, and composed remap/Poisson/coherence/checkpoint helpers.
*/
type Slab struct {
	cfg                 SlabConfig
	engine              *Engine
	domain              workspaceGrid
	physics             PhysicsControls
	rates               stepRates
	health              PhysicsHealth
	physicalTime        float64
	lastPhaseRate       float64
	rngSeed             uint32
	waveProjectionReady bool
	previousPotential   []float32

	stability   stabilityCache
	checkpoints slabCheckpoint
	remap       slabRemap
	poisson     slabPoisson
	wave        slabCoherence

	spectralPotential *Buffer
	spectralMetric    *Buffer

	hydro            *Buffer
	hydroOut         *Buffer
	hydroWork1       *Buffer
	hydroWork2       *Buffer
	hydroStatus      *Buffer
	hydroDiagnostics *Buffer
	rho, mom, energy *Buffer
	psiRe, psiIm     *Buffer
	psiStartRe       *Buffer
	psiStartIm       *Buffer

	omegaLattice             *Buffer
	gateWidth                *Buffer
	numCarriers              *Buffer
	binStarts                *Buffer
	binnedIdx                *Buffer
	binParams                *Buffer
	psiRealHeads             []*Buffer
	psiImagHeads             []*Buffer
	psiModeReal, psiModeImag *Buffer
	kineticReal, kineticImag *Buffer
	reciprocalStatus         *Buffer

	particles        int
	particleCapacity int
	bytesCol         []int64
	seqs             []int64
	tokenIDs         []int64
	contentIDs       []int64
	clamped          []bool
	dark             []bool

	pos, vel, mass, heat, oscEnergy *Buffer
	materialEnergy                  *Buffer
	phase, omega, amp               *Buffer
	coherencePosition               *Buffer
	pilotPrevious, phasePrior       *Buffer
	posOut, velOut, heatOut         *Buffer
	pilotReport                     *Buffer
	particleStatus                  *Buffer

	localCap     int
	posLocal     *Buffer
	contactBufs  slabContactScratch
	pilotDensity []float64
}

type slabContactScratch struct {
	cap    int
	pos    *Buffer
	vel    *Buffer
	mass   *Buffer
	heat   *Buffer
	velOut *Buffer
	qOut   *Buffer
	report *Buffer
	status *Buffer
	ghosts []*State
	elast  float64
}

/*
NewSlab initializes a distributed slab pinned to the requested GPU device (or
the default embedded engine when DeviceCatalog reports none on unsupported paths).
*/
func NewSlab(cfg SlabConfig) (*Slab, error) {
	if cfg.GlobalX <= 0 || cfg.GlobalY <= 0 || cfg.GlobalZ <= 0 {
		return nil, fmt.Errorf("sensorium: invalid global grid dimensions %dx%dx%d", cfg.GlobalX, cfg.GlobalY, cfg.GlobalZ)
	}
	if cfg.Ranks <= 0 {
		cfg.Ranks = 1
	}
	if cfg.XEnd <= cfg.XBegin || cfg.XBegin < 0 || cfg.XEnd > cfg.GlobalX {
		return nil, fmt.Errorf("sensorium: invalid slab bounds [%d,%d) in globalX=%d", cfg.XBegin, cfg.XEnd, cfg.GlobalX)
	}
	if cfg.Ranks == 1 {
		cfg.Halo = 0
	} else if cfg.Halo <= 0 {
		cfg.Halo = 2
	}

	grid := newWorkspaceGrid(cfg.GlobalX, cfg.GlobalY, cfg.GlobalZ)
	var catalog DeviceCatalog
	engine, err := catalog.Open(cfg.DeviceID, cfg.NXPad(), cfg.GlobalY, cfg.GlobalZ, float32(grid.GridSpacing()))
	if err != nil {
		engine, err = NewEmbeddedEngine(cfg.NXPad(), cfg.GlobalY, cfg.GlobalZ, float32(grid.GridSpacing()))
		if err != nil {
			return nil, err
		}
	}

	s := &Slab{
		cfg:     cfg,
		engine:  engine,
		domain:  grid,
		physics: defaultPhysicsControls(),
		checkpoints: slabCheckpoint{
			generation: 1,
		},
		rngSeed: 1,
		rates: stepRates{
			deltaT:        grid.DeltaT,
			energyDecay:   0.8,
			metabolicRate: metabolicRate,
			gInteraction:  0.0,
		},
	}
	s.allocateGrid()
	s.seedLattice()
	return s, nil
}

func (s *Slab) Close() {
	if s == nil {
		return
	}
	for _, b := range s.allGridBuffers() {
		if b != nil {
			b.Close()
		}
	}
	s.closeParticles()
	s.closeLocalPos()
	s.closeContactScratch()
	s.remap.close()
	s.poisson.close()
	s.wave.close()
	if s.spectralPotential != nil {
		s.spectralPotential.Close()
		s.spectralPotential = nil
	}
	if s.spectralMetric != nil {
		s.spectralMetric.Close()
		s.spectralMetric = nil
	}
	if s.engine != nil {
		s.engine.Close()
		s.engine = nil
	}
}

func (s *Slab) gpu(bytes uint64) *Buffer {
	if bytes == 0 {
		bytes = 4
	}
	b := s.engine.NewBuffer(bytes, nil)
	b.Adopt()
	return b
}

func (s *Slab) Config() SlabConfig          { return s.cfg }
func (s *Slab) Physics() PhysicsControls    { return s.physics }
func (s *Slab) DefaultDeltaT() float64      { return s.domain.DeltaT }
func (s *Slab) ParticleCount() int          { return s.particles }
func (s *Slab) DomainGrid() (int, int, int) { return s.cfg.GlobalX, s.cfg.GlobalY, s.cfg.GlobalZ }
func (s *Slab) Spacing() float64            { return s.domain.GridSpacing() }
func (s *Slab) RNGSeed() uint32             { return s.rngSeed }
func (s *Slab) SetTime(t float64)           { s.physicalTime = t }

func (s *Slab) ConfigurePhysics(p PhysicsControls) error {
	if err := p.validate(); err != nil {
		return err
	}
	if s.physicalTime != 0 && (p.Units != s.physics.Units || p.GravityG != s.physics.GravityG || p.Contacts != s.physics.Contacts) {
		return fmt.Errorf("sensorium: physical units/gravity/contacts immutable during trajectory")
	}
	s.physics = p
	s.stability.invalidate()
	s.checkpoints.invalidate()
	return nil
}

func (s *Slab) SetSpectralGeometry(potential, metricVolume []float32) error {
	if s.physicalTime != 0 {
		return fmt.Errorf("sensorium: spectral geometry immutable during trajectory")
	}
	n := int(s.domain.MaxModes)
	for k, v := range [][]float32{potential, metricVolume} {
		if len(v) != 0 && len(v) != n {
			return fmt.Errorf("sensorium: spectral geometry length must be 0 or %d", n)
		}
		for i, x := range v {
			if !finite(float64(x)) || (k == 1 && x <= 0) {
				return fmt.Errorf("sensorium: invalid spectral geometry field %d node %d", k, i)
			}
		}
	}
	s.engine.Synchronize()
	var p, w *Buffer
	if len(potential) > 0 {
		p = s.gpu(uint64(n) * 4)
		copy(p.Float32Slice(), potential)
	}
	if len(metricVolume) > 0 {
		w = s.gpu(uint64(n) * 4)
		copy(w.Float32Slice(), metricVolume)
	}
	if s.spectralPotential != nil {
		s.spectralPotential.Close()
	}
	if s.spectralMetric != nil {
		s.spectralMetric.Close()
	}
	s.spectralPotential, s.spectralMetric = p, w
	for h := range spectralHeads {
		for i := range n {
			if p != nil {
				s.previousPotential[h*n+i] = potential[i]
			} else {
				s.previousPotential[h*n+i] = 0
			}
		}
	}
	s.stability.invalidate()
	s.checkpoints.invalidate()
	return nil
}

func (s *Slab) allocateGrid() {
	cells := uint64(s.cfg.PaddedCells())
	modes := uint64(s.domain.MaxModes)
	s.hydro = s.gpu(cells * 24)
	s.hydroOut = s.gpu(cells * 24)
	s.hydroWork1 = s.gpu(cells * 24)
	s.hydroWork2 = s.gpu(cells * 24)
	s.hydroStatus = s.gpu(cells * 4)
	s.hydroDiagnostics = s.gpu(cells * 32)
	s.rho = s.gpu(cells * 4)
	s.mom = s.gpu(cells * 12)
	s.energy = s.gpu(cells * 4)
	s.psiRe = s.gpu(cells * 4)
	s.psiIm = s.gpu(cells * 4)
	s.psiStartRe = s.gpu(cells * 4)
	s.psiStartIm = s.gpu(cells * 4)

	s.omegaLattice = s.gpu(modes * 4)
	s.gateWidth = s.gpu(modes * 4)
	s.numCarriers = s.gpu(4)
	s.binStarts = s.gpu((modes + 1) * 4)
	s.binnedIdx = s.gpu(modes * 4)
	s.binParams = s.gpu(8)
	s.psiRealHeads = make([]*Buffer, spectralHeads)
	s.psiImagHeads = make([]*Buffer, spectralHeads)
	for head := range spectralHeads {
		s.psiRealHeads[head] = s.gpu(modes * 4)
		s.psiImagHeads[head] = s.gpu(modes * 4)
	}
	s.psiModeReal = s.gpu(modes * 4)
	s.psiModeImag = s.gpu(modes * 4)
	s.kineticReal = s.gpu(modes * 4)
	s.kineticImag = s.gpu(modes * 4)
	s.reciprocalStatus = s.gpu(modes * 4)
	s.previousPotential = make([]float32, int(modes)*spectralHeads)

	for _, b := range s.allGridBuffers() {
		if b != nil {
			b.Zero()
		}
	}
	s.remap.allocateGrid(s, s.cfg.PaddedCells())
	s.poisson.allocate(s)
	s.wave.allocateModes(s, int(modes))
}

func (s *Slab) allGridBuffers() []*Buffer {
	bufs := []*Buffer{
		s.hydro, s.hydroOut, s.hydroWork1, s.hydroWork2, s.hydroStatus, s.hydroDiagnostics,
		s.rho, s.mom, s.energy, s.psiRe, s.psiIm, s.psiStartRe, s.psiStartIm,
		s.omegaLattice, s.gateWidth, s.numCarriers, s.binStarts, s.binnedIdx, s.binParams,
		s.psiModeReal, s.psiModeImag, s.kineticReal, s.kineticImag, s.reciprocalStatus,
	}
	bufs = append(bufs, s.psiRealHeads...)
	bufs = append(bufs, s.psiImagHeads...)
	return bufs
}

func (s *Slab) seedLattice() {
	modes := int(s.domain.MaxModes)
	omega := s.omegaLattice.Float32Slice()
	width := s.gateWidth.Float32Slice()
	starts := s.binStarts.Int32Slice()
	index := s.binnedIdx.Int32Slice()
	params := s.binParams.Float32Slice()
	domega := float32(s.domain.binWidth())
	for mode := range modes {
		omega[mode] = float32(s.domain.OmegaMin) + float32(mode)*domega
		width[mode] = domega
		index[mode] = int32(mode)
		starts[mode] = int32(mode)
	}
	starts[modes] = int32(modes)
	params[0] = float32(s.domain.OmegaMin)
	if domega != 0 {
		params[1] = 1 / domega
	}
	s.numCarriers.Int32Slice()[0] = int32(modes)
}

func (s *Slab) allocateParticles(count int) {
	if count <= s.particleCapacity {
		return
	}
	s.closeParticles()
	capN := count
	if capN < 64 {
		capN = 64
	}
	u := uint64(capN)
	s.pos = s.gpu(u * 12)
	s.vel = s.gpu(u * 12)
	s.mass = s.gpu(u * 4)
	s.heat = s.gpu(u * 4)
	s.materialEnergy = s.gpu(u * 4)
	s.oscEnergy = s.gpu(u * 4)
	s.phase = s.gpu(u * 4)
	s.omega = s.gpu(u * 4)
	s.amp = s.gpu(u * 4)
	s.coherencePosition = s.gpu(u * 12)
	s.pilotPrevious = s.gpu(u * 12)
	s.phasePrior = s.gpu(u * 4)
	s.posOut = s.gpu(u * 12)
	s.velOut = s.gpu(u * 12)
	s.heatOut = s.gpu(u * 4)
	s.pilotReport = s.gpu(u * 16)
	s.particleStatus = s.gpu(u * 4)
	s.particleCapacity = capN
	s.remap.allocateLocal(s, capN)
}

func (s *Slab) closeParticles() {
	for _, b := range []*Buffer{
		s.pos, s.vel, s.mass, s.heat, s.materialEnergy, s.oscEnergy,
		s.phase, s.omega, s.amp, s.coherencePosition, s.pilotPrevious,
		s.phasePrior, s.posOut, s.velOut, s.heatOut, s.pilotReport, s.particleStatus,
	} {
		if b != nil {
			b.Close()
		}
	}
	s.pos, s.vel, s.mass, s.heat, s.materialEnergy, s.oscEnergy = nil, nil, nil, nil, nil, nil
	s.phase, s.omega, s.amp, s.coherencePosition, s.pilotPrevious = nil, nil, nil, nil, nil
	s.phasePrior, s.posOut, s.velOut, s.heatOut, s.pilotReport, s.particleStatus = nil, nil, nil, nil, nil, nil
	s.particleCapacity = 0
}

func (s *Slab) allocateLocalPos(count int) {
	if count <= s.localCap && s.posLocal != nil {
		return
	}
	s.closeLocalPos()
	if count <= 0 {
		return
	}
	capN := max(count, 64)
	s.posLocal = s.gpu(uint64(capN) * 12)
	s.localCap = capN
}

func (s *Slab) closeLocalPos() {
	if s.posLocal != nil {
		s.posLocal.Close()
		s.posLocal = nil
	}
	s.localCap = 0
}

func (s *Slab) ensureContactScratch(count int) {
	if count <= s.contactBufs.cap && s.contactBufs.pos != nil {
		return
	}
	s.closeContactScratch()
	if count <= 0 {
		return
	}
	capN := max(count, 64)
	u := uint64(capN)
	s.contactBufs.pos = s.gpu(u * 12)
	s.contactBufs.vel = s.gpu(u * 12)
	s.contactBufs.mass = s.gpu(u * 4)
	s.contactBufs.heat = s.gpu(u * 4)
	s.contactBufs.velOut = s.gpu(u * 12)
	s.contactBufs.qOut = s.gpu(u * 4)
	s.contactBufs.report = s.gpu(u * 28)
	s.contactBufs.status = s.gpu(u * 4)
	s.contactBufs.cap = capN
}

func (s *Slab) closeContactScratch() {
	for _, b := range []*Buffer{
		s.contactBufs.pos, s.contactBufs.vel, s.contactBufs.mass, s.contactBufs.heat,
		s.contactBufs.velOut, s.contactBufs.qOut, s.contactBufs.report, s.contactBufs.status,
	} {
		if b != nil {
			b.Close()
		}
	}
	s.contactBufs = slabContactScratch{}
}

func (s *Slab) interiorHydroParams(dt float32) hydroParameters {
	d := s.domain
	p := s.physics
	return hydroParameters{
		uint32(s.cfg.InteriorCells()),
		uint32(s.cfg.NXLocal()),
		uint32(s.cfg.GlobalY),
		uint32(s.cfg.GlobalZ),
		float32(d.GridSpacing()),
		dt,
		float32(d.Gamma),
		float32(d.CV),
		float32(d.Mu),
		0,
		float32(d.KThermal),
		float32(p.EtaPressure),
		float32(p.EtaSync),
		float32(p.CFL),
		1,
		0,
	}
}

func (s *Slab) paddedHydroParams(dt float32) hydroParameters {
	d := s.domain
	p := s.physics
	return hydroParameters{
		uint32(s.cfg.PaddedCells()),
		uint32(s.cfg.NXPad()),
		uint32(s.cfg.GlobalY),
		uint32(s.cfg.GlobalZ),
		float32(d.GridSpacing()),
		dt,
		float32(d.Gamma),
		float32(d.CV),
		float32(d.Mu),
		0,
		float32(d.KThermal),
		float32(p.EtaPressure),
		float32(p.EtaSync),
		float32(p.CFL),
		1,
		0,
	}
}

func (s *Slab) globalHydroParams(dt float32) hydroParameters {
	d := s.domain
	p := s.physics
	return hydroParameters{
		uint32(d.CellCount()),
		uint32(s.cfg.GlobalX),
		uint32(s.cfg.GlobalY),
		uint32(s.cfg.GlobalZ),
		float32(d.GridSpacing()),
		dt,
		float32(d.Gamma),
		float32(d.CV),
		float32(d.Mu),
		0,
		float32(d.KThermal),
		float32(p.EtaPressure),
		float32(p.EtaSync),
		float32(p.CFL),
		1,
		0,
	}
}

func (s *Slab) wrapFloat32(x, extent float32) float32 {
	if extent <= 0 {
		return x
	}
	r := float32(math.Mod(float64(x), float64(extent)))
	if r < 0 {
		r += extent
	}
	if r == extent {
		return 0
	}
	return r
}

func (s *Slab) mapLocalPos(globalSrc, localDst []float32, n int) {
	dx := float32(s.domain.GridSpacing())
	lx := float32(s.cfg.GlobalX) * dx
	haloShift := float32(s.cfg.Halo) * dx
	x0 := float32(s.cfg.XBegin) * dx
	maxLocal := haloShift + float32(s.cfg.NXLocal())*dx
	for i := range n {
		rel := s.wrapFloat32(globalSrc[3*i]-x0, lx)
		xLoc := haloShift + rel
		if s.cfg.Halo > 0 && xLoc >= maxLocal {
			xLoc = math.Nextafter32(maxLocal, 0)
		}
		localDst[3*i+0] = xLoc
		localDst[3*i+1] = globalSrc[3*i+1]
		localDst[3*i+2] = globalSrc[3*i+2]
	}
}

func (s *Slab) mapLocalPosAllowGhost(globalSrc, localDst []float32, n int) {
	dx := float32(s.domain.GridSpacing())
	lx := float32(s.cfg.GlobalX) * dx
	ly := float32(s.cfg.GlobalY) * dx
	lz := float32(s.cfg.GlobalZ) * dx
	haloShift := float32(s.cfg.Halo) * dx
	nxLoc := float32(s.cfg.NXLocal()) * dx
	xMid := (float32(s.cfg.XBegin) + 0.5*float32(s.cfg.NXLocal())) * dx
	localMid := haloShift + 0.5*nxLoc
	maxPad := float32(s.cfg.NXPad()) * dx
	for i := range n {
		var xLoc float32
		if s.cfg.Halo == 0 {
			xLoc = s.wrapFloat32(globalSrc[3*i], lx)
		} else {
			dMid := s.wrapFloat32(globalSrc[3*i]-xMid+0.5*lx, lx) - 0.5*lx
			xLoc = localMid + dMid
			if xLoc < 0 {
				xLoc = 0
			} else if xLoc >= maxPad {
				xLoc = math.Nextafter32(maxPad, 0)
			}
		}
		localDst[3*i+0] = xLoc
		localDst[3*i+1] = s.wrapFloat32(globalSrc[3*i+1], ly)
		localDst[3*i+2] = s.wrapFloat32(globalSrc[3*i+2], lz)
	}
}

func (s *Slab) mapGlobalPos(localSrc, globalDst []float32, n int) {
	dx := float32(s.domain.GridSpacing())
	lx := float32(s.cfg.GlobalX) * dx
	haloShift := float32(s.cfg.Halo) * dx
	x0 := float32(s.cfg.XBegin) * dx
	for i := range n {
		globalDst[3*i+0] = s.wrapFloat32(x0+(localSrc[3*i]-haloShift), lx)
		globalDst[3*i+1] = localSrc[3*i+1]
		globalDst[3*i+2] = localSrc[3*i+2]
	}
}

func (s *Slab) LoadParticles(state *State) {
	s.stability.invalidate()
	s.checkpoints.invalidate()
	if state == nil || state.N == 0 {
		s.particles = 0
		s.bytesCol = s.bytesCol[:0]
		s.seqs = s.seqs[:0]
		s.tokenIDs = s.tokenIDs[:0]
		s.contentIDs = s.contentIDs[:0]
		s.clamped = s.clamped[:0]
		s.dark = s.dark[:0]
		s.waveProjectionReady = false
		return
	}
	if s.particles != state.N || !slices.Equal(s.contentIDs, state.ContentIDs) {
		s.waveProjectionReady = false
	}
	s.allocateParticles(state.N)
	s.particles = state.N
	s.bytesCol = append(s.bytesCol[:0], state.Bytes...)
	s.seqs = append(s.seqs[:0], state.Seqs...)
	s.tokenIDs = append(s.tokenIDs[:0], state.TokenIDs...)
	s.contentIDs = append(s.contentIDs[:0], state.ContentIDs...)
	s.clamped = append(s.clamped[:0], state.Clamped...)
	s.dark = append(s.dark[:0], state.Dark...)

	copy(s.pos.Float32Slice(), state.Pos)
	copy(s.vel.Float32Slice(), state.Vel)
	state.ensureCoherencePosition()
	copy(s.coherencePosition.Float32Slice(), state.CoherencePosition)
	s.pilotPrevious.Zero()
	copy(s.pilotPrevious.Float32Slice(), state.PilotVel)
	s.phasePrior.Zero()
	copy(s.phasePrior.Float32Slice(), state.PhasePotential)
	copy(s.mass.Float32Slice(), state.Mass)
	copy(s.heat.Float32Slice(), state.Heat)
	state.ensureMaterialEnergy()
	copy(s.materialEnergy.Float32Slice(), state.MaterialEnergy)
	copy(s.oscEnergy.Float32Slice(), state.Energy)
	copy(s.phase.Float32Slice(), state.Phase)
	copy(s.omega.Float32Slice(), state.Omega)
	amp := s.amp.Float32Slice()
	for i := range state.N {
		a := float32(math.Sqrt(float64(state.Energy[i])))
		amp[i] = a
		state.Amp[i] = a
	}
}

func (s *Slab) StoreParticles() *State {
	n := s.particles
	out := newState(n)
	if n == 0 {
		return out
	}
	s.engine.Synchronize()
	copy(out.Bytes, s.bytesCol)
	copy(out.Seqs, s.seqs)
	copy(out.TokenIDs, s.tokenIDs)
	copy(out.ContentIDs, s.contentIDs)
	copy(out.Clamped, s.clamped)
	copy(out.Dark, s.dark)
	copy(out.Pos, s.pos.Float32Slice()[:3*n])
	copy(out.Vel, s.vel.Float32Slice()[:3*n])
	copy(out.CoherencePosition, s.coherencePosition.Float32Slice()[:3*n])
	copy(out.PilotVel, s.pilotPrevious.Float32Slice()[:3*n])
	copy(out.PhasePotential, s.phasePrior.Float32Slice()[:n])
	copy(out.Mass, s.mass.Float32Slice()[:n])
	copy(out.Heat, s.heat.Float32Slice()[:n])
	out.MaterialEnergy = make([]float32, n)
	copy(out.MaterialEnergy, s.materialEnergy.Float32Slice()[:n])
	copy(out.Energy, s.oscEnergy.Float32Slice()[:n])
	copy(out.Phase, s.phase.Float32Slice()[:n])
	copy(out.Omega, s.omega.Float32Slice()[:n])
	copy(out.Amp, s.amp.Float32Slice()[:n])
	return out
}

func (s *Slab) copyParticleRow(dst *State, src int) {
	dst.ensureCoherencePosition()
	dst.ensureMaterialEnergy()
	dst.Bytes = append(dst.Bytes, s.bytesCol[src])
	dst.Seqs = append(dst.Seqs, s.seqs[src])
	dst.TokenIDs = append(dst.TokenIDs, s.tokenIDs[src])
	dst.ContentIDs = append(dst.ContentIDs, s.contentIDs[src])
	dst.Clamped = append(dst.Clamped, s.clamped[src])
	dst.Dark = append(dst.Dark, s.dark[src])

	pos := s.pos.Float32Slice()
	vel := s.vel.Float32Slice()
	coh := s.coherencePosition.Float32Slice()
	pil := s.pilotPrevious.Float32Slice()
	dst.Pos = append(dst.Pos, pos[3*src], pos[3*src+1], pos[3*src+2])
	dst.Vel = append(dst.Vel, vel[3*src], vel[3*src+1], vel[3*src+2])
	dst.CoherencePosition = append(dst.CoherencePosition, coh[3*src], coh[3*src+1], coh[3*src+2])
	dst.PilotVel = append(dst.PilotVel, pil[3*src], pil[3*src+1], pil[3*src+2])

	dst.Phase = append(dst.Phase, s.phase.Float32Slice()[src])
	dst.Omega = append(dst.Omega, s.omega.Float32Slice()[src])
	dst.Energy = append(dst.Energy, s.oscEnergy.Float32Slice()[src])
	dst.Mass = append(dst.Mass, s.mass.Float32Slice()[src])
	dst.Heat = append(dst.Heat, s.heat.Float32Slice()[src])
	dst.MaterialEnergy = append(dst.MaterialEnergy, s.materialEnergy.Float32Slice()[src])
	dst.Amp = append(dst.Amp, s.amp.Float32Slice()[src])
	dst.PhasePotential = append(dst.PhasePotential, s.phasePrior.Float32Slice()[src])
	dst.N++
}

func (s *Slab) swapRemoveParticle(index int) {
	last := s.particles - 1
	if index != last {
		s.bytesCol[index] = s.bytesCol[last]
		s.seqs[index] = s.seqs[last]
		s.tokenIDs[index] = s.tokenIDs[last]
		s.contentIDs[index] = s.contentIDs[last]
		s.clamped[index] = s.clamped[last]
		s.dark[index] = s.dark[last]

		for _, b3 := range []*Buffer{s.pos, s.vel, s.coherencePosition, s.pilotPrevious} {
			sl := b3.Float32Slice()
			copy(sl[3*index:3*index+3], sl[3*last:3*last+3])
		}
		for _, b1 := range []*Buffer{s.phase, s.omega, s.oscEnergy, s.mass, s.heat, s.materialEnergy, s.amp, s.phasePrior} {
			sl := b1.Float32Slice()
			sl[index] = sl[last]
		}
	}
	s.particles = last
	s.bytesCol = s.bytesCol[:last]
	s.seqs = s.seqs[:last]
	s.tokenIDs = s.tokenIDs[:last]
	s.contentIDs = s.contentIDs[:last]
	s.clamped = s.clamped[:last]
	s.dark = s.dark[:last]
}

/*
ExtractMigratingParticles partitions particles whose X coordinate stepped outside
[XBegin, XEnd) into left-bound and right-bound batches, removing them from this slab.
*/
func (s *Slab) ExtractMigratingParticles() (leftOut, rightOut *State) {
	if s.cfg.Ranks <= 1 || s.particles == 0 {
		return nil, nil
	}
	s.engine.Synchronize()
	dx := float32(s.domain.GridSpacing())
	lx := float32(s.cfg.GlobalX) * dx
	pos := s.pos.Float32Slice()

	for i := 0; i < s.particles; {
		x := s.wrapFloat32(pos[3*i], lx)
		cellX := int(math.Floor(float64(x)/float64(dx))) % s.cfg.GlobalX
		if cellX >= s.cfg.XBegin && cellX < s.cfg.XEnd {
			i++
			continue
		}
		distLeft := (s.cfg.XBegin - cellX + s.cfg.GlobalX) % s.cfg.GlobalX
		distRight := (cellX - s.cfg.XEnd + 1 + s.cfg.GlobalX) % s.cfg.GlobalX
		if distLeft < distRight {
			if leftOut == nil {
				leftOut = newState(0)
			}
			s.copyParticleRow(leftOut, i)
		} else {
			if rightOut == nil {
				rightOut = newState(0)
			}
			s.copyParticleRow(rightOut, i)
		}
		s.swapRemoveParticle(i)
		s.stability.invalidate()
		s.checkpoints.invalidate()
	}
	return leftOut, rightOut
}

/*
AbsorbParticles appends arriving particles (e.g., from +/-X migration) onto this
slab without disturbing resident state.
*/
func (s *Slab) AbsorbParticles(in *State) {
	if in == nil || in.N == 0 {
		return
	}
	s.engine.Synchronize()
	oldN := s.particles
	newN := oldN + in.N
	s.allocateParticles(newN)

	in.ensureCoherencePosition()
	in.ensureMaterialEnergy()

	s.bytesCol = append(s.bytesCol, in.Bytes...)
	s.seqs = append(s.seqs, in.Seqs...)
	s.tokenIDs = append(s.tokenIDs, in.TokenIDs...)
	s.contentIDs = append(s.contentIDs, in.ContentIDs...)
	s.clamped = append(s.clamped, in.Clamped...)
	s.dark = append(s.dark, in.Dark...)

	copy(s.pos.Float32Slice()[3*oldN:3*newN], in.Pos[:3*in.N])
	copy(s.vel.Float32Slice()[3*oldN:3*newN], in.Vel[:3*in.N])
	copy(s.coherencePosition.Float32Slice()[3*oldN:3*newN], in.CoherencePosition[:3*in.N])
	if len(in.PilotVel) == 3*in.N {
		copy(s.pilotPrevious.Float32Slice()[3*oldN:3*newN], in.PilotVel)
	} else {
		clear(s.pilotPrevious.Float32Slice()[3*oldN:3*newN])
	}
	if len(in.PhasePotential) == in.N {
		copy(s.phasePrior.Float32Slice()[oldN:newN], in.PhasePotential)
	} else {
		clear(s.phasePrior.Float32Slice()[oldN:newN])
	}
	copy(s.mass.Float32Slice()[oldN:newN], in.Mass[:in.N])
	copy(s.heat.Float32Slice()[oldN:newN], in.Heat[:in.N])
	copy(s.materialEnergy.Float32Slice()[oldN:newN], in.MaterialEnergy[:in.N])
	copy(s.oscEnergy.Float32Slice()[oldN:newN], in.Energy[:in.N])
	copy(s.phase.Float32Slice()[oldN:newN], in.Phase[:in.N])
	copy(s.omega.Float32Slice()[oldN:newN], in.Omega[:in.N])
	amp := s.amp.Float32Slice()
	for i := range in.N {
		amp[oldN+i] = float32(math.Sqrt(float64(in.Energy[i])))
	}
	s.particles = newN
	s.stability.invalidate()
	s.checkpoints.invalidate()
}

func (s *Slab) CaptureCheckpoint(slot int) {
	s.checkpoints.captureSlot(s, slot)
}

func (s *Slab) RestoreCheckpoint(slot int) {
	s.checkpoints.restoreSlot(s, slot)
}

func (s *Slab) BeginMacroHealth(priorGravityField float64, exogenous float64) {
	s.health = PhysicsHealth{UnresolvedCoupling: true}
	s.health.Sources.GravityFieldEnergy = priorGravityField
	s.health.Sources.ExogenousParticleEnergy = exogenous
	s.checkpoints.invalidate()
	s.stability.clearBooking()
}

func (s *Slab) SetStepDeltaT(dt float32) {
	s.rates.deltaT = float64(dt)
}

func (s *Slab) Health() PhysicsHealth { return s.health }

func (s *Slab) ValidateInputs() error {
	if err := s.physics.validate(); err != nil {
		return err
	}
	if s.particles == 0 {
		return nil
	}
	s.engine.Synchronize()
	m, q, e := s.mass.Float32Slice(), s.heat.Float32Slice(), s.oscEnergy.Float32Slice()
	pos, vel := s.pos.Float32Slice(), s.vel.Float32Slice()
	phase, omega := s.phase.Float32Slice(), s.omega.Float32Slice()
	total, priorPos := s.materialEnergy.Float32Slice(), s.coherencePosition.Float32Slice()
	pilot, prior := s.pilotPrevious.Float32Slice(), s.phasePrior.Float32Slice()
	for i := range s.particles {
		if !isPositiveFinite(float64(m[i])) || !finite(float64(q[i])) || q[i] < 0 || !finite(float64(e[i])) || e[i] < 0 ||
			!finite(float64(phase[i])) || !finite(float64(omega[i])) || !finite(float64(prior[i])) || !finite(float64(total[i])) || total[i] < 0 {
			return &CoupledStepError{"input", i, false, fmt.Sprintf("m=%g Q=%g Eosc=%g", m[i], q[i], e[i])}
		}
		for a := range 3 {
			if !finite(float64(pos[3*i+a])) || !finite(float64(vel[3*i+a])) || !finite(float64(pilot[3*i+a])) || !finite(float64(priorPos[3*i+a])) {
				return &CoupledStepError{"input", i, false, "nonfinite position/velocity"}
			}
		}
	}
	return nil
}

func (s *Slab) ParticleTotals() (mass, thermal, osc, kinetic float64, momentum [3]float64) {
	if s.particles == 0 {
		return
	}
	s.engine.Synchronize()
	m, q, e, v := s.mass.Float32Slice(), s.heat.Float32Slice(), s.oscEnergy.Float32Slice(), s.vel.Float32Slice()
	for i := range s.particles {
		mi := float64(m[i])
		mass += mi
		thermal += float64(q[i])
		osc += float64(e[i])
		for a := range 3 {
			vi := float64(v[3*i+a])
			kinetic += 0.5 * mi * vi * vi
			momentum[a] += mi * vi
		}
	}
	return
}

func (s *Slab) MaterialTotal() float64 {
	if s.particles == 0 {
		return 0
	}
	s.engine.Synchronize()
	sum := 0.0
	for _, v := range s.materialEnergy.Float32Slice()[:s.particles] {
		sum += float64(v)
	}
	return sum
}

func (s *Slab) materialWork(i int, work float64) error {
	data := s.materialEnergy.Float32Slice()
	old := float64(data[i])
	next := float32(old + work)
	if !finite(float64(next)) || next < 0 {
		return &CoupledStepError{"material energy source", i, true, fmt.Sprintf("E=%g work=%g", old, work)}
	}
	data[i] = next
	s.health.Sources.MaterialRoundoff += float64(next) - old - work
	return nil
}

/* --- Zero-copy contiguous X-plane halo methods (side 0 = left, 1 = right) --- */

func (s *Slab) HydroBoundary(bufKind int, side int) []float32 {
	if s.cfg.Halo == 0 {
		return nil
	}
	s.engine.Synchronize()
	var buf *Buffer
	switch bufKind {
	case 0:
		buf = s.hydro
	case 1:
		buf = s.hydroWork1
	case 2:
		buf = s.poisson.fluxBase
	default:
		return nil
	}
	stride := s.cfg.PlaneFloats() * 6
	planes := s.cfg.Halo
	startX := s.cfg.Halo
	if side == 1 {
		startX = s.cfg.Halo + s.cfg.NXLocal() - planes
	}
	sl := buf.Float32Slice()
	out := make([]float32, planes*stride)
	copy(out, sl[startX*stride:(startX+planes)*stride])
	return out
}

func (s *Slab) ApplyHydroHalo(bufKind int, side int, data []float32) {
	if s.cfg.Halo == 0 || len(data) == 0 {
		return
	}
	s.engine.Synchronize()
	var buf *Buffer
	switch bufKind {
	case 0:
		buf = s.hydro
	case 1:
		buf = s.hydroWork1
	case 2:
		buf = s.poisson.fluxBase
	default:
		return
	}
	stride := s.cfg.PlaneFloats() * 6
	startX := 0
	if side == 1 {
		startX = s.cfg.Halo + s.cfg.NXLocal()
	}
	copy(buf.Float32Slice()[startX*stride:startX*stride+len(data)], data)
}

func (s *Slab) DepositRightGhost() []float32 {
	if s.cfg.Halo == 0 {
		return nil
	}
	s.engine.Synchronize()
	stride := s.cfg.PlaneFloats() * 6
	startX := s.cfg.Halo + s.cfg.NXLocal()
	total := s.cfg.Halo * stride
	out := make([]float32, total)
	copy(out, s.hydro.Float32Slice()[startX*stride:startX*stride+total])
	return out
}

func (s *Slab) DepositLeftGhost() []float32 {
	if s.cfg.Halo == 0 {
		return nil
	}
	s.engine.Synchronize()
	stride := s.cfg.PlaneFloats() * 6
	total := s.cfg.Halo * stride
	out := make([]float32, total)
	copy(out, s.hydro.Float32Slice()[:total])
	return out
}

func (s *Slab) AddLeftDepositGhost(planes []float32) {
	if s.cfg.Halo == 0 {
		return
	}
	s.engine.Synchronize()
	stride := s.cfg.PlaneFloats() * 6
	u := s.hydro.Float32Slice()
	nPlanes := len(planes) / stride
	if len(planes)%stride != 0 || nPlanes == 0 {
		return
	}
	for p := range nPlanes {
		dstX := s.cfg.Halo + p
		if dstX < s.cfg.Halo || dstX >= s.cfg.Halo+s.cfg.NXLocal() {
			continue
		}
		src := planes[p*stride : (p+1)*stride]
		dst := dstX * stride
		for i := range stride {
			u[dst+i] += src[i]
		}
	}
}

func (s *Slab) AddRightDepositGhost(planes []float32) {
	if s.cfg.Halo == 0 {
		return
	}
	s.engine.Synchronize()
	stride := s.cfg.PlaneFloats() * 6
	u := s.hydro.Float32Slice()
	nPlanes := len(planes) / stride
	if len(planes)%stride != 0 || nPlanes == 0 {
		return
	}
	baseX := s.cfg.Halo + s.cfg.NXLocal() - nPlanes
	for p := range nPlanes {
		dstX := baseX + p
		if dstX < s.cfg.Halo || dstX >= s.cfg.Halo+s.cfg.NXLocal() {
			continue
		}
		src := planes[p*stride : (p+1)*stride]
		dst := dstX * stride
		for i := range stride {
			u[dst+i] += src[i]
		}
	}
}

func (s *Slab) ClearHydroGhosts() {
	if s.cfg.Halo == 0 {
		return
	}
	s.engine.Synchronize()
	stride := s.cfg.PlaneFloats() * 6
	u := s.hydro.Float32Slice()
	clear(u[:s.cfg.Halo*stride])
	clear(u[(s.cfg.Halo+s.cfg.NXLocal())*stride:])
}

func (s *Slab) PhiBoundary(bufKind, side int) []float32 {
	if s.cfg.Halo == 0 {
		return nil
	}
	s.engine.Synchronize()
	buf := s.poisson.phiPadded
	if bufKind == 1 {
		buf = s.poisson.phiPrior
	}
	stride := s.cfg.PlaneFloats()
	planes := s.cfg.Halo
	startX := s.cfg.Halo
	if side == 1 {
		startX = s.cfg.Halo + s.cfg.NXLocal() - planes
	}
	out := make([]float32, planes*stride)
	copy(out, buf.Float32Slice()[startX*stride:(startX+planes)*stride])
	return out
}

func (s *Slab) ApplyPhiHalo(bufKind, side int, data []float32) {
	if s.cfg.Halo == 0 || len(data) == 0 {
		return
	}
	s.engine.Synchronize()
	buf := s.poisson.phiPadded
	if bufKind == 1 {
		buf = s.poisson.phiPrior
	}
	stride := s.cfg.PlaneFloats()
	startX := 0
	if side == 1 {
		startX = s.cfg.Halo + s.cfg.NXLocal()
	}
	copy(buf.Float32Slice()[startX*stride:startX*stride+len(data)], data)
}

func (s *Slab) PsiBoundary(side int) []float32 {
	if s.cfg.Halo == 0 {
		return nil
	}
	s.engine.Synchronize()
	stride := s.cfg.PlaneFloats()
	planes := s.cfg.Halo
	startX := s.cfg.Halo
	if side == 1 {
		startX = s.cfg.Halo + s.cfg.NXLocal() - planes
	}
	block := planes * stride
	out := make([]float32, 4*block)
	copy(out[0:block], s.psiRe.Float32Slice()[startX*stride:(startX+planes)*stride])
	copy(out[block:2*block], s.psiIm.Float32Slice()[startX*stride:(startX+planes)*stride])
	copy(out[2*block:3*block], s.psiStartRe.Float32Slice()[startX*stride:(startX+planes)*stride])
	copy(out[3*block:4*block], s.psiStartIm.Float32Slice()[startX*stride:(startX+planes)*stride])
	return out
}

func (s *Slab) ApplyPsiHalo(side int, data []float32) {
	if s.cfg.Halo == 0 || len(data) == 0 {
		return
	}
	s.engine.Synchronize()
	stride := s.cfg.PlaneFloats()
	block := s.cfg.Halo * stride
	if len(data) != 4*block {
		return
	}
	startX := 0
	if side == 1 {
		startX = s.cfg.Halo + s.cfg.NXLocal()
	}
	copy(s.psiRe.Float32Slice()[startX*stride:(startX+s.cfg.Halo)*stride], data[0:block])
	copy(s.psiIm.Float32Slice()[startX*stride:(startX+s.cfg.Halo)*stride], data[block:2*block])
	copy(s.psiStartRe.Float32Slice()[startX*stride:(startX+s.cfg.Halo)*stride], data[2*block:3*block])
	copy(s.psiStartIm.Float32Slice()[startX*stride:(startX+s.cfg.Halo)*stride], data[3*block:4*block])
}

/* --- Physics phase methods --- */

func (s *Slab) DepositMaterial() (DepositSummary, error) {
	s.engine.Synchronize()
	if s.particles > 0 {
		s.allocateLocalPos(s.particles)
		s.mapLocalPos(s.pos.Float32Slice()[:3*s.particles], s.posLocal.Float32Slice()[:3*s.particles], s.particles)
		if err := s.engine.DepositMaterial(
			s.posLocal, s.vel, s.mass, s.heat, s.materialEnergy,
			s.hydro, s.particleStatus, s.particles, s.paddedHydroParams(1),
		); err != nil {
			return DepositSummary{}, err
		}
		if err := checkFlags("PIC deposit", s.particleStatus, s.particles); err != nil {
			return DepositSummary{}, err
		}
	} else {
		s.hydro.Zero()
	}
	return DepositSummary{MaterialTotal: s.MaterialTotal()}, nil
}

func (s *Slab) InteriorHydroEnergy() float64 {
	s.engine.Synchronize()
	u := s.hydro.Float32Slice()
	stride := s.cfg.PlaneFloats()
	begin := s.cfg.Halo * stride
	end := (s.cfg.Halo + s.cfg.NXLocal()) * stride
	sum := 0.0
	for i := begin; i < end; i++ {
		sum += float64(u[6*i+4])
	}
	dx := s.domain.GridSpacing()
	return sum * dx * dx * dx
}

func (s *Slab) FinalizeDepositResidual(globalDeposited, globalMaterial float64, isPrimary bool) error {
	if err := s.ExportDual(); err != nil {
		return err
	}
	localE := s.InteriorHydroEnergy()
	residual := 0.0
	if isPrimary {
		residual = globalDeposited - globalMaterial
		s.health.Sources.PICDepositEnergyResidual += residual
	}
	s.stability.recordDeposit(localE, residual)
	s.checkpoints.invalidate()
	return nil
}

func (s *Slab) ExportDual() error {
	if err := s.engine.ExportDual(s.hydro, s.rho, s.mom, s.energy, s.hydroStatus, s.paddedHydroParams(1)); err != nil {
		return err
	}
	return checkFlags("hydro primitive export", s.hydroStatus, s.cfg.PaddedCells())
}

func (s *Slab) LocalStability() (StabilitySummary, error) {
	if err := s.ValidateInputs(); err != nil {
		return StabilitySummary{}, err
	}
	xBegin := s.cfg.Halo
	xEnd := s.cfg.Halo + s.cfg.NXLocal()
	if err := s.engine.HydroRatesSlab(s.hydro, s.poisson.accel, s.hydroDiagnostics, s.hydroStatus, s.paddedHydroParams(1), xBegin, xEnd); err != nil {
		return StabilitySummary{}, err
	}
	s.engine.Synchronize()

	d := s.domain
	dx := d.GridSpacing()
	rho, mom, e := s.rho.Float32Slice(), s.mom.Float32Slice(), s.energy.Float32Slice()
	diag := s.hydroDiagnostics.Float32Slice()
	stride := s.cfg.PlaneFloats()
	cBegin := xBegin * stride
	cEnd := xEnd * stride

	var out StabilitySummary
	for c := cBegin; c < cEnd; c++ {
		out.MaxRate = math.Max(out.MaxRate, float64(diag[8*c]))
		r := float64(rho[c])
		if r == 0 {
			continue
		}
		sound := math.Sqrt(d.Gamma * (d.Gamma - 1) * float64(e[c]) / r)
		rate, maxAxis := 0.0, 0.0
		for a := range 3 {
			axisSpeed := math.Abs(float64(mom[3*c+a])) / r
			maxAxis = math.Max(maxAxis, axisSpeed)
			rate += (axisSpeed + sound) / dx
		}
		out.HyperbolicRate = math.Max(out.HyperbolicRate, rate)
		muCap := r * (maxAxis + sound) * dx
		muEff := math.Min(d.Mu, muCap)
		kEff := math.Min(d.KThermal, muCap*d.CV)
		out.ViscousRate = math.Max(out.ViscousRate, 24*muEff/(r*dx*dx))
		out.ThermalRate = math.Max(out.ThermalRate, 12*kEff/(r*d.CV*dx*dx))
	}

	if s.particles > 0 {
		v := s.vel.Float32Slice()
		for i := range s.particles {
			var sv float64
			for a := range 3 {
				sv += float64(v[3*i+a]) * float64(v[3*i+a])
			}
			out.MaxSpeed = math.Max(out.MaxSpeed, math.Sqrt(sv))
		}
		out.MaxPhaseRate = s.lastPhaseRate
		for _, w := range s.omega.Float32Slice()[:s.particles] {
			out.MaxPhaseRate = math.Max(out.MaxPhaseRate, math.Abs(float64(w)))
		}
	} else {
		out.MaxPhaseRate = s.lastPhaseRate
	}

	if s.physics.Contacts.Enabled {
		cRes, err := s.ContactKick(1, true)
		if err != nil {
			return StabilitySummary{}, err
		}
		out.ContactDT = cRes.LimitedDT
		out.ContactElastic = cRes.ElasticEnergy
	}
	return out, nil
}

func (s *Slab) ApplyStabilityLimits(global StabilitySummary) float64 {
	dx := s.domain.GridSpacing()
	p := s.physics
	h := &s.health.Integrator
	h.HyperbolicDT = diagnosticBound(global.HyperbolicRate, p.CFL)
	h.ViscousDT = diagnosticBound(global.ViscousRate, p.CFL)
	h.ThermalDT = diagnosticBound(global.ThermalRate, p.CFL)
	h.ParticleDT = diagnosticBound(global.MaxSpeed, p.ParticleCells*dx)
	h.PhaseDT = diagnosticBound(global.MaxPhaseRate, p.PhaseRadians)
	h.CombinedDT = diagnosticBound(global.MaxRate, p.CFL)

	bound := p.MaxStep
	if global.MaxPhaseRate > 0 {
		bound = math.Min(bound, p.PhaseRadians/global.MaxPhaseRate)
	}
	if global.MaxRate > 0 {
		bound = math.Min(bound, p.CFL/global.MaxRate)
	}
	if global.MaxSpeed > 0 {
		bound = math.Min(bound, p.ParticleCells*dx/global.MaxSpeed)
	}
	if p.Contacts.Enabled && global.ContactDT > 0 {
		bound = math.Min(bound, global.ContactDT)
		h.ContactDT = global.ContactDT
		s.health.Contact = ContactHealth{Enabled: true, ElasticEnergy: global.ContactElastic, LimitedDT: global.ContactDT}
	}
	s.stability.recordLimit(bound, *h)
	return bound
}

/* --- Gas & Gravity phases --- */

func (s *Slab) PoissonInitAndForwardYZ(gravityG float32) ([]float32, error) {
	s.stability.invalidate()
	s.checkpoints.invalidate()
	return s.poisson.initAndForwardYZ(s, gravityG)
}

func (s *Slab) PoissonPencilPass(pencils []float32) ([]float32, error) {
	return s.poisson.pencilPass(s, pencils)
}

func (s *Slab) PoissonBackwardYZAndExport(transposed []float32) error {
	return s.poisson.backwardYZAndExport(s, transposed)
}

func (s *Slab) PoissonGradAndStats(dt float32) (GravitySummary, error) {
	return s.poisson.gradAndStats(s, dt)
}

func (s *Slab) GravityKick(dt float32, stage int, globalFieldEnergy float64, isPrimary bool) (float64, error) {
	if stage == 0 {
		s.poisson.kickWork.Zero()
		priorField := s.health.Sources.GravityFieldEnergy
		if isPrimary {
			s.health.Sources.GravityRebuildChange += globalFieldEnergy - priorField
		}
	}
	if isPrimary {
		s.health.Sources.GravityFieldEnergy = globalFieldEnergy
	}
	delta, err := s.poisson.kickInterior(s, dt)
	if err != nil {
		return 0, err
	}
	s.health.Sources.GravityWork += delta
	return delta, nil
}

func (s *Slab) SaveGravityStage() {
	s.poisson.saveStage(s)
}

func (s *Slab) HydroStage1(dt float32) error {
	s.stability.invalidate()
	s.checkpoints.invalidate()
	xBegin := s.cfg.Halo
	xEnd := s.cfg.Halo + s.cfg.NXLocal()
	return s.engine.HydroStageSlab(s.hydro, s.hydro, s.hydroWork1, s.hydroStatus, s.poisson.accel, s.paddedHydroParams(dt), 0, xBegin, xEnd)
}

func (s *Slab) HydroStage2AndBudget(dt float32) (GasSummary, error) {
	before := s.InteriorHydroEnergy()
	xBegin := s.cfg.Halo
	xEnd := s.cfg.Halo + s.cfg.NXLocal()
	hp := s.paddedHydroParams(dt)
	if err := s.engine.HydroStageSlab(s.hydro, s.hydroWork1, s.hydroOut, s.hydroStatus, s.poisson.accel, hp, 1, xBegin, xEnd); err != nil {
		return GasSummary{}, err
	}
	if err := s.engine.HydroBudgetSlab(s.hydro, s.hydroWork1, s.hydroDiagnostics, s.hydroStatus, hp, xBegin, xEnd); err != nil {
		return GasSummary{}, err
	}
	s.engine.Synchronize()
	budget := s.hydroDiagnostics.Float32Slice()
	stride := s.cfg.PlaneFloats()
	cBegin := xBegin * stride
	cEnd := xEnd * stride
	vol := math.Pow(s.domain.GridSpacing(), 3)
	var sum GasSummary
	sum.EnergyBefore = before
	for i := cBegin; i < cEnd; i++ {
		vh := float64(budget[2*i]) * vol
		tc := float64(budget[2*i+1]) * vol
		sum.ViscousToHeat += vh
		sum.ThermalConductionNet += tc
		s.health.Sources.ViscousToHeat += vh
		s.health.Sources.ThermalConductionNet += tc
	}
	s.poisson.copyInteriorHydro(s.hydro.UInt32Slice(), s.hydroOut.UInt32Slice(), cBegin, cEnd)
	sum.EnergyAfter = s.InteriorHydroEnergy()
	return sum, nil
}

func (s *Slab) GravityCompatibleAndFinalize(dt float32, beforeEnergy, gravityWorkDelta, fieldBefore, fieldAfter float64, isPrimary bool) (float64, error) {
	compatWork := 0.0
	if s.physics.GravityG > 0 {
		var err error
		compatWork, err = s.poisson.compatible(s, dt)
		if err != nil {
			return 0, err
		}
		s.health.Sources.GravityWork += compatWork
	}
	afterEnergy := s.InteriorHydroEnergy()
	totalGWork := gravityWorkDelta + compatWork
	s.health.Sources.GasEnergyResidual += afterEnergy - beforeEnergy - totalGWork
	return compatWork, nil
}

/* --- Gather & Distributed Sinkhorn --- */

func (s *Slab) GatherDual(dt float32) error {
	if s.particles == 0 {
		return nil
	}
	s.allocateLocalPos(s.particles)
	s.mapLocalPos(s.pos.Float32Slice()[:3*s.particles], s.posLocal.Float32Slice()[:3*s.particles], s.particles)
	if err := s.engine.GatherDual(
		s.posLocal, s.mass, s.posOut, s.velOut, s.heatOut,
		s.hydro, s.particleStatus, s.particles, s.paddedHydroParams(dt),
	); err != nil {
		return err
	}
	if err := checkFlags("PIC gather", s.particleStatus, s.particles); err != nil {
		return err
	}
	s.mapGlobalPos(s.posOut.Float32Slice()[:3*s.particles], s.posOut.Float32Slice()[:3*s.particles], s.particles)
	return nil
}

func (s *Slab) GatheredPositions() []float32 {
	if s.particles == 0 {
		return nil
	}
	s.engine.Synchronize()
	out := make([]float32, 3*s.particles)
	copy(out, s.posOut.Float32Slice()[:3*s.particles])
	return out
}

func (s *Slab) GatheredMasses() []float32 {
	if s.particles == 0 {
		return nil
	}
	s.engine.Synchronize()
	out := make([]float32, s.particles)
	copy(out, s.mass.Float32Slice()[:s.particles])
	return out
}

func (s *Slab) RemapActiveStats() RemapCellSummary { return s.remap.prepareActive(s) }
func (s *Slab) RemapRowStep(posGlobal, colsGlobal []float32, width, massScale float32, resetCols bool) error {
	return s.remap.rowStep(s, posGlobal, colsGlobal, width, massScale, resetCols)
}
func (s *Slab) RemapColPartial(posGlobal []float32, width, massScale float32) (partial, peakVel []float32, err error) {
	return s.remap.colPartial(s, posGlobal, width, massScale)
}
func (s *Slab) RemapResidual(colsGlobal []float32, np int, width, massScale float32) (float32, error) {
	return s.remap.maxResidual(s, colsGlobal, np, width, massScale)
}
func (s *Slab) GravityRemapPhiSample() ([]float32, error) { return s.remap.samplePhi(s) }
func (s *Slab) PrepareRemapGravityDeposit() error {
	s.engine.Synchronize()
	copy(s.poisson.phiPrior.UInt32Slice(), s.poisson.phiPadded.UInt32Slice())
	copy(s.poisson.fluxBase.UInt32Slice(), s.hydro.UInt32Slice())
	if s.particles > 0 {
		s.allocateLocalPos(s.particles)
		s.mapLocalPosAllowGhost(s.posOut.Float32Slice()[:3*s.particles], s.posLocal.Float32Slice()[:3*s.particles], s.particles)
		if err := s.engine.DepositMaterial(
			s.posLocal, s.vel, s.mass, s.heat, s.materialEnergy,
			s.hydro, s.particleStatus, s.particles, s.paddedHydroParams(1),
		); err != nil {
			return err
		}
		return checkFlags("remap gravity deposit", s.particleStatus, s.particles)
	}
	s.hydro.Zero()
	return nil
}

func (s *Slab) RestoreHydroAfterRemapGravity() {
	s.engine.Synchronize()
	copy(s.hydro.UInt32Slice(), s.poisson.fluxBase.UInt32Slice())
}
func (s *Slab) RemapMoments1(lsGlobal, refVel []float32, width, massScale float32) ([]float32, error) {
	return s.remap.moments1(s, lsGlobal, refVel, width, massScale)
}
func (s *Slab) RemapMoments2(lsGlobal, refVel, deltaVel, atParticle []float32, width, massScale float32, gravity bool) ([]float32, error) {
	return s.remap.moments2(s, lsGlobal, refVel, deltaVel, atParticle, width, massScale, gravity)
}

func (s *Slab) RemapCommit(velLocal, heatLocal, totalLocal, gravWorkLocal []float32, summary RemapCommitSummary, isPrimary bool) error {
	n := s.particles
	cellStats := s.remap.prepareActive(s)
	var gravSum float64
	if n > 0 {
		s.engine.Synchronize()
		pos := s.pos.Float32Slice()
		posOut := s.posOut.Float32Slice()
		vel := s.vel.Float32Slice()
		heat := s.heat.Float32Slice()
		mat := s.materialEnergy.Float32Slice()
		copy(pos[:3*n], posOut[:3*n])
		copy(vel[:3*n], velLocal[:3*n])
		copy(heat[:n], heatLocal[:n])
		copy(mat[:n], totalLocal[:n])
		for _, g := range gravWorkLocal {
			gravSum += float64(g)
		}
	}
	s.stability.invalidate()
	s.checkpoints.invalidate()

	s.health.Remap = RemapHealth{
		MaxMarginalResidual: summary.MaxMarginalResidual,
		Iterations:          summary.Iterations,
		MassRoundoffScale:   summary.MassRoundoffScale,
		MixingToAuxiliary:   summary.MixingTotal,
		EnergyResidual:      summary.EnergyResidual,
		MomentumResidual:    summary.MomentumResidual,
		WidthCells:          summary.WidthCells,
	}
	if isPrimary {
		s.health.Sources.RemapMixingToAuxiliary += summary.MixingTotal
		if s.physics.GravityG > 0 {
			s.health.Sources.GravityRemapWork += summary.GravityRemapWork
			s.health.Sources.GravityFieldEnergy = summary.GravityFieldEnergy
			s.health.Sources.GravityRemapResidual += summary.GravityRemapError
		}
	}
	mass, _, _, _, mom := s.ParticleTotals()
	src := &s.health.Sources
	src.PICRemapMass += mass - cellStats.CellsMass
	src.PICRemapEnergy += s.MaterialTotal() - cellStats.GridEnergy - gravSum
	for a := range 3 {
		src.PICRemapMomentum[a] += mom[a] - cellStats.GridMomentum[a]
	}
	return nil
}

/* --- Hertz contacts with boundary ghosts --- */

func (s *Slab) ContactBoundaryParticles(side int) *State {
	if !s.physics.Contacts.Enabled || s.cfg.Ranks <= 1 || s.particles == 0 {
		return nil
	}
	s.engine.Synchronize()
	dx := float32(s.domain.GridSpacing())
	lx := float32(s.cfg.GlobalX) * dx
	cutoff := float32(4 * s.physics.Contacts.Radius)
	maxCut := float32(0.49) * lx
	if cutoff > maxCut {
		cutoff = maxCut
	}
	x0 := float32(s.cfg.XBegin) * dx
	x1 := float32(s.cfg.XEnd) * dx
	pos := s.pos.Float32Slice()
	var out *State
	for i := range s.particles {
		x := s.wrapFloat32(pos[3*i], lx)
		var dist float32
		if side == 0 {
			dist = s.wrapFloat32(x-x0, lx)
		} else {
			dist = s.wrapFloat32(x1-x, lx)
		}
		if dist <= cutoff {
			if out == nil {
				out = newState(0)
			}
			s.copyParticleRow(out, i)
		}
	}
	return out
}

func (s *Slab) SetContactGhosts(left, right *State) {
	s.contactBufs.ghosts = []*State{left, right}
}

func (s *Slab) ContactKick(dt float32, ratesOnly bool) (ContactSummary, error) {
	if !s.physics.Contacts.Enabled {
		return ContactSummary{}, nil
	}
	c := s.physics.Contacts
	d := s.domain
	if d.DomainX <= 4*c.Radius || d.DomainY <= 4*c.Radius || d.DomainZ <= 4*c.Radius {
		return ContactSummary{}, fmt.Errorf("Hertz cutoff requires each periodic extent > 4 radius")
	}
	dx := float32(d.GridSpacing())
	lx := float32(s.cfg.GlobalX) * dx
	x0 := float32(s.cfg.XBegin) * dx
	x1 := float32(s.cfg.XEnd) * dx
	cHalo := 0
	if s.cfg.Ranks > 1 {
		cHalo = max(s.cfg.Halo, int(math.Floor(4*c.Radius/float64(dx)))+1)
	}
	nxPad := s.cfg.NXLocal() + 2*cHalo
	if nxPad > s.cfg.GlobalX {
		nxPad = s.cfg.GlobalX
		cHalo = 0
	}

	s.engine.Synchronize()
	nLocal := s.particles
	seen := make(map[int64]struct{}, nLocal+16)
	for _, cid := range s.contentIDs {
		seen[cid] = struct{}{}
	}
	var ghostPos, ghostVel, ghostMass, ghostHeat []float32
	for sideIdx, ghost := range s.contactBufs.ghosts {
		if ghost == nil || ghost.N == 0 {
			continue
		}
		for i := range ghost.N {
			cid := ghost.ContentIDs[i]
			if _, dup := seen[cid]; dup {
				continue
			}
			seen[cid] = struct{}{}
			var xLoc float32
			if cHalo == 0 {
				xLoc = s.wrapFloat32(ghost.Pos[3*i], lx)
			} else if sideIdx == 0 {
				dist := s.wrapFloat32(x0-ghost.Pos[3*i], lx)
				xLoc = float32(cHalo)*dx - dist
			} else {
				dist := s.wrapFloat32(ghost.Pos[3*i]-x1, lx)
				xLoc = float32(cHalo+s.cfg.NXLocal())*dx + dist
			}
			if xLoc < 0 || xLoc >= float32(nxPad)*dx {
				continue
			}
			ghostPos = append(ghostPos, xLoc, ghost.Pos[3*i+1], ghost.Pos[3*i+2])
			ghostVel = append(ghostVel, ghost.Vel[3*i], ghost.Vel[3*i+1], ghost.Vel[3*i+2])
			ghostMass = append(ghostMass, ghost.Mass[i])
			ghostHeat = append(ghostHeat, ghost.Heat[i])
		}
	}
	nGhost := len(ghostMass)
	nTot := nLocal + nGhost
	if nTot == 0 {
		return ContactSummary{Enabled: true, LimitedDT: s.physics.MaxStep}, nil
	}
	s.ensureContactScratch(nTot)
	posSlice := s.contactBufs.pos.Float32Slice()
	velSlice := s.contactBufs.vel.Float32Slice()
	massSlice := s.contactBufs.mass.Float32Slice()
	heatSlice := s.contactBufs.heat.Float32Slice()

	if nLocal > 0 {
		posG := s.pos.Float32Slice()
		haloShift := float32(cHalo) * dx
		for i := range nLocal {
			xLoc := haloShift + s.wrapFloat32(posG[3*i]-x0, lx)
			if cHalo == 0 {
				xLoc = s.wrapFloat32(posG[3*i], lx)
			}
			posSlice[3*i+0] = xLoc
			posSlice[3*i+1] = posG[3*i+1]
			posSlice[3*i+2] = posG[3*i+2]
		}
		copy(velSlice[:3*nLocal], s.vel.Float32Slice()[:3*nLocal])
		copy(massSlice[:nLocal], s.mass.Float32Slice()[:nLocal])
		copy(heatSlice[:nLocal], s.heat.Float32Slice()[:nLocal])
	}
	if nGhost > 0 {
		copy(posSlice[3*nLocal:3*nTot], ghostPos)
		copy(velSlice[3*nLocal:3*nTot], ghostVel)
		copy(massSlice[nLocal:nTot], ghostMass)
		copy(heatSlice[nLocal:nTot], ghostHeat)
	}

	hp := s.globalHydroParams(dt)
	hp.NX = uint32(nxPad)
	hp.N = uint32(nxPad * s.cfg.GlobalY * s.cfg.GlobalZ)
	cp := contactParameters{
		N: uint32(nTot), DT: dt, Radius: float32(c.Radius), Young: float32(c.YoungModulus),
		Poisson: float32(c.PoissonRatio), Relaxation: float32(c.RelaxationTime),
		Conductivity: float32(c.Conductivity), CV: float32(c.CV),
		X: float32(nxPad) * dx, Y: float32(d.DomainY), Z: float32(d.DomainZ),
	}
	if err := s.engine.ContactHash(
		s.contactBufs.pos, s.contactBufs.vel, s.contactBufs.mass, s.contactBufs.heat,
		s.contactBufs.velOut, s.contactBufs.qOut, s.contactBufs.report, s.contactBufs.status,
		hp, cp, ratesOnly,
	); err != nil {
		return ContactSummary{}, err
	}

	s.engine.Synchronize()
	report := s.contactBufs.report.Float32Slice()
	out := ContactSummary{Enabled: true, LimitedDT: s.physics.MaxStep}
	if ratesOnly {
		for i := range nLocal {
			stiff, thermal := float64(report[7*i+6]), float64(report[7*i+5])
			if stiff > 0 {
				out.LimitedDT = math.Min(out.LimitedDT, 0.2/stiff)
			}
			if thermal > 0 {
				out.LimitedDT = math.Min(out.LimitedDT, 0.5/thermal)
			}
			out.ElasticEnergy += float64(report[7*i+4])
		}
		return out, nil
	}

	m := s.mass.Float32Slice()
	q := s.heat.Float32Slice()
	v := s.vel.Float32Slice()
	qo := s.contactBufs.qOut.Float32Slice()
	vo := s.contactBufs.velOut.Float32Slice()
	for i := range nLocal {
		deltaQ := float64(qo[i]) - float64(q[i])
		var kinetic float64
		for a := range 3 {
			j := 3*i + a
			kinetic += 0.5 * float64(m[i]) * (float64(vo[j]) - float64(v[j])) * (float64(vo[j]) + float64(v[j]))
		}
		if err := s.materialWork(i, kinetic+deltaQ); err != nil {
			return ContactSummary{}, err
		}
		s.health.Sources.ContactToHeat += deltaQ
		s.health.Sources.ContactMaterialWork += kinetic + deltaQ
		out.ContactToHeat += deltaQ
		out.ContactMaterialWork += kinetic + deltaQ
		out.ElasticEnergy += float64(report[7*i+4])
	}
	if nLocal > 0 {
		copy(v[:3*nLocal], vo[:3*nLocal])
		copy(q[:nLocal], qo[:nLocal])
	}
	s.health.Contact.ElasticEnergy = out.ElasticEnergy
	s.health.Contact.Kicks++
	s.stability.invalidate()
	s.checkpoints.invalidate()
	return out, nil
}

/* --- Planck, Coherence, Spatial Projection, Pilot Wave --- */

func (s *Slab) PlanckExchange(dt float32) (PlanckSummary, error) {
	if s.particles == 0 {
		return PlanckSummary{}, nil
	}
	s.engine.Synchronize()
	q, e, w, m, a := s.heat.Float32Slice(), s.oscEnergy.Float32Slice(), s.omega.Float32Slice(), s.mass.Float32Slice(), s.amp.Float32Slice()
	var sum PlanckSummary
	for i := range s.particles {
		q1, e1, residual, err := PlanckTransfer(
			float64(q[i]), float64(e[i]), float64(m[i]), float64(w[i]),
			s.domain.CV, s.domain.KThermal, 0.5*s.domain.GridSpacing(), float64(dt), s.physics.Units,
		)
		if err != nil {
			return PlanckSummary{}, &CoupledStepError{"Planck exchange", i, false, err.Error()}
		}
		dE := float64(e1) - float64(e[i])
		s.health.Sources.PlanckToOscillator += dE
		s.health.Sources.PlanckRoundoff += residual
		sum.ToOscillator += dE
		sum.Roundoff += residual
		if err := s.materialWork(i, float64(q1)-float64(q[i])); err != nil {
			return PlanckSummary{}, err
		}
		q[i] = q1
		e[i] = e1
		a[i] = float32(math.Sqrt(float64(e1)))
	}
	s.stability.invalidate()
	s.checkpoints.invalidate()
	return sum, nil
}

func (s *Slab) ThermalBathSums() (tempSum, massSum float64, err error) {
	if s.particles == 0 {
		return 0, 0, nil
	}
	s.engine.Synchronize()
	q, m := s.heat.Float32Slice(), s.mass.Float32Slice()
	for i := range s.particles {
		if !isPositiveFinite(float64(m[i])) || !finite(float64(q[i])) || q[i] < 0 {
			return 0, 0, fmt.Errorf("invalid thermal coherence sample %d", i)
		}
		tempSum += float64(q[i]) / (float64(m[i]) * s.domain.CV)
		massSum += float64(m[i])
	}
	return tempSum, massSum, nil
}

func (s *Slab) SetSigmaDiagnostics(raw, used float64, uniform bool) {
	s.health.SpatialSigmaRaw = raw
	s.health.SpatialSigmaUsed = used
	s.health.SigmaUnderResolved = raw > 0 && raw < s.domain.GridSpacing()
	s.health.SigmaUniformLimit = uniform
}

func (s *Slab) TopAnchorCandidates() []AnchorCandidate { return s.wave.topCandidates(s) }
func (s *Slab) CoherenceAccumulate(dt float32, globalSigma float64, anchors GlobalAnchors) (CoherenceAccumResult, error) {
	return s.wave.accumulate(s, dt, globalSigma, anchors)
}
func (s *Slab) CoherenceGPEAndReciprocal(dt float32, globalWords []uint32, globalSigma float64, anchors GlobalAnchors, rngSeed uint32) (CoherenceGPEResult, error) {
	return s.wave.gpeAndReciprocal(s, dt, globalWords, globalSigma, anchors, rngSeed)
}
func (s *Slab) CoherenceCommit(dt float32, globalPot, globalReaction []float32, globalSigma float64, anchors GlobalAnchors, isPrimary bool) error {
	return s.wave.commit(s, dt, globalPot, globalReaction, globalSigma, anchors, isPrimary)
}

func (s *Slab) ProjectSpatialWave(globalParticles int, globalSigma float64, anchors GlobalAnchors) error {
	if globalParticles == 0 {
		s.psiRe.Zero()
		s.psiIm.Zero()
		return nil
	}
	s.engine.Synchronize()
	if s.waveProjectionReady {
		copy(s.psiStartRe.UInt32Slice(), s.psiRe.UInt32Slice())
		copy(s.psiStartIm.UInt32Slice(), s.psiIm.UInt32Slice())
	}
	s.psiRe.Zero()
	s.psiIm.Zero()

	modes := int(s.domain.MaxModes)
	s.wave.prepareAnchors(0, modes, anchors)
	if err := s.engine.ProjectModesSlab(
		s.psiModeReal, s.psiModeImag, s.wave.projPos, s.wave.projWeight, s.psiRe, s.psiIm,
		modeAnchors, modes, s.cfg.XBegin, s.cfg.NXLocal(), s.cfg.GlobalX, s.cfg.GlobalY, s.cfg.GlobalZ,
		s.cfg.Halo, float32(s.domain.GridSpacing()), float32(globalSigma),
	); err != nil {
		return err
	}
	s.engine.Synchronize()
	if !s.waveProjectionReady {
		copy(s.psiStartRe.UInt32Slice(), s.psiRe.UInt32Slice())
		copy(s.psiStartIm.UInt32Slice(), s.psiIm.UInt32Slice())
		s.waveProjectionReady = true
	}
	s.checkpoints.invalidate()
	return nil
}

func (s *Slab) GatherPilotWave(dt float32) (PilotSummary, error) {
	n := s.particles
	if n == 0 {
		return PilotSummary{}, nil
	}
	s.allocateLocalPos(n)
	s.mapLocalPos(s.pos.Float32Slice()[:3*n], s.posLocal.Float32Slice()[:3*n], n)
	if err := s.engine.PilotCheckedTime(
		s.posLocal, s.mass, s.pilotPrevious,
		s.psiStartRe, s.psiStartIm, s.psiRe, s.psiIm,
		s.posOut, s.velOut, s.pilotReport, s.particleStatus,
		n, s.paddedHydroParams(dt),
		float32(s.physics.Units.Hbar), float32(s.physics.PilotTolerance), float32(s.physics.ParticleCells),
	); err != nil {
		return PilotSummary{}, err
	}
	s.engine.Synchronize()

	x := s.pos.Float32Slice()
	v := s.vel.Float32Slice()
	guide := s.velOut.Float32Slice()
	old := s.pilotPrevious.Float32Slice()
	m := s.mass.Float32Slice()
	report := s.pilotReport.Float32Slice()

	if cap(s.pilotDensity) < n {
		s.pilotDensity = make([]float64, n)
	} else {
		s.pilotDensity = s.pilotDensity[:n]
	}
	var sum PilotSummary
	for i := range n {
		var work, speed2 float64
		for a := range 3 {
			j := 3*i + a
			before := float64(v[j])
			next := float32(before + float64(guide[j]) - float64(old[j]))
			if !finite(float64(next)) {
				return PilotSummary{}, &CoupledStepError{"pilot velocity", i, true, "nonfinite candidate"}
			}
			work += 0.5 * float64(m[i]) * (float64(next) - before) * (float64(next) + before)
			v[j] = next
			old[j] = guide[j]
			speed2 += float64(guide[j]) * float64(guide[j])
		}
		if err := s.materialWork(i, work); err != nil {
			return PilotSummary{}, err
		}
		s.health.Sources.PilotWork += work
		sum.PilotWork += work
		dVal, eVal, cells := float64(report[4*i]), float64(report[4*i+1]), float64(report[4*i+2])
		s.pilotDensity[i] = dVal
		sum.MaxErr = math.Max(sum.MaxErr, eVal)
		sum.Speed2Sum += speed2
		sum.MaxSpeed = math.Max(sum.MaxSpeed, math.Sqrt(speed2))
		sum.Disp2Sum += cells * cells
		sum.MaxDisp = math.Max(sum.MaxDisp, cells)
	}
	sum.Densities = append([]float64(nil), s.pilotDensity[:n]...)
	s.mapGlobalPos(s.posOut.Float32Slice()[:3*n], x[:3*n], n)
	s.stability.invalidate()
	s.checkpoints.invalidate()
	return sum, nil
}

func (s *Slab) ApplyPilotHealth(global PilotHealth) {
	s.health.Pilot = global
}

func (s *Slab) MeasureHealthAndObserve() (SlabHealthSummary, error) {
	s.health.Implementation = PhysicsImplementation{
		ConservativeRemap: true, ReciprocalSpectralForce: true,
		NodeCheckedSpaceTimeGuidance: true, ProjectedSpatialWave: true, ExternalFieldDrive: true,
	}
	s.engine.Synchronize()
	if err := s.ValidateInputs(); err != nil {
		return SlabHealthSummary{}, err
	}

	d := s.domain
	dx := d.GridSpacing()
	vol := dx * dx * dx
	gxPad := s.cfg.NXPad()
	gy := s.cfg.GlobalY
	gz := s.cfg.GlobalZ
	rho, mom, thermal, u := s.rho.Float32Slice(), s.mom.Float32Slice(), s.energy.Float32Slice(), s.hydro.Float32Slice()
	etaPressure := float32(s.physics.EtaPressure)
	psiRe, psiIm := s.psiRe.Float32Slice(), s.psiIm.Float32Slice()

	out := SlabHealthSummary{
		Particles:      s.particles,
		InteriorCells:  s.cfg.InteriorCells(),
		MinDensity:     math.MaxFloat64,
		MinPressure:    math.MaxFloat64,
		MinTemperature: math.MaxFloat64,
	}
	gamma := d.Gamma

	for x := s.cfg.Halo; x < s.cfg.Halo+s.cfg.NXLocal(); x++ {
		xp := (x + 1) % gxPad
		xm := (x - 1 + gxPad) % gxPad
		for y := range gy {
			yp := (y + 1) % gy
			ym := (y - 1 + gy) % gy
			for z := range gz {
				zp := (z + 1) % gz
				zm := (z - 1 + gz) % gz

				j := x + gxPad*(y+gy*z)
				i := z + gz*(y+gy*x)

				if !finite(float64(psiRe[i])) || !finite(float64(psiIm[i])) {
					return SlabHealthSummary{}, &CoupledStepError{"spatial projection", i, true, "nonfinite wave"}
				}
				out.ProjectedNorm += vol * (float64(psiRe[i])*float64(psiRe[i]) + float64(psiIm[i])*float64(psiIm[i]))

				r32 := rho[j]
				if r32 == 0 {
					for c := range 6 {
						if u[6*i+c] != 0 {
							return SlabHealthSummary{}, &CoupledStepError{"gas health", i, false, "invalid vacuum state"}
						}
					}
					out.MinDensity = 0
					out.MinPressure = 0
					out.MinTemperature = 0
				} else {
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
						return SlabHealthSummary{}, &CoupledStepError{"gas health", i, false, "nonfinite gas state"}
					}
					out.GasMass += r * vol
					out.GasInternal += e * vol
					out.GasKinetic += k * vol
					out.GasTotal += et * vol
					p := (gamma - 1) * e
					t := e / (r * d.CV)
					sound := math.Sqrt(gamma * p / r)
					if !finite(p) || !finite(t) || !finite(sound) {
						return SlabHealthSummary{}, &CoupledStepError{"gas health", i, false, "nonfinite gas thermodynamics"}
					}
					out.MinDensity = math.Min(out.MinDensity, r)
					out.MinPressure = math.Min(out.MinPressure, p)
					out.MinTemperature = math.Min(out.MinTemperature, t)
					out.MaxSpeed = math.Max(out.MaxSpeed, speed)
					out.MaxSound = math.Max(out.MaxSound, sound)
					if sound > 0 {
						out.MaxMach = math.Max(out.MaxMach, speed/sound)
					}
					if sound <= 0 && speed > 0 {
						out.ColdMovingCells++
					}
					diff := math.Abs(float64(disagreement32)) / math.Max(math.Abs(et), math.SmallestNonzeroFloat32)
					out.DisagreementSum += diff
					out.DisagreementMax = math.Max(out.DisagreementMax, diff)
					if diff > s.physics.EtaPressure {
						out.DisagreementCount++
					}
					if !(ec32 > etaPressure*et32) {
						out.AuxCount++
					}

					var grad [3][3]float64
					c := [3]int{x, y, z}
					dims := [3]int{gxPad, gy, gz}
					for a := range 3 {
						left, right := c, c
						left[a] = wrapIndex(c[a]-1, dims[a])
						right[a] = wrapIndex(c[a]+1, dims[a])
						li := left[0] + gxPad*(left[1]+gy*left[2])
						ri := right[0] + gxPad*(right[1]+gy*right[2])
						rLeft, rRight := float64(rho[li]), float64(rho[ri])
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
					wx, wy, wz := grad[2][1]-grad[1][2], grad[0][2]-grad[2][0], grad[1][0]-grad[0][1]
					vort := math.Sqrt(wx*wx + wy*wy + wz*wz)
					out.Vorticity2Sum += vort * vort
					out.VorticityMax = math.Max(out.VorticityMax, vort)
					div := grad[0][0] + grad[1][1] + grad[2][2]
					maxAxis := 0.0
					for a := range 3 {
						maxAxis = math.Max(maxAxis, math.Abs(float64(mom[3*j+a]))/r)
					}
					muEff := math.Min(d.Mu, r*(maxAxis+sound)*dx)
					var strain2, power float64
					for a := range 3 {
						out.GasMomentum[a] += float64(mom[3*j+a]) * vol
						for b := range 3 {
							strain := 0.5 * (grad[a][b] + grad[b][a])
							strain2 += strain * strain
							dev := strain
							if a == b {
								dev -= div / 3
							}
							power += 2 * muEff * dev * dev
						}
					}
					out.Strain2Sum += strain2
					out.StrainMax = math.Max(out.StrainMax, math.Sqrt(strain2))
					out.ViscousPower += power * vol
				}

				// Observation quantities (matches workspace.observe).
				cXP, cXM := xp+gxPad*(y+gy*z), xm+gxPad*(y+gy*z)
				cYP, cYM := x+gxPad*(yp+gy*z), x+gxPad*(ym+gy*z)
				cZP, cZM := x+gxPad*(y+gy*zp), x+gxPad*(y+gy*zm)
				if r32 == 0 && rho[cXP] == 0 && rho[cXM] == 0 && rho[cYP] == 0 && rho[cYM] == 0 && rho[cZP] == 0 && rho[cZM] == 0 &&
					thermal[cXP] == 0 && thermal[cXM] == 0 && thermal[cYP] == 0 && thermal[cYM] == 0 && thermal[cZP] == 0 && thermal[cZM] == 0 {
					continue
				}
				if r32 != 0 {
					ux, uy, uz := float64(mom[3*j])/float64(r32), float64(mom[3*j+1])/float64(r32), float64(mom[3*j+2])/float64(r32)
					out.Speed2Sum += ux*ux + uy*uy + uz*uz
				}
				dudx := (cellVelocity(rho, mom, xp, y, z, gxPad, gy, 0) - cellVelocity(rho, mom, xm, y, z, gxPad, gy, 0)) / (2 * dx)
				dvdy := (cellVelocity(rho, mom, x, yp, z, gxPad, gy, 1) - cellVelocity(rho, mom, x, ym, z, gxPad, gy, 1)) / (2 * dx)
				dwdz := (cellVelocity(rho, mom, x, y, zp, gxPad, gy, 2) - cellVelocity(rho, mom, x, y, zm, gxPad, gy, 2)) / (2 * dx)
				out.DivAbsSum += math.Abs(dudx + dvdy + dwdz)
				px := cellPressure(thermal, xp, y, z, gxPad, gy, gamma) - cellPressure(thermal, xm, y, z, gxPad, gy, gamma)
				py := cellPressure(thermal, x, yp, z, gxPad, gy, gamma) - cellPressure(thermal, x, ym, z, gxPad, gy, gamma)
				pz := cellPressure(thermal, x, y, zp, gxPad, gy, gamma) - cellPressure(thermal, x, y, zm, gxPad, gy, gamma)
				out.Press2Sum += (px*px + py*py + pz*pz) / (4 * dx * dx)
				out.StrainObsSum += dudx*dudx + dvdy*dvdy + dwdz*dwdz
			}
		}
	}

	_, out.ParticleThermal, out.ParticleOsc, out.ParticleKinetic, _ = s.ParticleTotals()
	out.ParticleMaterialTotal = s.MaterialTotal()
	out.ParticleEnergyDisagreement = out.ParticleMaterialTotal - out.ParticleThermal - out.ParticleKinetic
	s.health.ParticleThermal = out.ParticleThermal
	s.health.ParticleOscillator = out.ParticleOsc
	s.health.ParticleKinetic = out.ParticleKinetic
	s.health.ParticleMaterialTotal = out.ParticleMaterialTotal
	s.health.ParticleEnergyDisagreement = out.ParticleEnergyDisagreement

	for head := range spectralHeads {
		hr := s.psiRealHeads[head].Float32Slice()
		hi := s.psiImagHeads[head].Float32Slice()
		for mode, v := range hr {
			out.CoherenceMag2Sum += float64(v)*float64(v) + float64(hi[mode])*float64(hi[mode])
		}
	}
	if s.particles > 0 {
		pv := s.phase.Float32Slice()[:s.particles]
		for _, v := range pv {
			out.CosSum += math.Cos(float64(v))
			out.SinSum += math.Sin(float64(v))
		}
	}
	out.Health = s.health
	return out, nil
}

/*
PackInterior exports this slab's interior field slices in X-slab local
display-compatible arrays (`nxLocal * GlobalY * GlobalZ`).
*/
func (s *Slab) PackInterior() (momRho, e, wRe, wIm []float32) {
	s.engine.Synchronize()
	gxPad := s.cfg.NXPad()
	nxLoc := s.cfg.NXLocal()
	gy := s.cfg.GlobalY
	gz := s.cfg.GlobalZ
	nInt := s.cfg.InteriorCells()

	momRho = make([]float32, 4*nInt)
	e = make([]float32, nInt)
	wRe = make([]float32, nInt)
	wIm = make([]float32, nInt)

	rho := s.rho.Float32Slice()
	mom := s.mom.Float32Slice()
	en := s.energy.Float32Slice()
	pr := s.psiRe.Float32Slice()
	pi := s.psiIm.Float32Slice()

	for lx := range nxLoc {
		px := s.cfg.Halo + lx
		for y := range gy {
			for z := range gz {
				dst := lx + nxLoc*(y+gy*z)
				j := px + gxPad*(y+gy*z)
				i := z + gz*(y+gy*px)
				momRho[4*dst+0] = mom[3*j+0]
				momRho[4*dst+1] = mom[3*j+1]
				momRho[4*dst+2] = mom[3*j+2]
				momRho[4*dst+3] = rho[j]
				e[dst] = en[j]
				wRe[dst] = pr[i]
				wIm[dst] = pi[i]
			}
		}
	}
	return momRho, e, wRe, wIm
}

/* SpectralModes returns the synchronized ω-lattice mode spectrum on this slab. */
func (s *Slab) SpectralModes() (omega, real, imag, linewidth []float32) {
	s.engine.Synchronize()
	modes := int(s.domain.MaxModes)
	omega = make([]float32, modes)
	real = make([]float32, modes)
	imag = make([]float32, modes)
	linewidth = make([]float32, modes)
	copy(omega, s.omegaLattice.Float32Slice())
	copy(real, s.psiModeReal.Float32Slice())
	copy(imag, s.psiModeImag.Float32Slice())
	copy(linewidth, s.gateWidth.Float32Slice())
	return omega, real, imag, linewidth
}

/* FinalizeStep completes slab post-step bookkeeping at the end of an accepted macro interval. */
func (s *Slab) FinalizeStep(acceptedDT float64, h IntegratorHealth, balanceResidual float64, isPrimary bool) error {
	limits := s.health.Integrator
	h.HyperbolicDT = limits.HyperbolicDT
	h.ViscousDT = limits.ViscousDT
	h.ThermalDT = limits.ThermalDT
	h.ParticleDT = limits.ParticleDT
	h.PhaseDT = limits.PhaseDT
	h.CombinedDT = limits.CombinedDT
	h.ContactDT = limits.ContactDT
	s.physicalTime += acceptedDT
	h.Time = s.physicalTime
	s.health.Integrator = h
	if isPrimary {
		s.health.Sources.ParticleBalanceResidual = balanceResidual
	}
	if !s.health.IsFinite() {
		return errnie.Error(errnie.Err(errnie.Internal, "nonfinite distributed physical health", nil))
	}
	return nil
}
