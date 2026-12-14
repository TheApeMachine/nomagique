package cluster

import (
	"context"
	"fmt"
	"sync"

	"github.com/theapemachine/nomagique/physics/sensorium"
	"github.com/theapemachine/nomagique/physics/sensorium/cluster/proto"
)

/*
WorkerService exposes one GPU slab over Cap'n Proto RPC while delegating
adjacent X-halo and particle migration exchanges directly to PeerBus.
*/
type WorkerService struct {
	mu                sync.Mutex
	codec             WireCodec
	peer              *PeerBus
	slab              *sensorium.Slab
	ranks             int
	deviceOverride    int
	hasDeviceOverride bool
	closed            bool
	onClose           func(*WorkerService)
}

func (w *WorkerService) requireSlab() (*sensorium.Slab, int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil, 0, fmt.Errorf("cluster worker: service closed")
	}
	if w.slab == nil {
		return nil, 0, fmt.Errorf("cluster worker: slab not configured")
	}
	return w.slab, w.ranks, nil
}

func (w *WorkerService) writeStepErr(alloc func() (proto.StepError, error), err error) error {
	dst, aErr := alloc()
	if aErr != nil {
		return aErr
	}
	return w.codec.EncodeError(dst, err)
}

func (w *WorkerService) Configure(ctx context.Context, call proto.Worker_configure) error {
	args := call.Args()
	rawCfg, err := args.Config()
	if err != nil {
		return err
	}
	cfg := w.codec.DecodeSlabConfig(rawCfg)
	if w.hasDeviceOverride {
		cfg.DeviceID = w.deviceOverride
	}
	topo, err := args.Topology()
	if err != nil {
		return err
	}
	leftAddr, _ := topo.LeftAddr()
	rightAddr, _ := topo.RightAddr()

	slab, err := sensorium.NewSlab(cfg)
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}

	w.mu.Lock()
	if w.slab != nil {
		w.slab.Close()
	}
	w.slab = slab
	w.ranks = cfg.Ranks
	w.mu.Unlock()

	if w.peer != nil {
		if err := w.peer.Configure(ctx, cfg.Rank, cfg.Ranks, leftAddr, rightAddr); err != nil {
			res, aErr := call.AllocResults()
			if aErr != nil {
				return aErr
			}
			return w.writeStepErr(res.NewErr, err)
		}
	}

	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) SetPhysics(_ context.Context, call proto.Worker_setPhysics) error {
	ctrlProto, err := call.Args().Controls()
	if err != nil {
		return err
	}
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	ctrl := w.codec.DecodeControls(ctrlProto)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, slab.ConfigurePhysics(ctrl))
}

func (w *WorkerService) SetSpectralGeometry(_ context.Context, call proto.Worker_setSpectralGeometry) error {
	potRaw, err := call.Args().Potential()
	if err != nil {
		return err
	}
	metRaw, err := call.Args().MetricVolume()
	if err != nil {
		return err
	}
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	err = slab.SetSpectralGeometry(w.codec.BytesToFloat32s(potRaw), w.codec.BytesToFloat32s(metRaw))
	return w.writeStepErr(res.NewErr, err)
}

