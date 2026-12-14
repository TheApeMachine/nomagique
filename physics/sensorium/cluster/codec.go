package cluster

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"

	capnp "capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	"github.com/theapemachine/nomagique/physics/sensorium"
	"github.com/theapemachine/nomagique/physics/sensorium/cluster/proto"
)

const largeReadLimit = uint64(1) << 30

/*
WireCodec encodes/decodes bulk physics slices, domain state, and RPC types to
and from Cap'n Proto messages with large-grid message limits.
*/
type WireCodec struct{}

type largeStreamCodec struct {
	dec *capnp.Decoder
	enc *capnp.Encoder
	cls io.Closer
}

func (l *largeStreamCodec) Encode(m *capnp.Message) error {
	return l.enc.Encode(m)
}

func (l *largeStreamCodec) Decode() (*capnp.Message, error) {
	m, err := l.dec.Decode()
	if m != nil {
		m.ResetReadLimit(largeReadLimit)
	}
	return m, err
}

func (l *largeStreamCodec) Close() error {
	return l.cls.Close()
}

/*
NewTransport wraps a network connection with a Cap'n Proto stream transport
capable of carrying large 3D grid slabs and FFT pencils.
*/
func (c WireCodec) NewTransport(rwc io.ReadWriteCloser) rpc.Transport {
	dec := capnp.NewDecoder(rwc)
	dec.MaxMessageSize = largeReadLimit
	return rpc.NewTransport(&largeStreamCodec{
		dec: dec,
		enc: capnp.NewEncoder(rwc),
		cls: rwc,
	})
}

func (c WireCodec) Float32sToBytes(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	out := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(out[4*i:4*i+4], math.Float32bits(x))
	}
	return out
}

func (c WireCodec) BytesToFloat32s(b []byte) []float32 {
	if len(b) == 0 {
		return nil
	}
	n := len(b) / 4
	out := make([]float32, n)
	for i := range n {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i : 4*i+4]))
	}
	return out
}

func (c WireCodec) Float64sToBytes(v []float64) []byte {
	if len(v) == 0 {
		return nil
	}
	out := make([]byte, len(v)*8)
	for i, x := range v {
		binary.LittleEndian.PutUint64(out[8*i:8*i+8], math.Float64bits(x))
	}
	return out
}

func (c WireCodec) BytesToFloat64s(b []byte) []float64 {
	if len(b) == 0 {
		return nil
	}
	n := len(b) / 8
	out := make([]float64, n)
	for i := range n {
		out[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[8*i : 8*i+8]))
	}
	return out
}

func (c WireCodec) Uint32sToBytes(v []uint32) []byte {
	if len(v) == 0 {
		return nil
	}
	out := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(out[4*i:4*i+4], x)
	}
	return out
}

func (c WireCodec) BytesToUint32s(b []byte) []uint32 {
	if len(b) == 0 {
		return nil
	}
	n := len(b) / 4
	out := make([]uint32, n)
	for i := range n {
		out[i] = binary.LittleEndian.Uint32(b[4*i : 4*i+4])
	}
	return out
}

func (c WireCodec) Int32sToBytes(v []int32) []byte {
	if len(v) == 0 {
		return nil
	}
	out := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(out[4*i:4*i+4], uint32(x))
	}
	return out
}

func (c WireCodec) BytesToInt32s(b []byte) []int32 {
	if len(b) == 0 {
		return nil
	}
	n := len(b) / 4
	out := make([]int32, n)
	for i := range n {
		out[i] = int32(binary.LittleEndian.Uint32(b[4*i : 4*i+4]))
	}
	return out
}

func (c WireCodec) Int64sToBytes(v []int64) []byte {
	if len(v) == 0 {
		return nil
	}
	out := make([]byte, len(v)*8)
	for i, x := range v {
		binary.LittleEndian.PutUint64(out[8*i:8*i+8], uint64(x))
	}
	return out
}

func (c WireCodec) BytesToInt64s(b []byte) []int64 {
	if len(b) == 0 {
		return nil
	}
	n := len(b) / 8
	out := make([]int64, n)
	for i := range n {
		out[i] = int64(binary.LittleEndian.Uint64(b[8*i : 8*i+8]))
	}
	return out
}

func (c WireCodec) BoolsToBytes(v []bool) []byte {
	if len(v) == 0 {
		return nil
	}
	out := make([]byte, len(v))
	for i, b := range v {
		if b {
			out[i] = 1
		}
	}
	return out
}

