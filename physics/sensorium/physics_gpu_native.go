//go:build cgo && (darwin || (linux && cuda))

package sensorium

/*
#include "bridge.h"
*/
import "C"
import (
	"fmt"
	"runtime"
)

func cHydro(p hydroParameters) C.MFHydroParamsV2 {
	return C.MFHydroParamsV2{n: C.uint(p.N), nx: C.uint(p.NX), ny: C.uint(p.NY), nz: C.uint(p.NZ), dx: C.float(p.DX), dt: C.float(p.DT), gamma: C.float(p.Gamma), cv: C.float(p.CV), mu: C.float(p.Mu), bulk_viscosity: C.float(p.Bulk), k_thermal: C.float(p.K), eta_pressure: C.float(p.EtaPressure), eta_sync: C.float(p.EtaSync), cfl: C.float(p.CFL), reconstruction: C.uint(p.Reconstruction), gravity: C.uint(p.Gravity)}
}
func (e *Engine) coupledResult(name string, ok C.bool, flags *Buffer, n int) error {
	runtime.KeepAlive(e)
	if bool(ok) {
		return nil
	}
	message := C.GoString(C.manifold_last_error(e.ctx))
	if message != "" {
		return fmt.Errorf("sensorium %s: %s", name, message)
	}
	if flags != nil {
		if err := checkFlags(name, flags, n); err != nil {
			return err
		}
	}
	return fmt.Errorf("sensorium %s: invalid native arguments or device failure", name)
}
func (e *Engine) DepositDual(x, v, m, q, u, flags *Buffer, n int, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_pic_deposit_dual(e.ctx, x.cBuf, v.cBuf, m.cBuf, q.cBuf, u.cBuf, flags.cBuf, C.uint(n), &c)
	return e.coupledResult("dual PIC deposit", ok, flags, n)
}
func (e *Engine) GatherDual(x, m, xo, vo, qo, u, flags *Buffer, n int, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_pic_gather_dual(e.ctx, x.cBuf, m.cBuf, xo.cBuf, vo.cBuf, qo.cBuf, u.cBuf, flags.cBuf, C.uint(n), &c)
	return e.coupledResult("dual PIC gather", ok, flags, n)
}
func (e *Engine) ExportDual(u, rho, mom, thermal, flags *Buffer, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_hydro_export_dual(e.ctx, u.cBuf, rho.cBuf, mom.cBuf, thermal.cBuf, flags.cBuf, &c)
	return e.coupledResult("dual export", ok, flags, int(p.N))
}
func (e *Engine) HydroAdvance(u, out, w1, w2, flags, g *Buffer, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_hydro_step_v2(e.ctx, u.cBuf, out.cBuf, w1.cBuf, w2.cBuf, flags.cBuf, g.cBuf, &c)
	return e.coupledResult("gas RK2", ok, flags, int(p.N))
}
func (e *Engine) HydroRates(u, g, diag, flags *Buffer, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_hydro_diagnostics_v2(e.ctx, u.cBuf, g.cBuf, diag.cBuf, flags.cBuf, &c)
	return e.coupledResult("gas diagnostics", ok, flags, int(p.N))
}
func (e *Engine) Poisson(u, spectrum, phi, g, flags *Buffer, p hydroParameters, G float32) error {
	c := cHydro(p)
	ok := C.manifold_periodic_poisson(e.ctx, u.cBuf, spectrum.cBuf, phi.cBuf, g.cBuf, flags.cBuf, &c, C.float(G))
	return e.coupledResult("periodic gravity", ok, flags, int(p.N))
}
func (e *Engine) GravityKick(u, g, flags *Buffer, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_gravity_kick(e.ctx, u.cBuf, g.cBuf, flags.cBuf, &c)
	return e.coupledResult("gravity kick", ok, flags, int(p.N))
}
func (e *Engine) ReadWaveLedger(out *Buffer, n int) error {
	ok := C.manifold_coherence_copy_ledger(e.ctx, out.cBuf, C.uint(n))
	return e.coupledResult("coherence ledger", ok, nil, 0)
}