func (w *WorkerService) LoadParticles(_ context.Context, call proto.Worker_loadParticles) error {
	ps, err := call.Args().State()
	if err != nil {
		return err
	}
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	slab.LoadParticles(w.codec.DecodeState(ps))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) StoreParticles(_ context.Context, call proto.Worker_storeParticles) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	st := slab.StoreParticles()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	ps, err := res.NewState()
	if err != nil {
		return err
	}
	if err := w.codec.EncodeState(ps, st); err != nil {
		return w.writeStepErr(res.NewErr, err)
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) PackFields(_ context.Context, call proto.Worker_packFields) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	momRho, e, wRe, wIm := slab.PackInterior()
	omega, realPart, imagPart, linewidth := slab.SpectralModes()
	cfg := slab.Config()

	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	fields, err := res.NewFields()
	if err != nil {
		return err
	}
	fields.SetNxLocal(int32(cfg.NXLocal()))
	fields.SetNy(int32(cfg.GlobalY))
	fields.SetNz(int32(cfg.GlobalZ))
	fields.SetXBegin(int32(cfg.XBegin))
	for _, fn := range []func() error{
		func() error { return fields.SetMomRho(w.codec.Float32sToBytes(momRho)) },
		func() error { return fields.SetEnergy(w.codec.Float32sToBytes(e)) },
		func() error { return fields.SetWaveReal(w.codec.Float32sToBytes(wRe)) },
		func() error { return fields.SetWaveImag(w.codec.Float32sToBytes(wIm)) },
	} {
		if err := fn(); err != nil {
			return w.writeStepErr(res.NewErr, err)
		}
	}

	spec, err := res.NewSpectral()
	if err != nil {
		return err
	}
	for _, fn := range []func() error{
		func() error { return spec.SetOmega(w.codec.Float32sToBytes(omega)) },
		func() error { return spec.SetReal(w.codec.Float32sToBytes(realPart)) },
		func() error { return spec.SetImag(w.codec.Float32sToBytes(imagPart)) },
		func() error { return spec.SetLinewidth(w.codec.Float32sToBytes(linewidth)) },
	} {
		if err := fn(); err != nil {
			return w.writeStepErr(res.NewErr, err)
		}
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) Checkpoint(_ context.Context, call proto.Worker_checkpoint) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	slot := int(args.Slot())
	switch args.Op() {
	case proto.CheckpointOp_capture:
		slab.CaptureCheckpoint(slot)
	case proto.CheckpointOp_restore:
		slab.RestoreCheckpoint(slot)
	case proto.CheckpointOp_invalidate:
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) BeginMacroHealth(_ context.Context, call proto.Worker_beginMacroHealth) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	slab.BeginMacroHealth(args.PriorGravityField(), args.Exogenous())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) SetStepDeltaT(_ context.Context, call proto.Worker_setStepDeltaT) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	slab.SetStepDeltaT(args.Dt())
	slab.SetTime(args.PhysicalTime())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) ParticleTotals(_ context.Context, call proto.Worker_particleTotals) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		return err
	}
	mass, thermal, osc, kinetic, mom := slab.ParticleTotals()
	mat := slab.MaterialTotal()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetMass(mass)
	res.SetThermal(thermal)
	res.SetOsc(osc)
	res.SetKinetic(kinetic)
	res.SetMaterialTotal(mat)
	pm, err := res.NewMomentum(3)
	if err != nil {
		return err
	}
	for a := range 3 {
		pm.Set(a, mom[a])
	}
	return nil
}

func (w *WorkerService) DepositMaterial(_ context.Context, call proto.Worker_depositMaterial) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	sum, depErr := slab.DepositMaterial()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	ds, err := res.NewSummary()
	if err != nil {
		return err
	}
	ds.SetDepositedEnergy(sum.DepositedEnergy)
	ds.SetMaterialTotal(sum.MaterialTotal)
	return w.writeStepErr(res.NewErr, depErr)
}

func (w *WorkerService) FinalizeDepositResidual(_ context.Context, call proto.Worker_finalizeDepositResidual) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	finErr := slab.FinalizeDepositResidual(args.GlobalDeposited(), args.GlobalMaterial(), args.IsPrimary())
	interior := slab.InteriorHydroEnergy()
	var stab sensorium.StabilitySummary
	if finErr == nil {
		stab, finErr = slab.LocalStability()
	}

	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetDepositedInterior(interior)
	ss, err := res.NewSummary()
	if err != nil {
		return err
	}
	ss.SetMaxRate(stab.MaxRate)
	ss.SetHyperbolicRate(stab.HyperbolicRate)
	ss.SetViscousRate(stab.ViscousRate)
	ss.SetThermalRate(stab.ThermalRate)
	ss.SetMaxSpeed(stab.MaxSpeed)
	ss.SetMaxPhaseRate(stab.MaxPhaseRate)
	ss.SetContactDT(stab.ContactDT)
	ss.SetContactElastic(stab.ContactElastic)
	return w.writeStepErr(res.NewErr, finErr)
}