func (c WireCodec) BytesToBools(b []byte, n int) []bool {
	if n <= 0 {
		return nil
	}
	out := make([]bool, n)
	limit := min(n, len(b))
	for i := range limit {
		out[i] = b[i] != 0
	}
	return out
}

func (c WireCodec) EncodeError(dst proto.StepError, err error) error {
	if err == nil {
		dst.SetHasError(false)
		return nil
	}
	dst.SetHasError(true)
	var coupled *sensorium.CoupledStepError
	if errors.As(err, &coupled) {
		if e := dst.SetOperator(coupled.Operator); e != nil {
			return e
		}
		dst.SetIndex(int32(coupled.Index))
		dst.SetRetry(coupled.Retry)
		if e := dst.SetDetail(coupled.Detail); e != nil {
			return e
		}
		return nil
	}
	return dst.SetPlainError(err.Error())
}

func (c WireCodec) DecodeError(src proto.StepError) error {
	if !src.HasError() {
		return nil
	}
	op, _ := src.Operator()
	if op != "" {
		detail, _ := src.Detail()
		return &sensorium.CoupledStepError{
			Operator: op,
			Index:    int(src.Index()),
			Retry:    src.Retry(),
			Detail:   detail,
		}
	}
	plain, _ := src.PlainError()
	if plain == "" {
		return errors.New("cluster: unknown worker error")
	}
	return errors.New(plain)
}

func (c WireCodec) EncodeSlabConfig(dst proto.SlabConfig, cfg sensorium.SlabConfig) {
	dst.SetDeviceID(int32(cfg.DeviceID))
	dst.SetRank(int32(cfg.Rank))
	dst.SetRanks(int32(cfg.Ranks))
	dst.SetGlobalX(int32(cfg.GlobalX))
	dst.SetGlobalY(int32(cfg.GlobalY))
	dst.SetGlobalZ(int32(cfg.GlobalZ))
	dst.SetXBegin(int32(cfg.XBegin))
	dst.SetXEnd(int32(cfg.XEnd))
	dst.SetYzBegin(int32(cfg.YZBegin))
	dst.SetYzEnd(int32(cfg.YZEnd))
	dst.SetHalo(int32(cfg.Halo))
}

func (c WireCodec) DecodeSlabConfig(src proto.SlabConfig) sensorium.SlabConfig {
	return sensorium.SlabConfig{
		DeviceID: int(src.DeviceID()),
		Rank:     int(src.Rank()),
		Ranks:    int(src.Ranks()),
		GlobalX:  int(src.GlobalX()),
		GlobalY:  int(src.GlobalY()),
		GlobalZ:  int(src.GlobalZ()),
		XBegin:   int(src.XBegin()),
		XEnd:     int(src.XEnd()),
		YZBegin:  int(src.YzBegin()),
		YZEnd:    int(src.YzEnd()),
		Halo:     int(src.Halo()),
	}
}

func (c WireCodec) EncodeControls(dst proto.PhysicsControls, p sensorium.PhysicsControls) error {
	contacts, err := dst.NewContacts()
	if err != nil {
		return err
	}
	contacts.SetEnabled(p.Contacts.Enabled)
	contacts.SetRadius(p.Contacts.Radius)
	contacts.SetYoungModulus(p.Contacts.YoungModulus)
	contacts.SetPoissonRatio(p.Contacts.PoissonRatio)
	contacts.SetRelaxationTime(p.Contacts.RelaxationTime)
	contacts.SetConductivity(p.Contacts.Conductivity)
	contacts.SetCv(p.Contacts.CV)

	dst.SetHbar(p.Units.Hbar)
	dst.SetBoltzmann(p.Units.Boltzmann)
	dst.SetCfl(p.CFL)
	dst.SetParticleCells(p.ParticleCells)
	dst.SetPhaseRadians(p.PhaseRadians)
	dst.SetEtaPressure(p.EtaPressure)
	dst.SetEtaSync(p.EtaSync)
	dst.SetMaxStep(p.MaxStep)
	dst.SetMaxSubsteps(int32(p.MaxSubsteps))
	dst.SetMaxRetries(int32(p.MaxRetries))
	dst.SetGravityG(p.GravityG)
	dst.SetRemapWidthCells(p.RemapWidthCells)
	dst.SetRemapTolerance(p.RemapTolerance)
	dst.SetRemapIterations(int32(p.RemapIterations))
	dst.SetPilotTolerance(p.PilotTolerance)
	return nil
}