func (e *Engine) HydroBudget(initial, stage, out, flags *Buffer, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_hydro_budget(e.ctx, initial.cBuf, stage.cBuf, out.cBuf, flags.cBuf, &c)
	return e.coupledResult("hydro work ledger", ok, flags, int(p.N))
}

func (e *Engine) ReadPhaseLedger(out *Buffer, n int) error {
	ok := C.manifold_phase_copy_ledger(e.ctx, out.cBuf, C.uint(n))
	return e.coupledResult("phase ledger", ok, nil, 0)
}

func (e *Engine) DepositMaterial(x, v, m, q, total, u, flags *Buffer, n int, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_pic_deposit_material(e.ctx, x.cBuf, v.cBuf, m.cBuf, q.cBuf, total.cBuf, u.cBuf, flags.cBuf, C.uint(n), &c)
	return e.coupledResult("material PIC deposit", ok, flags, n)
}
func (e *Engine) RemapConservative(u, x, m, vo, qo, eo, report, flags *Buffer, n int, p hydroParameters, width, tolerance float32, iterations int, gravityG float32) error {
	c := cHydro(p)
	ok := C.manifold_pic_remap_conservative(e.ctx, u.cBuf, x.cBuf, m.cBuf, vo.cBuf, qo.cBuf, eo.cBuf, report.cBuf, flags.cBuf, C.uint(n), &c, C.float(width), C.float(tolerance), C.uint(iterations), C.float(gravityG))
	err := e.coupledResult("conservative PIC remap", ok, flags, n)

	if err != nil {
		diagnostic := report.Float32Slice()
		return fmt.Errorf("%w: particles=%d cells=%d residual=%g iterations=%g mass_scale=%g energy_residual=%g momentum_residual=%v", err,
			n, p.N, diagnostic[0], diagnostic[1], diagnostic[2], diagnostic[4], diagnostic[5:8])
	}

	return nil
}

func (e *Engine) PilotChecked(x, m, prior, re, im, xo, guide, report, flags *Buffer, n int, p hydroParameters, hbar, tolerance, maxcells float32) error {
	c := cHydro(p)
	ok := C.manifold_pilot_checked(e.ctx, x.cBuf, m.cBuf, prior.cBuf, re.cBuf, im.cBuf, xo.cBuf, guide.cBuf, report.cBuf, flags.cBuf, C.uint(n), &c, C.float(hbar), C.float(tolerance), C.float(maxcells))
	return e.coupledResult("node-aware pilot", ok, flags, n)
}

func (e *Engine) ContactHash(x, v, m, q, vo, qo, report, flags *Buffer, p hydroParameters, c contactParameters, rates bool) error {
	h := cHydro(p)
	cp := C.MFContactParamsV2{n: C.uint(c.N), dt: C.float(c.DT), radius: C.float(c.Radius), young_modulus: C.float(c.Young), poisson_ratio: C.float(c.Poisson), normal_relaxation_time: C.float(c.Relaxation), conductivity: C.float(c.Conductivity), cv: C.float(c.CV), domain_x: C.float(c.X), domain_y: C.float(c.Y), domain_z: C.float(c.Z)}
	var mode C.uint
	if rates {
		mode = 1
	}
	ok := C.manifold_contact_hash_kick(e.ctx, x.cBuf, v.cBuf, m.cBuf, q.cBuf, vo.cBuf, qo.cBuf, report.cBuf, flags.cBuf, &h, &cp, mode)
	return e.coupledResult("Hertz hash kick", ok, flags, int(c.N))
}