func (w *WorkerService) ApplyStabilityLimits(_ context.Context, call proto.Worker_applyStabilityLimits) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	gs, err := call.Args().Global()
	if err != nil {
		return err
	}
	stab := sensorium.StabilitySummary{
		MaxRate:        gs.MaxRate(),
		HyperbolicRate: gs.HyperbolicRate(),
		ViscousRate:    gs.ViscousRate(),
		ThermalRate:    gs.ThermalRate(),
		MaxSpeed:       gs.MaxSpeed(),
		MaxPhaseRate:   gs.MaxPhaseRate(),
		ContactDT:      gs.ContactDT(),
		ContactElastic: gs.ContactElastic(),
	}
	bound := slab.ApplyStabilityLimits(stab)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetBound(bound)
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) ExchangeHalo(ctx context.Context, call proto.Worker_exchangeHalo) error {
	slab, ranks, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	kind := args.Kind()
	tag := args.Tag()
	var exErr error
	var interior float64

	switch kind {
	case proto.HaloKind_depositRightGhost:
		if ranks > 1 {
			rightGhost := slab.DepositRightGhost()
			leftPlane, pErr := w.peer.ExchangeDepositRight(ctx, tag, rightGhost)
			if pErr != nil {
				exErr = pErr
			} else {
				slab.AddLeftDepositGhost(leftPlane)
				slab.ClearHydroGhosts()
			}
		} else {
			slab.ClearHydroGhosts()
		}
		if exErr == nil {
			interior = slab.InteriorHydroEnergy()
		}
	case proto.HaloKind_hydro, proto.HaloKind_hydroWork1, proto.HaloKind_fluxBase:
		bufKind := 0
		if kind == proto.HaloKind_hydroWork1 {
			bufKind = 1
		} else if kind == proto.HaloKind_fluxBase {
			bufKind = 2
		}
		if ranks > 1 {
			lb := slab.HydroBoundary(bufKind, 0)
			rb := slab.HydroBoundary(bufKind, 1)
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lb, rb)
			if pErr != nil {
				exErr = pErr
			} else {
				slab.ApplyHydroHalo(bufKind, 0, lh)
				slab.ApplyHydroHalo(bufKind, 1, rh)
			}
		}
	case proto.HaloKind_phi, proto.HaloKind_phiPrior:
		bufKind := 0
		if kind == proto.HaloKind_phiPrior {
			bufKind = 1
		}
		if ranks > 1 {
			lb := slab.PhiBoundary(bufKind, 0)
			rb := slab.PhiBoundary(bufKind, 1)
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lb, rb)
			if pErr != nil {
				exErr = pErr
			} else {
				slab.ApplyPhiHalo(bufKind, 0, lh)
				slab.ApplyPhiHalo(bufKind, 1, rh)
			}
		}
	case proto.HaloKind_psi:
		if ranks > 1 {
			lb := slab.PsiBoundary(0)
			rb := slab.PsiBoundary(1)
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lb, rb)
			if pErr != nil {
				exErr = pErr
			} else {
				slab.ApplyPsiHalo(0, lh)
				slab.ApplyPsiHalo(1, rh)
			}
		}
	case proto.HaloKind_contactGhosts:
		if ranks > 1 {
			lo := slab.ContactBoundaryParticles(0)
			ro := slab.ContactBoundaryParticles(1)
			li, ri, pErr := w.peer.ExchangeParticles(ctx, tag, lo, ro)
			if pErr != nil {
				exErr = pErr
			} else {
				slab.SetContactGhosts(li, ri)
			}
		}
	case proto.HaloKind_depositBothGhosts:
		if ranks > 1 {
			lg := slab.DepositLeftGhost()
			rg := slab.DepositRightGhost()
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lg, rg)
			if pErr != nil {
				exErr = pErr
			} else {
				slab.AddLeftDepositGhost(lh)
				slab.AddRightDepositGhost(rh)
				slab.ClearHydroGhosts()
			}
		} else {
			slab.ClearHydroGhosts()
		}
		if exErr == nil {
			interior = slab.InteriorHydroEnergy()
		}
	default:
		exErr = fmt.Errorf("cluster worker: unknown halo kind %d", kind)
	}

	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetInteriorEnergy(interior)
	return w.writeStepErr(res.NewErr, exErr)
}