func (c WireCodec) DecodeControls(src proto.PhysicsControls) sensorium.PhysicsControls {
	contacts, _ := src.Contacts()
	return sensorium.PhysicsControls{
		Contacts: sensorium.ContactMaterial{
			Enabled:        contacts.Enabled(),
			Radius:         contacts.Radius(),
			YoungModulus:   contacts.YoungModulus(),
			PoissonRatio:   contacts.PoissonRatio(),
			RelaxationTime: contacts.RelaxationTime(),
			Conductivity:   contacts.Conductivity(),
			CV:             contacts.Cv(),
		},
		Units: sensorium.ModelUnits{
			Hbar:      src.Hbar(),
			Boltzmann: src.Boltzmann(),
		},
		CFL:             src.Cfl(),
		ParticleCells:   src.ParticleCells(),
		PhaseRadians:    src.PhaseRadians(),
		EtaPressure:     src.EtaPressure(),
		EtaSync:         src.EtaSync(),
		MaxStep:         src.MaxStep(),
		MaxSubsteps:     int(src.MaxSubsteps()),
		MaxRetries:      int(src.MaxRetries()),
		GravityG:        src.GravityG(),
		RemapWidthCells: src.RemapWidthCells(),
		RemapTolerance:  src.RemapTolerance(),
		RemapIterations: int(src.RemapIterations()),
		PilotTolerance:  src.PilotTolerance(),
	}
}

func (c WireCodec) EncodeState(dst proto.ParticleState, st *sensorium.State) error {
	if st == nil || st.N == 0 {
		dst.SetN(0)
		return nil
	}
	dst.SetN(int32(st.N))
	for _, fn := range []func() error{
		func() error { return dst.SetBytes(c.Int64sToBytes(st.Bytes)) },
		func() error { return dst.SetSeqs(c.Int64sToBytes(st.Seqs)) },
		func() error { return dst.SetTokenIDs(c.Int64sToBytes(st.TokenIDs)) },
		func() error { return dst.SetContentIDs(c.Int64sToBytes(st.ContentIDs)) },
		func() error { return dst.SetPhase(c.Float32sToBytes(st.Phase)) },
		func() error { return dst.SetOmega(c.Float32sToBytes(st.Omega)) },
		func() error { return dst.SetEnergy(c.Float32sToBytes(st.Energy)) },
		func() error { return dst.SetMass(c.Float32sToBytes(st.Mass)) },
		func() error { return dst.SetHeat(c.Float32sToBytes(st.Heat)) },
		func() error { return dst.SetAmp(c.Float32sToBytes(st.Amp)) },
		func() error { return dst.SetPos(c.Float32sToBytes(st.Pos)) },
		func() error { return dst.SetVel(c.Float32sToBytes(st.Vel)) },
		func() error { return dst.SetClamped(c.BoolsToBytes(st.Clamped)) },
		func() error { return dst.SetDark(c.BoolsToBytes(st.Dark)) },
	} {
		if err := fn(); err != nil {
			return err
		}
	}
	if len(st.MaterialEnergy) == st.N {
		if err := dst.SetMaterialEnergy(c.Float32sToBytes(st.MaterialEnergy)); err != nil {
			return err
		}
	}
	if len(st.PilotVel) == 3*st.N {
		if err := dst.SetPilotVel(c.Float32sToBytes(st.PilotVel)); err != nil {
			return err
		}
	}
	if len(st.CoherencePosition) == 3*st.N {
		if err := dst.SetCoherencePosition(c.Float32sToBytes(st.CoherencePosition)); err != nil {
			return err
		}
	}
	if len(st.PhasePotential) == st.N {
		if err := dst.SetPhasePotential(c.Float32sToBytes(st.PhasePotential)); err != nil {
			return err
		}
	}
	return nil
}

