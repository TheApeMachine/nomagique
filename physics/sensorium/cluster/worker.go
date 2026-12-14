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
	ctrl := w.codec.DecodeControls(ctrlProto)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, w.slab.ConfigurePhysics(ctrl))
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
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	err = w.slab.SetSpectralGeometry(w.codec.BytesToFloat32s(potRaw), w.codec.BytesToFloat32s(metRaw))
	return w.writeStepErr(res.NewErr, err)
}

func (w *WorkerService) LoadParticles(_ context.Context, call proto.Worker_loadParticles) error {
	ps, err := call.Args().State()
	if err != nil {
		return err
	}
	w.slab.LoadParticles(w.codec.DecodeState(ps))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) StoreParticles(_ context.Context, call proto.Worker_storeParticles) error {
	st := w.slab.StoreParticles()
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
	momRho, e, wRe, wIm := w.slab.PackInterior()
	omega, realPart, imagPart, linewidth := w.slab.SpectralModes()
	cfg := w.slab.Config()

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
	args := call.Args()
	slot := int(args.Slot())
	switch args.Op() {
	case proto.CheckpointOp_capture:
		w.slab.CaptureCheckpoint(slot)
	case proto.CheckpointOp_restore:
		w.slab.RestoreCheckpoint(slot)
	case proto.CheckpointOp_invalidate:
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) BeginMacroHealth(_ context.Context, call proto.Worker_beginMacroHealth) error {
	args := call.Args()
	w.slab.BeginMacroHealth(args.PriorGravityField(), args.Exogenous())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) SetStepDeltaT(_ context.Context, call proto.Worker_setStepDeltaT) error {
	args := call.Args()
	w.slab.SetStepDeltaT(args.Dt())
	w.slab.SetTime(args.PhysicalTime())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) ParticleTotals(_ context.Context, call proto.Worker_particleTotals) error {
	mass, thermal, osc, kinetic, mom := w.slab.ParticleTotals()
	mat := w.slab.MaterialTotal()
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
	sum, depErr := w.slab.DepositMaterial()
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
	args := call.Args()
	finErr := w.slab.FinalizeDepositResidual(args.GlobalDeposited(), args.GlobalMaterial(), args.IsPrimary())
	interior := w.slab.InteriorHydroEnergy()
	var stab sensorium.StabilitySummary
	if finErr == nil {
		stab, finErr = w.slab.LocalStability()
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
	bound := w.slab.ApplyStabilityLimits(stab)
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetBound(bound)
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) ExchangeHalo(ctx context.Context, call proto.Worker_exchangeHalo) error {
	args := call.Args()
	kind := args.Kind()
	tag := args.Tag()
	var exErr error
	var interior float64

	switch kind {
	case proto.HaloKind_depositRightGhost:
		if w.ranks > 1 {
			rightGhost := w.slab.DepositRightGhost()
			leftPlane, pErr := w.peer.ExchangeDepositRight(ctx, tag, rightGhost)
			if pErr != nil {
				exErr = pErr
			} else {
				w.slab.AddLeftDepositGhost(leftPlane)
				w.slab.ClearHydroGhosts()
			}
		} else {
			w.slab.ClearHydroGhosts()
		}
		if exErr == nil {
			interior = w.slab.InteriorHydroEnergy()
		}
	case proto.HaloKind_hydro, proto.HaloKind_hydroWork1, proto.HaloKind_fluxBase:
		bufKind := 0
		if kind == proto.HaloKind_hydroWork1 {
			bufKind = 1
		} else if kind == proto.HaloKind_fluxBase {
			bufKind = 2
		}
		if w.ranks > 1 {
			lb := w.slab.HydroBoundary(bufKind, 0)
			rb := w.slab.HydroBoundary(bufKind, 1)
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lb, rb)
			if pErr != nil {
				exErr = pErr
			} else {
				w.slab.ApplyHydroHalo(bufKind, 0, lh)
				w.slab.ApplyHydroHalo(bufKind, 1, rh)
			}
		}
	case proto.HaloKind_phi, proto.HaloKind_phiPrior:
		bufKind := 0
		if kind == proto.HaloKind_phiPrior {
			bufKind = 1
		}
		if w.ranks > 1 {
			lb := w.slab.PhiBoundary(bufKind, 0)
			rb := w.slab.PhiBoundary(bufKind, 1)
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lb, rb)
			if pErr != nil {
				exErr = pErr
			} else {
				w.slab.ApplyPhiHalo(bufKind, 0, lh)
				w.slab.ApplyPhiHalo(bufKind, 1, rh)
			}
		}
	case proto.HaloKind_psi:
		if w.ranks > 1 {
			lb := w.slab.PsiBoundary(0)
			rb := w.slab.PsiBoundary(1)
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lb, rb)
			if pErr != nil {
				exErr = pErr
			} else {
				w.slab.ApplyPsiHalo(0, lh)
				w.slab.ApplyPsiHalo(1, rh)
			}
		}
	case proto.HaloKind_contactGhosts:
		if w.ranks > 1 {
			lo := w.slab.ContactBoundaryParticles(0)
			ro := w.slab.ContactBoundaryParticles(1)
			li, ri, pErr := w.peer.ExchangeParticles(ctx, tag, lo, ro)
			if pErr != nil {
				exErr = pErr
			} else {
				w.slab.SetContactGhosts(li, ri)
			}
		}
	case proto.HaloKind_depositBothGhosts:
		if w.ranks > 1 {
			lg := w.slab.DepositLeftGhost()
			rg := w.slab.DepositRightGhost()
			lh, rh, pErr := w.peer.ExchangeHalo(ctx, kind, tag, lg, rg)
			if pErr != nil {
				exErr = pErr
			} else {
				w.slab.AddLeftDepositGhost(lh)
				w.slab.AddRightDepositGhost(rh)
				w.slab.ClearHydroGhosts()
			}
		} else {
			w.slab.ClearHydroGhosts()
		}
		if exErr == nil {
			interior = w.slab.InteriorHydroEnergy()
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
	tag := call.Args().Tag()
	var migErr error
	if w.ranks > 1 {
		leftOut, rightOut := w.slab.ExtractMigratingParticles()
		leftIn, rightIn, pErr := w.peer.ExchangeParticles(ctx, tag, leftOut, rightOut)
		if pErr != nil {
			migErr = pErr
		} else {
			w.slab.AbsorbParticles(leftIn)
			w.slab.AbsorbParticles(rightIn)
		}
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetRemaining(int32(w.slab.ParticleCount()))
	return w.writeStepErr(res.NewErr, migErr)
}

func (w *WorkerService) ContactKick(_ context.Context, call proto.Worker_contactKick) error {
	args := call.Args()
	cs, cErr := w.slab.ContactKick(args.Dt(), args.RatesOnly())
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
	spec, pErr := w.slab.PoissonInitAndForwardYZ(call.Args().GravityG())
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
	out, pErr := w.slab.PoissonPencilPass(w.codec.BytesToFloat32s(raw))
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
	pErr := w.slab.PoissonBackwardYZAndExport(w.codec.BytesToFloat32s(raw))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) PoissonGradStats(_ context.Context, call proto.Worker_poissonGradStats) error {
	gs, pErr := w.slab.PoissonGradAndStats(call.Args().Dt())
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
	args := call.Args()
	delta, kErr := w.slab.GravityKick(args.Dt(), int(args.Stage()), args.GlobalFieldEnergy(), args.IsPrimary())
	if kErr == nil && args.SaveStage() {
		w.slab.SaveGravityStage()
	}
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	res.SetWorkDelta(delta)
	return w.writeStepErr(res.NewErr, kErr)
}

func (w *WorkerService) HydroStage1(_ context.Context, call proto.Worker_hydroStage1) error {
	hErr := w.slab.HydroStage1(call.Args().Dt())
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, hErr)
}

func (w *WorkerService) HydroStage2Budget(_ context.Context, call proto.Worker_hydroStage2Budget) error {
	gs, gErr := w.slab.HydroStage2AndBudget(call.Args().Dt())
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
	args := call.Args()
	compat, fErr := w.slab.GravityCompatibleAndFinalize(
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
	eErr := w.slab.ExportDual()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, eErr)
}

func (w *WorkerService) GatherDual(_ context.Context, call proto.Worker_gatherDual) error {
	gErr := w.slab.GatherDual(call.Args().Dt())
	var pos, mass []float32
	var stats sensorium.RemapCellSummary
	if gErr == nil {
		pos = w.slab.GatheredPositions()
		mass = w.slab.GatheredMasses()
		stats = w.slab.RemapActiveStats()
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
	args := call.Args()
	posRaw, err := args.PosGlobal()
	if err != nil {
		return err
	}
	colsRaw, err := args.ColsGlobal()
	if err != nil {
		return err
	}
	rErr := w.slab.RemapRowStep(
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
	args := call.Args()
	posRaw, err := args.PosGlobal()
	if err != nil {
		return err
	}
	partial, peakVel, rErr := w.slab.RemapColPartial(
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
	args := call.Args()
	colsRaw, err := args.ColsGlobal()
	if err != nil {
		return err
	}
	worst, rErr := w.slab.RemapResidual(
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
	phi, rErr := w.slab.GravityRemapPhiSample()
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
	rErr := w.slab.PrepareRemapGravityDeposit()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, rErr)
}

func (w *WorkerService) RestoreHydroAfterRemapGravity(_ context.Context, call proto.Worker_restoreHydroAfterRemapGravity) error {
	w.slab.RestoreHydroAfterRemapGravity()
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, nil)
}

func (w *WorkerService) RemapMoments1(_ context.Context, call proto.Worker_remapMoments1) error {
	args := call.Args()
	lsRaw, err := args.LsGlobal()
	if err != nil {
		return err
	}
	rvRaw, err := args.RefVel()
	if err != nil {
		return err
	}
	mom, rErr := w.slab.RemapMoments1(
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
	vw, rErr := w.slab.RemapMoments2(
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
	cErr := w.slab.RemapCommit(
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
	ps, pErr := w.slab.PlanckExchange(call.Args().Dt())
	var tempSum, massSum float64
	if pErr == nil {
		tempSum, massSum, pErr = w.slab.ThermalBathSums()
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
	cands := w.slab.TopAnchorCandidates()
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
	args := call.Args()
	w.slab.SetSigmaDiagnostics(args.SigmaRaw(), args.SigmaUsed(), args.SigmaUniform())
	ap, err := args.Anchors()
	if err != nil {
		return err
	}
	acc, aErr := w.slab.CoherenceAccumulate(args.Dt(), args.GlobalSigma(), w.codec.DecodeGlobalAnchors(ap))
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
	args := call.Args()
	accRaw, err := args.GlobalAccums()
	if err != nil {
		return err
	}
	ap, err := args.Anchors()
	if err != nil {
		return err
	}
	gpe, gErr := w.slab.CoherenceGPEAndReciprocal(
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
	cErr := w.slab.CoherenceCommit(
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
	args := call.Args()
	ap, err := args.Anchors()
	if err != nil {
		return err
	}
	pErr := w.slab.ProjectSpatialWave(int(args.GlobalParticles()), args.GlobalSigma(), w.codec.DecodeGlobalAnchors(ap))
	res, err := call.AllocResults()
	if err != nil {
		return err
	}
	return w.writeStepErr(res.NewErr, pErr)
}

func (w *WorkerService) GatherPilotWave(_ context.Context, call proto.Worker_gatherPilotWave) error {
	ps, pErr := w.slab.GatherPilotWave(call.Args().Dt())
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
	p, err := call.Args().Pilot()
	if err != nil {
		return err
	}
	w.slab.ApplyPilotHealth(sensorium.PilotHealth{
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
	sum, mErr := w.slab.MeasureHealthAndObserve()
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
	fErr := w.slab.FinalizeStep(args.AcceptedDT(), h, args.BalanceResidual(), args.IsPrimary())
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
	w.slab = nil
	w.peer = nil
	w.mu.Unlock()

	if slab != nil {
		slab.Close()
	}
	if peer != nil {
		_ = peer.Close()
	}
}