func (e *Engine) GravityCompatible(initial, stage, state, phi0, phi1, kick, out, flags *Buffer, p hydroParameters) error {
	h := cHydro(p)
	ok := C.manifold_gravity_compatible(e.ctx, initial.cBuf, stage.cBuf, state.cBuf, phi0.cBuf, phi1.cBuf, kick.cBuf, out.cBuf, flags.cBuf, &h)
	return e.coupledResult("compatible gravity work", ok, flags, int(p.N))
}

func (e *Engine) ReciprocalHead(x, prior, amp, omega, modeOmega, linewidth, indices, weights, oldRe, oldIm, ledger, force, potential, flags *Buffer, n, modes, anchors int, sigma, domega float32, p hydroParameters) error {
	c := cHydro(p)
	ok := C.manifold_coherence_reciprocal(e.ctx, x.cBuf, prior.cBuf, amp.cBuf, omega.cBuf, modeOmega.cBuf, linewidth.cBuf, indices.cBuf, weights.cBuf, oldRe.cBuf, oldIm.cBuf, ledger.cBuf, force.cBuf, potential.cBuf, flags.cBuf, C.uint(n), C.uint(modes), C.uint(anchors), C.float(sigma), C.float(domega), &c)
	return e.coupledResult("reciprocal coherence", ok, flags, max(n, modes))
}

func (e *Engine) ReciprocalBatch(
	x, prior, amp, omega, modeOmega, linewidth, indices, weights *Buffer,
	oldRe, oldIm, ledgers, occupations []*Buffer,
	force, potential *Buffer,
	occFlags []*Buffer, potFlags *Buffer, forceFlags []*Buffer, summaryFlags *Buffer,
	n, modes, anchors int, sigma, domega float32, p hydroParameters,
) error {
	heads := len(ledgers)
	if heads == 0 || len(oldRe) != heads || len(oldIm) != heads || len(occupations) != heads || len(occFlags) != heads || len(forceFlags) != heads {
		return fmt.Errorf("sensorium reciprocal coherence: mismatched head buffer slices")
	}
	var cOldRe, cOldIm, cLedgers, cOccupations, cOccFlags, cForceFlags []*C.ManifoldBuffer
	if heads <= spectralHeads {
		cOldRe = e.batch.oldRe[:heads]
		cOldIm = e.batch.oldIm[:heads]
		cLedgers = e.batch.ledgers[:heads]
		cOccupations = e.batch.occupations[:heads]
		cOccFlags = e.batch.occFlags[:heads]
		cForceFlags = e.batch.forceFlags[:heads]
	} else {
		cOldRe = make([]*C.ManifoldBuffer, heads)
		cOldIm = make([]*C.ManifoldBuffer, heads)
		cLedgers = make([]*C.ManifoldBuffer, heads)
		cOccupations = make([]*C.ManifoldBuffer, heads)
		cOccFlags = make([]*C.ManifoldBuffer, heads)
		cForceFlags = make([]*C.ManifoldBuffer, heads)
	}
	for h := range heads {
		cOldRe[h] = oldRe[h].cBuf
		cOldIm[h] = oldIm[h].cBuf
		cLedgers[h] = ledgers[h].cBuf
		cOccupations[h] = occupations[h].cBuf
		cOccFlags[h] = occFlags[h].cBuf
		cForceFlags[h] = forceFlags[h].cBuf
	}
	e.batch.hydro = cHydro(p)
	ok := C.manifold_coherence_reciprocal_batch(
		e.ctx,
		x.cBuf, prior.cBuf, amp.cBuf, omega.cBuf, modeOmega.cBuf, linewidth.cBuf, indices.cBuf, weights.cBuf,
		&cOldRe[0], &cOldIm[0], &cLedgers[0], &cOccupations[0],
		force.cBuf, potential.cBuf,
		&cOccFlags[0], potFlags.cBuf, &cForceFlags[0], summaryFlags.cBuf,
		C.uint(heads), C.uint(n), C.uint(modes), C.uint(anchors), C.float(sigma), C.float(domega), &e.batch.hydro,
	)
	runtime.KeepAlive(x)
	runtime.KeepAlive(prior)
	runtime.KeepAlive(amp)
	runtime.KeepAlive(omega)
	runtime.KeepAlive(modeOmega)
	runtime.KeepAlive(linewidth)
	runtime.KeepAlive(indices)
	runtime.KeepAlive(weights)
	runtime.KeepAlive(oldRe)
	runtime.KeepAlive(oldIm)
	runtime.KeepAlive(ledgers)
	runtime.KeepAlive(occupations)
	runtime.KeepAlive(force)
	runtime.KeepAlive(potential)
	runtime.KeepAlive(occFlags)
	runtime.KeepAlive(potFlags)
	runtime.KeepAlive(forceFlags)
	runtime.KeepAlive(summaryFlags)
	return e.coupledResult("reciprocal coherence", ok, summaryFlags, max(n, modes))
}