func (c WireCodec) DecodeState(src proto.ParticleState) *sensorium.State {
	n := int(src.N())
	if n == 0 {
		return &sensorium.State{}
	}
	st := &sensorium.State{N: n}
	if b, _ := src.Bytes(); len(b) > 0 {
		st.Bytes = c.BytesToInt64s(b)
	} else {
		st.Bytes = make([]int64, n)
	}
	if b, _ := src.Seqs(); len(b) > 0 {
		st.Seqs = c.BytesToInt64s(b)
	} else {
		st.Seqs = make([]int64, n)
	}
	if b, _ := src.TokenIDs(); len(b) > 0 {
		st.TokenIDs = c.BytesToInt64s(b)
	} else {
		st.TokenIDs = make([]int64, n)
	}
	if b, _ := src.ContentIDs(); len(b) > 0 {
		st.ContentIDs = c.BytesToInt64s(b)
	} else {
		st.ContentIDs = make([]int64, n)
	}
	st.Phase = c.sizedFloat32s(src.Phase, n)
	st.Omega = c.sizedFloat32s(src.Omega, n)
	st.Energy = c.sizedFloat32s(src.Energy, n)
	st.Mass = c.sizedFloat32s(src.Mass, n)
	st.Heat = c.sizedFloat32s(src.Heat, n)
	st.Amp = c.sizedFloat32s(src.Amp, n)
	st.Pos = c.sizedFloat32s(src.Pos, 3*n)
	st.Vel = c.sizedFloat32s(src.Vel, 3*n)
	if src.HasMaterialEnergy() {
		st.MaterialEnergy = c.sizedFloat32s(src.MaterialEnergy, n)
	}
	if src.HasPilotVel() {
		st.PilotVel = c.sizedFloat32s(src.PilotVel, 3*n)
	}
	if src.HasCoherencePosition() {
		st.CoherencePosition = c.sizedFloat32s(src.CoherencePosition, 3*n)
	}
	if src.HasPhasePotential() {
		st.PhasePotential = c.sizedFloat32s(src.PhasePotential, n)
	}
	if b, _ := src.Clamped(); len(b) > 0 {
		st.Clamped = c.BytesToBools(b, n)
	} else {
		st.Clamped = make([]bool, n)
	}
	if b, _ := src.Dark(); len(b) > 0 {
		st.Dark = c.BytesToBools(b, n)
	} else {
		st.Dark = make([]bool, n)
	}
	return st
}

func (c WireCodec) sizedFloat32s(get func() ([]byte, error), count int) []float32 {
	b, _ := get()
	v := c.BytesToFloat32s(b)
	if len(v) == count {
		return v
	}
	out := make([]float32, count)
	copy(out, v)
	return out
}

func (c WireCodec) EncodeGlobalAnchors(dst proto.GlobalAnchors, a sensorium.GlobalAnchors) error {
	if err := dst.SetUniquePos(c.Float32sToBytes(a.UniquePos)); err != nil {
		return err
	}
	if err := dst.SetUniqueCohPos(c.Float32sToBytes(a.UniqueCohPos)); err != nil {
		return err
	}
	if err := dst.SetUniqueContentIDs(c.Int64sToBytes(a.UniqueContentIDs)); err != nil {
		return err
	}
	if err := dst.SetModeSlot(c.Int32sToBytes(a.ModeSlot)); err != nil {
		return err
	}
	return dst.SetModeWeight(c.Float32sToBytes(a.ModeWeight))
}

func (c WireCodec) DecodeGlobalAnchors(src proto.GlobalAnchors) sensorium.GlobalAnchors {
	up, _ := src.UniquePos()
	uc, _ := src.UniqueCohPos()
	ui, _ := src.UniqueContentIDs()
	ms, _ := src.ModeSlot()
	mw, _ := src.ModeWeight()
	return sensorium.GlobalAnchors{
		UniquePos:        c.BytesToFloat32s(up),
		UniqueCohPos:     c.BytesToFloat32s(uc),
		UniqueContentIDs: c.BytesToInt64s(ui),
		ModeSlot:         c.BytesToInt32s(ms),
		ModeWeight:       c.BytesToFloat32s(mw),
	}
}