func (w *WorkerService) MigrateParticles(ctx context.Context, call proto.Worker_migrateParticles) error {
	slab, ranks, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	tag := call.Args().Tag()
	var migErr error
	if ranks > 1 {
		leftOut, rightOut := slab.ExtractMigratingParticles()
		leftIn, rightIn, pErr := w.peer.ExchangeParticles(ctx, tag, leftOut, rightOut)
		if pErr != nil {
			migErr = pErr
		} else {
			slab.AbsorbParticles(leftIn)
			slab.AbsorbParticles(rightIn)
		}
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetRemaining(int32(slab.ParticleCount()))
	return w.writeStepErr(res.NewErr, migErr)
}

func (w *WorkerService) ContactKick(_ context.Context, call proto.Worker_contactKick) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	cs, cErr := slab.ContactKick(args.Dt(), args.RatesOnly())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	out, err := res.NewSummary()
	if err != nil {
		return err
	}
	out.SetEnabled(cs.Enabled)
	out.SetLimitedDT(cs.LimitedDT)
	out.SetElasticEnergy(cs.ElasticEnergy)
	out.SetContactToHeat(cs.ContactToHeat)
	out.SetContactMaterialWork(cs.ContactMaterialWork)
	return w.writeStepErr(res.NewErr, cErr)
}

func (w *WorkerService) PoissonInitForwardYZ(_ context.Context, call proto.Worker_poissonInitForwardYZ) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	spec, pErr := slab.PoissonInitAndForwardYZ(call.Args().GravityG())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetYzSpectrum(w.codec.Float32sToBytes(spec)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) PoissonPencilPass(_ context.Context, call proto.Worker_poissonPencilPass) error {
	raw, err := call.Args().Pencils()
	if err != nil {
		return err
	}
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	out, pErr := slab.PoissonPencilPass(w.codec.BytesToFloat32s(raw))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetPencilsOut(w.codec.Float32sToBytes(out)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) PoissonBackwardExport(_ context.Context, call proto.Worker_poissonBackwardExport) error {
	raw, err := call.Args().Transposed()
	if err != nil {
		return err
	}
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	pErr := slab.PoissonBackwardYZAndExport(w.codec.BytesToFloat32s(raw))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) PoissonGradStats(_ context.Context, call proto.Worker_poissonGradStats) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	gs, pErr := slab.PoissonGradAndStats(call.Args().Dt())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	out, err := res.NewGravity()
	if err != nil {
		return err
	}
	out.SetMaxAccel(gs.MaxAccel)
	out.SetFieldEnergy(gs.FieldEnergy)
	out.SetWorkDelta(gs.WorkDelta)
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) GravityKick(_ context.Context, call proto.Worker_gravityKick) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	delta, kErr := slab.GravityKick(args.Dt(), int(args.Stage()), args.GlobalFieldEnergy(), args.IsPrimary())
	if kErr == nil && args.SaveStage() {
		slab.SaveGravityStage()
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetWorkDelta(delta)
	return w.writeStepErr(res.NewErr, kErr)
}

func (w *WorkerService) HydroStage1(_ context.Context, call proto.Worker_hydroStage1) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	hErr := slab.HydroStage1(call.Args().Dt())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, hErr)
}

func (w *WorkerService) HydroStage2Budget(_ context.Context, call proto.Worker_hydroStage2Budget) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	gs, gErr := slab.HydroStage2AndBudget(call.Args().Dt())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	out, err := res.NewGas()
	if err != nil {
		return err
	}
	out.SetEnergyBefore(gs.EnergyBefore)
	out.SetEnergyAfter(gs.EnergyAfter)
	out.SetViscousToHeat(gs.ViscousToHeat)
	out.SetThermalConductionNet(gs.ThermalConductionNet)
	out.SetGravityWork(gs.GravityWork)
	out.SetGravityRebuildChange(gs.GravityRebuildChange)
	out.SetGravityFieldEnergy(gs.GravityFieldEnergy)
	return w.writeStepErr(res.NewErr, gErr)
}

func (w *WorkerService) GravityCompatibleFinalize(_ context.Context, call proto.Worker_gravityCompatibleFinalize) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	compat, fErr := slab.GravityCompatibleAndFinalize(
		args.Dt(), args.BeforeEnergy(), args.GravityWorkDelta(),
		args.FieldBefore(), args.FieldAfter(), args.IsPrimary(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetCompatWork(compat)
	return w.writeStepErr(res.NewErr, fErr)
}

func (w *WorkerService) ExportDual(_ context.Context, call proto.Worker_exportDual) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	eErr := slab.ExportDual()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, eErr)
}