func (e *Engine) PilotCheckedTime(x, m, prior, re0, im0, re1, im1, xo, guide, report, flags *Buffer, n int, p hydroParameters, hbar, tolerance, maxcells float32) error {
	c := cHydro(p)
	ok := C.manifold_pilot_checked_time(e.ctx, x.cBuf, m.cBuf, prior.cBuf, re0.cBuf, im0.cBuf, re1.cBuf, im1.cBuf, xo.cBuf, guide.cBuf, report.cBuf, flags.cBuf, C.uint(n), &c, C.float(hbar), C.float(tolerance), C.float(maxcells))
	return e.coupledResult("space-time pilot", ok, flags, n)
}

func (e *Engine) HydroStageSlab(initial, stage, out, flags, g *Buffer, p hydroParameters, second, xBegin, xEnd int) error {
	c := cHydro(p)
	ok := C.manifold_hydro_stage_slab_v2(e.ctx, initial.cBuf, stage.cBuf, out.cBuf, flags.cBuf, g.cBuf, &c, C.uint(second), C.uint(xBegin), C.uint(xEnd))
	return e.coupledResult("gas RK2 slab", ok, flags, int(p.N))
}

func (e *Engine) HydroRatesSlab(u, g, diag, flags *Buffer, p hydroParameters, xBegin, xEnd int) error {
	c := cHydro(p)
	ok := C.manifold_hydro_diagnostics_slab_v2(e.ctx, u.cBuf, g.cBuf, diag.cBuf, flags.cBuf, &c, C.uint(xBegin), C.uint(xEnd))
	return e.coupledResult("gas diagnostics slab", ok, flags, int(p.N))
}

func (e *Engine) HydroBudgetSlab(initial, stage, out, flags *Buffer, p hydroParameters, xBegin, xEnd int) error {
	c := cHydro(p)
	ok := C.manifold_hydro_budget_slab(e.ctx, initial.cBuf, stage.cBuf, out.cBuf, flags.cBuf, &c, C.uint(xBegin), C.uint(xEnd))
	return e.coupledResult("hydro work ledger slab", ok, flags, int(p.N))
}

func (e *Engine) GravityCompatibleSlab(initial, stage, state, phi0, phi1, kick, out, flags *Buffer, p hydroParameters, xBegin, xEnd int) error {
	h := cHydro(p)
	ok := C.manifold_gravity_compatible_slab(e.ctx, initial.cBuf, stage.cBuf, state.cBuf, phi0.cBuf, phi1.cBuf, kick.cBuf, out.cBuf, flags.cBuf, &h, C.uint(xBegin), C.uint(xEnd))
	return e.coupledResult("compatible gravity work slab", ok, flags, int(p.N))
}

func (e *Engine) GravityKickSlab(u, g, flags *Buffer, p hydroParameters, xBegin, xEnd int) error {
	c := cHydro(p)
	ok := C.manifold_gravity_kick_slab(e.ctx, u.cBuf, g.cBuf, flags.cBuf, &c, C.uint(xBegin), C.uint(xEnd))
	return e.coupledResult("gravity kick slab", ok, flags, int(p.N))
}