func (c WireCodec) EncodeHealthSummary(dst proto.SlabHealthSummary, s sensorium.SlabHealthSummary) error {
	dst.SetParticles(int32(s.Particles))
	dst.SetInteriorCells(int32(s.InteriorCells))
	dst.SetGasMass(s.GasMass)
	dst.SetGasInternal(s.GasInternal)
	dst.SetGasKinetic(s.GasKinetic)
	dst.SetGasTotal(s.GasTotal)
	gm, err := dst.NewGasMomentum(3)
	if err != nil {
		return err
	}
	for a := range 3 {
		gm.Set(a, s.GasMomentum[a])
	}
	dst.SetMinDensity(s.MinDensity)
	dst.SetMinPressure(s.MinPressure)
	dst.SetMinTemperature(s.MinTemperature)
	dst.SetMaxSpeed(s.MaxSpeed)
	dst.SetMaxSound(s.MaxSound)
	dst.SetMaxMach(s.MaxMach)
	dst.SetVorticity2Sum(s.Vorticity2Sum)
	dst.SetVorticityMax(s.VorticityMax)
	dst.SetStrain2Sum(s.Strain2Sum)
	dst.SetStrainMax(s.StrainMax)
	dst.SetViscousPower(s.ViscousPower)
	dst.SetDisagreementSum(s.DisagreementSum)
	dst.SetDisagreementMax(s.DisagreementMax)
	dst.SetDisagreementCount(int32(s.DisagreementCount))
	dst.SetAuxCount(int32(s.AuxCount))
	dst.SetColdMovingCells(int32(s.ColdMovingCells))
	dst.SetParticleThermal(s.ParticleThermal)
	dst.SetParticleOsc(s.ParticleOsc)
	dst.SetParticleKinetic(s.ParticleKinetic)
	dst.SetParticleMaterialTotal(s.ParticleMaterialTotal)
	dst.SetParticleEnergyDisagreement(s.ParticleEnergyDisagreement)
	dst.SetProjectedNorm(s.ProjectedNorm)
	dst.SetDivAbsSum(s.DivAbsSum)
	dst.SetSpeed2Sum(s.Speed2Sum)
	dst.SetPress2Sum(s.Press2Sum)
	dst.SetStrainObsSum(s.StrainObsSum)
	dst.SetCoherenceMag2Sum(s.CoherenceMag2Sum)
	dst.SetCosSum(s.CosSum)
	dst.SetSinSum(s.SinSum)
	raw, err := json.Marshal(s.Health)
	if err != nil {
		return err
	}
	return dst.SetHealthJson(raw)
}

func (c WireCodec) DecodeHealthSummary(src proto.SlabHealthSummary) (sensorium.SlabHealthSummary, error) {
	var s sensorium.SlabHealthSummary
	s.Particles = int(src.Particles())
	s.InteriorCells = int(src.InteriorCells())
	s.GasMass = src.GasMass()
	s.GasInternal = src.GasInternal()
	s.GasKinetic = src.GasKinetic()
	s.GasTotal = src.GasTotal()
	if gm, err := src.GasMomentum(); err == nil && gm.Len() == 3 {
		for a := range 3 {
			s.GasMomentum[a] = gm.At(a)
		}
	}
	s.MinDensity = src.MinDensity()
	s.MinPressure = src.MinPressure()
	s.MinTemperature = src.MinTemperature()
	s.MaxSpeed = src.MaxSpeed()
	s.MaxSound = src.MaxSound()
	s.MaxMach = src.MaxMach()
	s.Vorticity2Sum = src.Vorticity2Sum()
	s.VorticityMax = src.VorticityMax()
	s.Strain2Sum = src.Strain2Sum()
	s.StrainMax = src.StrainMax()
	s.ViscousPower = src.ViscousPower()
	s.DisagreementSum = src.DisagreementSum()
	s.DisagreementMax = src.DisagreementMax()
	s.DisagreementCount = int(src.DisagreementCount())
	s.AuxCount = int(src.AuxCount())
	s.ColdMovingCells = int(src.ColdMovingCells())
	s.ParticleThermal = src.ParticleThermal()
	s.ParticleOsc = src.ParticleOsc()
	s.ParticleKinetic = src.ParticleKinetic()
	s.ParticleMaterialTotal = src.ParticleMaterialTotal()
	s.ParticleEnergyDisagreement = src.ParticleEnergyDisagreement()
	s.ProjectedNorm = src.ProjectedNorm()
	s.DivAbsSum = src.DivAbsSum()
	s.Speed2Sum = src.Speed2Sum()
	s.Press2Sum = src.Press2Sum()
	s.StrainObsSum = src.StrainObsSum()
	s.CoherenceMag2Sum = src.CoherenceMag2Sum()
	s.CosSum = src.CosSum()
	s.SinSum = src.SinSum()
	if raw, err := src.HealthJson(); err == nil && len(raw) > 0 {
		if jErr := json.Unmarshal(raw, &s.Health); jErr != nil {
			return s, jErr
		}
	}
	return s, nil
}