func (w *WorkerService) GatherDual(_ context.Context, call proto.Worker_gatherDual) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	gErr := slab.GatherDual(call.Args().Dt())
	var pos, mass []float32
	var stats sensorium.RemapCellSummary
	if gErr == nil {
		pos = slab.GatheredPositions()
		mass = slab.GatheredMasses()
		stats = slab.RemapActiveStats()
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetGatheredPos(w.codec.Float32sToBytes(pos)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	if sErr := res.SetGatheredMass(w.codec.Float32sToBytes(mass)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	st, err := res.NewStats()
	if err != nil {
		return err
	}
	st.SetActiveCount(int32(stats.ActiveCount))
	st.SetCellsMass(stats.CellsMass)
	st.SetGridEnergy(stats.GridEnergy)
	gm, err := st.NewGridMomentum(3)
	if err != nil {
		return err
	}
	am, err := st.NewAbsGridMomentum(3)
	if err != nil {
		return err
	}
	for a := range 3 {
		gm.Set(a, stats.GridMomentum[a])
		am.Set(a, stats.AbsGridMomentum[a])
	}
	return w.writeStepErr(res.NewErr, gErr)
}

func (w *WorkerService) RemapRowStep(_ context.Context, call proto.Worker_remapRowStep) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	posRaw, err := args.PosGlobal()
	if err != nil {
		return err
	}
	colsRaw, err := args.ColsGlobal()
	if err != nil {
		return err
	}
	rErr := slab.RemapRowStep(
		w.codec.BytesToFloat32s(posRaw),
		w.codec.BytesToFloat32s(colsRaw),
		args.Width(), args.MassScale(), args.ResetCols(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) RemapColPartial(_ context.Context, call proto.Worker_remapColPartial) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	posRaw, err := args.PosGlobal()
	if err != nil {
		return err
	}
	partial, peakVel, rErr := slab.RemapColPartial(
		w.codec.BytesToFloat32s(posRaw),
		args.Width(), args.MassScale(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetPartial(w.codec.Float32sToBytes(partial)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	if sErr := res.SetPeakVel(w.codec.Float32sToBytes(peakVel)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) RemapResidual(_ context.Context, call proto.Worker_remapResidual) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	colsRaw, err := args.ColsGlobal()
	if err != nil {
		return err
	}
	worst, rErr := slab.RemapResidual(
		w.codec.BytesToFloat32s(colsRaw),
		int(args.Np()), args.Width(), args.MassScale(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetWorst(worst)
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) GravityRemapPhiSample(_ context.Context, call proto.Worker_gravityRemapPhiSample) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	phi, rErr := slab.GravityRemapPhiSample()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetAtParticle(w.codec.Float32sToBytes(phi)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) PrepareRemapGravity(_ context.Context, call proto.Worker_prepareRemapGravity) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	rErr := slab.PrepareRemapGravityDeposit()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) RestoreHydroAfterRemapGravity(_ context.Context, call proto.Worker_restoreHydroAfterRemapGravity) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	slab.RestoreHydroAfterRemapGravity()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) RemapMoments1(_ context.Context, call proto.Worker_remapMoments1) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	lsRaw, err := args.LsGlobal()
	if err != nil {
		return err
	}
	rvRaw, err := args.RefVel()
	if err != nil {
		return err
	}
	mom, rErr := slab.RemapMoments1(
		w.codec.BytesToFloat32s(lsRaw),
		w.codec.BytesToFloat32s(rvRaw),
		args.Width(), args.MassScale(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetMoments(w.codec.Float32sToBytes(mom)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) RemapMoments2(_ context.Context, call proto.Worker_remapMoments2) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	lsRaw, err := args.LsGlobal()
	if err != nil {
		return err
	}
	rvRaw, err := args.RefVel()
	if err != nil {
		return err
	}
	dvRaw, err := args.DeltaVel()
	if err != nil {
		return err
	}
	apRaw, err := args.AtParticle()
	if err != nil {
		return err
	}
	vw, rErr := slab.RemapMoments2(
		w.codec.BytesToFloat32s(lsRaw),
		w.codec.BytesToFloat32s(rvRaw),
		w.codec.BytesToFloat32s(dvRaw),
		w.codec.BytesToFloat32s(apRaw),
		args.Width(), args.MassScale(), args.Gravity(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetVarWork(w.codec.Float32sToBytes(vw)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) RemapCommit(_ context.Context, call proto.Worker_remapCommit) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	velRaw, err := args.VelLocal()
	if err != nil {
		return err
	}
	heatRaw, err := args.HeatLocal()
	if err != nil {
		return err
	}
	totRaw, err := args.TotalLocal()
	if err != nil {
		return err
	}
	gwRaw, err := args.GravWorkLocal()
	if err != nil {
		return err
	}
	sp, err := args.Summary()
	if err != nil {
		return err
	}
	sum := sensorium.RemapCommitSummary{
		MaxMarginalResidual: sp.MaxMarginalResidual(),
		Iterations:          int(sp.Iterations()),
		MassRoundoffScale:   sp.MassRoundoffScale(),
		MixingTotal:         sp.MixingTotal(),
		EnergyResidual:      sp.EnergyResidual(),
		WidthCells:          sp.WidthCells(),
		GravityFieldEnergy:  sp.GravityFieldEnergy(),
		GravityRemapWork:    sp.GravityRemapWork(),
		GravityRemapError:   sp.GravityRemapError(),
	}
	if mr, err := sp.MomentumResidual(); err == nil && mr.Len() == 3 {
		for a := range 3 {
			sum.MomentumResidual[a] = mr.At(a)
		}
	}
	cErr := slab.RemapCommit(
		w.codec.BytesToFloat32s(velRaw),
		w.codec.BytesToFloat32s(heatRaw),
		w.codec.BytesToFloat32s(totRaw),
		w.codec.BytesToFloat32s(gwRaw),
		sum, args.IsPrimary(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, cErr)
}

func (w *WorkerService) PlanckExchange(_ context.Context, call proto.Worker_planckExchange) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	ps, pErr := slab.PlanckExchange(call.Args().Dt())
	var tempSum, massSum float64
	if pErr == nil {
		tempSum, massSum, pErr = slab.ThermalBathSums()
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	out, err := res.NewSummary()
	if err != nil {
		return err
	}
	out.SetToOscillator(ps.ToOscillator)
	out.SetRoundoff(ps.Roundoff)
	res.SetBathTempSum(tempSum)
	res.SetBathMassSum(massSum)
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) TopAnchorCandidates(_ context.Context, call proto.Worker_topAnchorCandidates) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	cands := slab.TopAnchorCandidates()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	list, err := res.NewCandidates(int32(len(cands)))
	if err != nil {
		return err
	}
	for i, c := range cands {
		item := list.At(i)
		item.SetMode(int32(c.Mode))
		item.SetContentID(c.ContentID)
		item.SetAmp(c.Amp)
		posL, err := item.NewPos(3)
		if err != nil {
			return err
		}
		cohL, err := item.NewCohPos(3)
		if err != nil {
			return err
		}
		for a := range 3 {
			posL.Set(a, c.Pos[a])
			cohL.Set(a, c.CohPos[a])
		}
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) CoherenceAccumulate(_ context.Context, call proto.Worker_coherenceAccumulate) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	slab.SetSigmaDiagnostics(args.SigmaRaw(), args.SigmaUsed(), args.SigmaUniform())
	ap, err := args.Anchors()
	if err != nil {
		return err
	}
	acc, aErr := slab.CoherenceAccumulate(args.Dt(), args.GlobalSigma(), w.codec.DecodeGlobalAnchors(ap))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetAccums(w.codec.Uint32sToBytes(acc.RawWords)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, aErr)
}

func (w *WorkerService) CoherenceGPEReciprocal(_ context.Context, call proto.Worker_coherenceGPEReciprocal) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	accRaw, err := args.GlobalAccums()
	if err != nil {
		return err
	}
	ap, err := args.Anchors()
	if err != nil {
		return err
	}
	gpe, gErr := slab.CoherenceGPEAndReciprocal(
		args.Dt(), w.codec.BytesToUint32s(accRaw), args.GlobalSigma(),
		w.codec.DecodeGlobalAnchors(ap), args.RngSeed(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	if sErr := res.SetLocalPotential(w.codec.Float32sToBytes(gpe.LocalPotential)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	if sErr := res.SetReactionForce(w.codec.Float32sToBytes(gpe.ReactionForce)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	return w.writeStepErr(res.NewErr, gErr)
}

func (w *WorkerService) CoherenceCommit(_ context.Context, call proto.Worker_coherenceCommit) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	potRaw, err := args.GlobalPot()
	if err != nil {
		return err
	}
	reactRaw, err := args.GlobalReaction()
	if err != nil {
		return err
	}
	ap, err := args.Anchors()
	if err != nil {
		return err
	}
	cErr := slab.CoherenceCommit(
		args.Dt(), w.codec.BytesToFloat32s(potRaw), w.codec.BytesToFloat32s(reactRaw),
		args.GlobalSigma(), w.codec.DecodeGlobalAnchors(ap), args.IsPrimary(),
	)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, cErr)
}

func (w *WorkerService) ProjectSpatialWave(_ context.Context, call proto.Worker_projectSpatialWave) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	ap, err := args.Anchors()
	if err != nil {
		return err
	}
	pErr := slab.ProjectSpatialWave(int(args.GlobalParticles()), args.GlobalSigma(), w.codec.DecodeGlobalAnchors(ap))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) GatherPilotWave(_ context.Context, call proto.Worker_gatherPilotWave) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	ps, pErr := slab.GatherPilotWave(call.Args().Dt())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	out, err := res.NewSummary()
	if err != nil {
		return err
	}
	out.SetPilotWork(ps.PilotWork)
	if sErr := out.SetDensities(w.codec.Float64sToBytes(ps.Densities)); sErr != nil {
		return w.writeStepErr(res.NewErr, sErr)
	}
	out.SetSpeed2Sum(ps.Speed2Sum)
	out.SetDisp2Sum(ps.Disp2Sum)
	out.SetMaxErr(ps.MaxErr)
	out.SetMaxSpeed(ps.MaxSpeed)
	out.SetMaxDisp(ps.MaxDisp)
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) ApplyPilotHealth(_ context.Context, call proto.Worker_applyPilotHealth) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	p, err := call.Args().Pilot()
	if err != nil {
		return err
	}
	slab.ApplyPilotHealth(sensorium.PilotHealth{
		DensityP01:          p.DensityP01(),
		DensityP10:          p.DensityP10(),
		DensityMedian:       p.DensityMedian(),
		IntegrationErrorMax: p.IntegrationErrorMax(),
		SpeedRMS:            p.SpeedRMS(),
		SpeedMax:            p.SpeedMax(),
		DisplacementRMS:     p.DisplacementRMS(),
		DisplacementMax:     p.DisplacementMax(),
		MinDensity:          p.MinDensity(),
	})
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) MeasureHealthObserve(_ context.Context, call proto.Worker_measureHealthObserve) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	sum, mErr := slab.MeasureHealthAndObserve()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	out, err := res.NewSummary()
	if err != nil {
		return err
	}
	if cErr := w.codec.EncodeHealthSummary(out, sum); cErr != nil && mErr == nil {
		mErr = cErr
	}
	return w.writeStepErr(res.NewErr, mErr)
}

func (w *WorkerService) FinalizeStep(_ context.Context, call proto.Worker_finalizeStep) error {
	slab, _, err := w.requireSlab()
	if err != nil {
		res, aErr := call.AllocResults()
		if aErr != nil {
			return aErr
		}
		return w.writeStepErr(res.NewErr, err)
	}
	args := call.Args()
	ip, err := args.Integ()
	if err != nil {
		return err
	}
	h := sensorium.IntegratorHealth{
		ContactDT:    ip.ContactDT(),
		RequestedDT:  ip.RequestedDT(),
		TargetDT:     ip.TargetDT(),
		AcceptedDT:   ip.AcceptedDT(),
		LastDT:       ip.LastDT(),
		MinDT:        ip.MinDT(),
		Time:         ip.Time(),
		HyperbolicDT: ip.HyperbolicDT(),
		ViscousDT:    ip.ViscousDT(),
		ThermalDT:    ip.ThermalDT(),
		ParticleDT:   ip.ParticleDT(),
		PhaseDT:      ip.PhaseDT(),
		CombinedDT:   ip.CombinedDT(),
		Substeps:     int(ip.Substeps()),
		Rejections:   int(ip.Rejections()),
	}
	fErr := slab.FinalizeStep(args.AcceptedDT(), h, args.BalanceResidual(), args.IsPrimary())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, fErr)
}

func (w *WorkerService) Close(_ context.Context, call proto.Worker_close) error {
	w.Shutdown()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

/*
Shutdown releases the underlying GPU slab and PeerBus exactly once.
*/
func (w *WorkerService) Shutdown() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	slab := w.slab
	peer := w.peer
	onClose := w.onClose
	w.slab = nil
	w.peer = nil
	w.onClose = nil
	w.mu.Unlock()

	if slab != nil {
		slab.Close()
	}
	if peer != nil {
		_ = peer.Close()
	}
	if onClose != nil {
		onClose(w)
	}
}