func (e *Engine) PoissonInitSlab(statePadded, spectrum, flags *Buffer, interior hydroParameters, G float32, halo int) error {
	c := cHydro(interior)
	ok := C.manifold_poisson_init_slab(e.ctx, statePadded.cBuf, spectrum.cBuf, flags.cBuf, &c, C.float(G), C.uint(halo))
	return e.coupledResult("poisson init slab", ok, flags, int(interior.N))
}

func (e *Engine) PoissonAxis(spectrum, flags *Buffer, p hydroParameters, axis int, sign int) error {
	c := cHydro(p)
	ok := C.manifold_poisson_axis(e.ctx, spectrum.cBuf, flags.cBuf, &c, C.uint(axis), C.int(sign))
	return e.coupledResult("poisson axis FFT", ok, flags, int(p.N))
}

func (e *Engine) PoissonSpectralPencils(spectrum, flags *Buffer, nxGlobal, nyGlobal, nzGlobal int, dx float32, yzBegin, yzCount int) error {
	ok := C.manifold_poisson_spectral_pencils(e.ctx, spectrum.cBuf, flags.cBuf, C.uint(nxGlobal), C.uint(nyGlobal), C.uint(nzGlobal), C.float(dx), C.uint(yzBegin), C.uint(yzCount))
	return e.coupledResult("poisson spectral pencils", ok, flags, nxGlobal*yzCount)
}

func (e *Engine) PoissonExportSlab(spectrum, phiPadded, flags *Buffer, interior hydroParameters, halo int) error {
	c := cHydro(interior)
	ok := C.manifold_poisson_export_slab(e.ctx, spectrum.cBuf, phiPadded.cBuf, flags.cBuf, &c, C.uint(halo))
	return e.coupledResult("poisson export slab", ok, flags, int(interior.N))
}

func (e *Engine) PoissonGradSlab(phiPadded, accelPadded, flags *Buffer, padded hydroParameters, xBegin, xEnd int) error {
	c := cHydro(padded)
	ok := C.manifold_poisson_grad_slab(e.ctx, phiPadded.cBuf, accelPadded.cBuf, flags.cBuf, &c, C.uint(xBegin), C.uint(xEnd))
	return e.coupledResult("poisson grad slab", ok, flags, int(padded.N))
}

func (e *Engine) ProjectModesSlab(modeRe, modeIm, anchorPos, anchorWeight, psiRe, psiIm *Buffer, anchorsPerMode, numModes, xOffset, nxLocal, nxGlobal, ny, nz, halo int, dx, sigma float32) error {
	ok := C.manifold_project_modes_slab(e.ctx, modeRe.cBuf, modeIm.cBuf, anchorPos.cBuf, anchorWeight.cBuf, psiRe.cBuf, psiIm.cBuf, C.uint(anchorsPerMode), C.uint(numModes), C.uint(xOffset), C.uint(nxLocal), C.uint(nxGlobal), C.uint(ny), C.uint(nz), C.uint(halo), C.float(dx), C.float(sigma))
	return e.coupledResult("project modes slab", ok, nil, 0)
}

func (e *Engine) RemapSlabRows(state, pos, cols, rows, cellFlags, active *Buffer, activeCount, np int, padded hydroParameters, xOffset, halo, nxGlobal int, width, massScale float32) error {
	c := cHydro(padded)
	ok := C.manifold_remap_slab_rows(e.ctx, state.cBuf, pos.cBuf, cols.cBuf, rows.cBuf, cellFlags.cBuf, active.cBuf, C.uint(activeCount), C.uint(np), &c, C.uint(xOffset), C.uint(halo), C.uint(nxGlobal), C.float(width), C.float(massScale))
	return e.coupledResult("remap slab rows", ok, cellFlags, int(padded.N))
}

func (e *Engine) RemapSlabColPartial(state, pos, rows, partial, peakVel, flags, active *Buffer, activeCount, np int, padded hydroParameters, xOffset, halo, nxGlobal int, width, massScale float32) error {
	c := cHydro(padded)
	ok := C.manifold_remap_slab_col_partial(e.ctx, state.cBuf, pos.cBuf, rows.cBuf, partial.cBuf, peakVel.cBuf, flags.cBuf, active.cBuf, C.uint(activeCount), C.uint(np), &c, C.uint(xOffset), C.uint(halo), C.uint(nxGlobal), C.float(width), C.float(massScale))
	return e.coupledResult("remap slab col partial", ok, flags, np)
}

func (e *Engine) RemapSlabResidual(state, pos, rows, cols, residual, cellFlags, active *Buffer, activeCount, np int, padded hydroParameters, xOffset, halo, nxGlobal int, width, massScale float32) (float32, error) {
	c := cHydro(padded)
	var worst C.float
	ok := C.manifold_remap_slab_residual(e.ctx, state.cBuf, pos.cBuf, rows.cBuf, cols.cBuf, residual.cBuf, cellFlags.cBuf, active.cBuf, C.uint(activeCount), C.uint(np), &c, C.uint(xOffset), C.uint(halo), C.uint(nxGlobal), C.float(width), C.float(massScale), &worst)
	if err := e.coupledResult("remap slab residual", ok, cellFlags, int(padded.N)); err != nil {
		return 0, err
	}
	return float32(worst), nil
}

func (e *Engine) RemapSlabMoments1(state, pos, rows, lsGlobal, refVel, outMoments, flags, active *Buffer, activeCount, np int, padded hydroParameters, xOffset, halo, nxGlobal int, width, massScale float32) error {
	c := cHydro(padded)
	ok := C.manifold_remap_slab_moments1(e.ctx, state.cBuf, pos.cBuf, rows.cBuf, lsGlobal.cBuf, refVel.cBuf, outMoments.cBuf, flags.cBuf, active.cBuf, C.uint(activeCount), C.uint(np), &c, C.uint(xOffset), C.uint(halo), C.uint(nxGlobal), C.float(width), C.float(massScale))
	return e.coupledResult("remap slab moments1", ok, flags, np)
}

func (e *Engine) RemapSlabMoments2(state, pos, rows, lsGlobal, refVel, deltaVel, phi0, phi1, atParticle, outVarWork, flags, active *Buffer, activeCount, np int, padded hydroParameters, xOffset, halo, nxGlobal int, width, massScale float32, gravityEnabled bool) error {
	c := cHydro(padded)
	var grav C.uint
	var p0, p1, ap *C.ManifoldBuffer
	if gravityEnabled {
		grav = 1
		p0, p1, ap = phi0.cBuf, phi1.cBuf, atParticle.cBuf
	} else {
		p0, p1, ap = pos.cBuf, pos.cBuf, pos.cBuf
	}
	ok := C.manifold_remap_slab_moments2(e.ctx, state.cBuf, pos.cBuf, rows.cBuf, lsGlobal.cBuf, refVel.cBuf, deltaVel.cBuf, p0, p1, ap, outVarWork.cBuf, flags.cBuf, active.cBuf, C.uint(activeCount), C.uint(np), &c, C.uint(xOffset), C.uint(halo), C.uint(nxGlobal), C.float(width), C.float(massScale), grav)
	return e.coupledResult("remap slab moments2", ok, flags, np)
}

func (e *Engine) GravityRemapPhiSample(posLocal, phi0, phi1, atParticle, flags *Buffer, np int, padded hydroParameters) error {
	c := cHydro(padded)
	ok := C.manifold_gravity_remap_phi_sample(e.ctx, posLocal.cBuf, phi0.cBuf, phi1.cBuf, atParticle.cBuf, flags.cBuf, C.uint(np), &c)
	return e.coupledResult("gravity remap phi sample", ok, flags, np)
}
