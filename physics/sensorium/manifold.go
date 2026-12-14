//go:build darwin && cgo

package sensorium

/*
#cgo CXXFLAGS: -std=c++20 -x objective-c++ -fobjc-arc
#cgo LDFLAGS: -framework Metal -framework Foundation -lc++
#include "bridge.h"
#include <stdlib.h>
#include <string.h>
*/
import "C"
import (
	"fmt"
	"runtime"
	"unsafe"
)

type Engine struct {
	ctx      *C.ManifoldContext
	GridSize [3]int
	Spacing  float32
	batch    struct {
		oldRe       [spectralHeads]*C.ManifoldBuffer
		oldIm       [spectralHeads]*C.ManifoldBuffer
		ledgers     [spectralHeads]*C.ManifoldBuffer
		occupations [spectralHeads]*C.ManifoldBuffer
		occFlags    [spectralHeads]*C.ManifoldBuffer
		forceFlags  [spectralHeads]*C.ManifoldBuffer
		hydro       C.MFHydroParamsV2
	}
}

func NewEngine(metallibPath string, gx, gy, gz int, spacing float32) (*Engine, error) {
	cPath := C.CString(metallibPath)
	defer C.free(unsafe.Pointer(cPath))

	ctx := C.manifold_create_context(cPath)
	if ctx == nil {
		return nil, fmt.Errorf("manifold: failed to initialize Metal context with metallib: %s", metallibPath)
	}

	e := &Engine{
		ctx:      ctx,
		GridSize: [3]int{gx, gy, gz},
		Spacing:  spacing,
	}

	runtime.SetFinalizer(e, func(obj *Engine) {
		obj.Close()
	})

	return e, nil
}

func newEngineFromData(deviceID int, data []byte, gx, gy, gz int, spacing float32) (*Engine, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("manifold: empty metallib data")
	}
	ctx := C.manifold_create_context_from_data(C.int32_t(deviceID), unsafe.Pointer(&data[0]), C.uint64_t(len(data)))
	runtime.KeepAlive(data)
	if ctx == nil {
		return nil, fmt.Errorf("manifold: failed to initialize Metal context from embedded data on device %d", deviceID)
	}
	e := &Engine{
		ctx:      ctx,
		GridSize: [3]int{gx, gy, gz},
		Spacing:  spacing,
	}
	runtime.SetFinalizer(e, func(obj *Engine) {
		obj.Close()
	})
	return e, nil
}

// Err reports runtime/launch failures from the underlying Metal context.
func (e *Engine) Err() error {
	if e == nil || e.ctx == nil {
		return fmt.Errorf("sensorium: Metal engine is closed")
	}
	msg := C.manifold_last_error(e.ctx)
	var err error
	if msg != nil && *(*byte)(unsafe.Pointer(msg)) != 0 {
		err = fmt.Errorf("sensorium Metal: %s", C.GoString(msg))
	}
	runtime.KeepAlive(e)
	return err
}

func (e *Engine) check() {
	if err := e.Err(); err != nil {
		panic(err)
	}
}

func (e *Engine) Close() {
	if e == nil || e.ctx == nil {
		return
	}

	runtime.SetFinalizer(e, nil)
	C.manifold_destroy_context(e.ctx)
	e.ctx = nil
}

func (e *Engine) Synchronize() {
	if e == nil || e.ctx == nil {
		panic("sensorium: closed Metal engine")
	}
	if !bool(C.manifold_synchronize_checked(e.ctx)) {
		panic("sensorium Metal: " + C.GoString(C.manifold_last_error(e.ctx)))
	}
	runtime.KeepAlive(e)
}

// ----------------------------------------------------------------------------
// Unified Memory Buffer Wrappers (Zero-Copy)
// ----------------------------------------------------------------------------
type Buffer struct {
	cBuf  *C.ManifoldBuffer
	size  uint64
	owner *Engine
}

func (e *Engine) NewBuffer(bytes uint64, initialData unsafe.Pointer) *Buffer {
	e.check()
	cBuf := C.manifold_create_buffer(e.ctx, C.uint64_t(bytes), initialData)
	runtime.KeepAlive(e)
	if cBuf == nil {
		e.check()
		panic("sensorium: Metal buffer allocation failed")
	}
	b := &Buffer{cBuf: cBuf, size: bytes, owner: e}
	runtime.SetFinalizer(b, func(obj *Buffer) {
		obj.Close()
	})
	return b
}

func (b *Buffer) Close() {
	if b == nil || b.cBuf == nil {
		return
	}

	runtime.SetFinalizer(b, nil)
	C.manifold_destroy_buffer(b.cBuf)
	b.cBuf = nil
	b.size = 0
	b.owner = nil
}

func (b *Buffer) Adopt() {
	if b == nil {
		return
	}

	runtime.SetFinalizer(b, nil)
}

func (b *Buffer) pointer() unsafe.Pointer {
	if b == nil || b.cBuf == nil || b.owner == nil || b.owner.ctx == nil {
		return nil
	}
	ptr := C.manifold_get_buffer_pointer(b.cBuf)
	if ptr == nil {
		b.owner.check()
	}
	return ptr
}

func (b *Buffer) Zero() {
	pointer := b.pointer()
	if pointer == nil {
		return
	}
	C.memset(pointer, 0, C.size_t(b.size))
	runtime.KeepAlive(b)
}

func (b *Buffer) Float32Slice() []float32 {
	ptr := b.pointer()
	if ptr == nil {
		return nil
	}
	view := unsafe.Slice((*float32)(ptr), b.size/4)
	runtime.KeepAlive(b)
	return view
}

func (b *Buffer) Int32Slice() []int32 {
	ptr := b.pointer()
	if ptr == nil {
		return nil
	}
	view := unsafe.Slice((*int32)(ptr), b.size/4)
	runtime.KeepAlive(b)
	return view
}

func (b *Buffer) UInt32Slice() []uint32 {
	ptr := b.pointer()
	if ptr == nil {
		return nil
	}
	view := unsafe.Slice((*uint32)(ptr), b.size/4)
	runtime.KeepAlive(b)
	return view
}

// ----------------------------------------------------------------------------
// 1. Diagnostics & Field Operations
// ----------------------------------------------------------------------------
func (e *Engine) ClearField(field *Buffer) {
	e.check()
	C.manifold_clear_field(e.ctx, field.cBuf)
	e.check()
	runtime.KeepAlive(field)
	runtime.KeepAlive(e)
}

// ----------------------------------------------------------------------------
// 2. Quantum Flow (Pilot-Wave)
// ----------------------------------------------------------------------------
func (e *Engine) ProjectModesToSpatial(
	modePsiReal, modePsiImag, modeAnchorIdx, modeAnchorWeight, particlePos *Buffer,
	psiReField, psiImField *Buffer,
	anchorsPerMode int, sigma float32,
) {
	e.check()
	C.manifold_project_modes_to_spatial_psi(
		e.ctx,
		modePsiReal.cBuf, modePsiImag.cBuf,
		modeAnchorIdx.cBuf, modeAnchorWeight.cBuf,
		particlePos.cBuf,
		psiReField.cBuf, psiImField.cBuf,
		C.int64_t(anchorsPerMode),
		C.int64_t(e.GridSize[0]), C.int64_t(e.GridSize[1]), C.int64_t(e.GridSize[2]),
		C.float(e.Spacing), C.float(sigma),
	)
	e.check()
	runtime.KeepAlive(modePsiReal)
	runtime.KeepAlive(modePsiImag)
	runtime.KeepAlive(modeAnchorIdx)
	runtime.KeepAlive(modeAnchorWeight)
	runtime.KeepAlive(particlePos)
	runtime.KeepAlive(psiReField)
	runtime.KeepAlive(psiImField)
	runtime.KeepAlive(e)
}

// ----------------------------------------------------------------------------
// 3. Coherence Lattice & GPE Step
// ----------------------------------------------------------------------------
func (e *Engine) CoherenceGPEStep(
	oscPhase, oscOmega, oscAmp *Buffer,
	carrierReal, carrierImag, carrierOmega, carrierGateWidth *Buffer,
	kineticReal, kineticImag *Buffer,
	carrierAnchorIdx, carrierAnchorWeight, accums, numCarriersSnapshot, particlePos *Buffer,
	extraPotential *Buffer,
	numOsc, maxCarriers int,
	dt, hbarEff, massEff, gInteraction, energyDecay, chemPot, invDomega2 float32,
	rngSeed uint32, anchorEps, metricCoupling float32,
	metabolicRate, gateWidthMin, gateWidthMax, offenderWeightFloor, spatialSigma float32,
	geometry ...*Buffer,
) {
	if len(geometry) > 1 {
		panic("one metric-volume buffer expected")
	}
	var metricVolume *Buffer
	if len(geometry) == 1 {
		metricVolume = geometry[0]
	}
	e.CoherenceGPEStepWithLedger(
		oscPhase, oscOmega, oscAmp,
		carrierReal, carrierImag, carrierOmega, carrierGateWidth,
		kineticReal, kineticImag,
		carrierAnchorIdx, carrierAnchorWeight, accums, numCarriersSnapshot, particlePos,
		extraPotential, metricVolume, nil,
		numOsc, maxCarriers,
		dt, hbarEff, massEff, gInteraction, energyDecay, chemPot, invDomega2,
		rngSeed, anchorEps, metricCoupling,
		metabolicRate, gateWidthMin, gateWidthMax, offenderWeightFloor, spatialSigma,
	)
}

func (e *Engine) CoherenceGPEStepWithLedger(
	oscPhase, oscOmega, oscAmp *Buffer,
	carrierReal, carrierImag, carrierOmega, carrierGateWidth *Buffer,
	kineticReal, kineticImag *Buffer,
	carrierAnchorIdx, carrierAnchorWeight, accums, numCarriersSnapshot, particlePos *Buffer,
	extraPotential, metricVolume, waveLedger *Buffer,
	numOsc, maxCarriers int,
	dt, hbarEff, massEff, gInteraction, energyDecay, chemPot, invDomega2 float32,
	rngSeed uint32, anchorEps, metricCoupling float32,
	metabolicRate, gateWidthMin, gateWidthMax, offenderWeightFloor, spatialSigma float32,
) {
	domainX := float32(e.GridSize[0]) * e.Spacing
	domainY := float32(e.GridSize[1]) * e.Spacing
	domainZ := float32(e.GridSize[2]) * e.Spacing

	prm := C.SpectralModeParams{
		num_osc:               C.uint32_t(numOsc),
		max_carriers:          C.uint32_t(maxCarriers),
		num_carriers:          C.uint32_t(maxCarriers),
		dt:                    C.float(dt),
		gate_width_min:        C.float(gateWidthMin),
		gate_width_max:        C.float(gateWidthMax),
		offender_weight_floor: C.float(offenderWeightFloor),
		domain_x:              C.float(domainX),
		domain_y:              C.float(domainY),
		domain_z:              C.float(domainZ),
		spatial_sigma:         C.float(spatialSigma),
		metabolic_rate:        C.float(metabolicRate),
	}

	gp := C.GPEParams{
		dt:                 C.float(dt),
		hbar_eff:           C.float(hbarEff),
		mass_eff:           C.float(massEff),
		g_interaction:      C.float(gInteraction),
		energy_decay:       C.float(energyDecay),
		chemical_potential: C.float(chemPot),
		inv_domega2:        C.float(invDomega2),
		anchors:            8,
		rng_seed:           C.uint32_t(rngSeed),
		anchor_eps:         C.float(anchorEps),
		metric_coupling:    C.float(metricCoupling),
	}

	var extra *C.ManifoldBuffer
	if extraPotential != nil {
		extra = extraPotential.cBuf
	}

	var metric *C.ManifoldBuffer
	if metricVolume != nil {
		metric = metricVolume.cBuf
	}

	var ledger *C.ManifoldBuffer
	if waveLedger != nil {
		ledger = waveLedger.cBuf
	}

	e.check()
	C.manifold_coherence_gpe_step_geometry_ledger(
		e.ctx,
		oscPhase.cBuf, oscOmega.cBuf, oscAmp.cBuf,
		carrierReal.cBuf, carrierImag.cBuf, carrierOmega.cBuf, carrierGateWidth.cBuf,
		kineticReal.cBuf, kineticImag.cBuf,
		carrierAnchorIdx.cBuf, carrierAnchorWeight.cBuf,
		accums.cBuf, numCarriersSnapshot.cBuf, particlePos.cBuf,
		prm, gp, extra, metric, ledger,
	)

	e.check()
	runtime.KeepAlive(oscPhase)
	runtime.KeepAlive(oscOmega)
	runtime.KeepAlive(oscAmp)
	runtime.KeepAlive(carrierReal)
	runtime.KeepAlive(carrierImag)
	runtime.KeepAlive(carrierOmega)
	runtime.KeepAlive(carrierGateWidth)
	runtime.KeepAlive(kineticReal)
	runtime.KeepAlive(kineticImag)
	runtime.KeepAlive(carrierAnchorIdx)
	runtime.KeepAlive(carrierAnchorWeight)
	runtime.KeepAlive(accums)
	runtime.KeepAlive(numCarriersSnapshot)
	runtime.KeepAlive(particlePos)
	runtime.KeepAlive(extraPotential)
	runtime.KeepAlive(metricVolume)
	runtime.KeepAlive(waveLedger)
	runtime.KeepAlive(e)
}

func (e *Engine) CoherenceAccumulateForces(
	oscPhase, oscOmega, oscAmp, particlePos *Buffer,
	carrierOmega, carrierGateWidth, carrierAnchorIdx, carrierAnchorWeight *Buffer,
	accums, binStarts, carrierBinnedIdx, binParams *Buffer,
	numBins int,
	particleHeat *Buffer,
	numOsc int,
	numCarriersSnapshot *Buffer,
	maxCarriers int,
	dt, metabolicRate, gateWidthMin, gateWidthMax, offenderWeightFloor float32,
	spatialSigma float32,
) {
	domainX := float32(e.GridSize[0]) * e.Spacing
	domainY := float32(e.GridSize[1]) * e.Spacing
	domainZ := float32(e.GridSize[2]) * e.Spacing

	e.check()
	C.manifold_coherence_accumulate_forces(
		e.ctx,
		oscPhase.cBuf, oscOmega.cBuf, oscAmp.cBuf, particlePos.cBuf,
		carrierOmega.cBuf, carrierGateWidth.cBuf,
		carrierAnchorIdx.cBuf, carrierAnchorWeight.cBuf,
		accums.cBuf, binStarts.cBuf, carrierBinnedIdx.cBuf, binParams.cBuf,
		C.int64_t(numBins),
		particleHeat.cBuf,
		C.int64_t(numOsc),
		numCarriersSnapshot.cBuf,
		C.int64_t(maxCarriers),
		C.float(dt),
		C.float(metabolicRate),
		C.float(gateWidthMin),
		C.float(gateWidthMax),
		C.float(offenderWeightFloor),
		C.float(domainX), C.float(domainY), C.float(domainZ),
		C.float(spatialSigma),
	)
	e.check()
	runtime.KeepAlive(oscPhase)
	runtime.KeepAlive(oscOmega)
	runtime.KeepAlive(oscAmp)
	runtime.KeepAlive(particlePos)
	runtime.KeepAlive(carrierOmega)
	runtime.KeepAlive(carrierGateWidth)
	runtime.KeepAlive(carrierAnchorIdx)
	runtime.KeepAlive(carrierAnchorWeight)
	runtime.KeepAlive(accums)
	runtime.KeepAlive(binStarts)
	runtime.KeepAlive(carrierBinnedIdx)
	runtime.KeepAlive(binParams)
	runtime.KeepAlive(particleHeat)
	runtime.KeepAlive(numCarriersSnapshot)
	runtime.KeepAlive(e)
}

func (e *Engine) CoherenceUpdateOscillatorPhases(
	oscPhase, oscOmega, oscAmp *Buffer,
	carrierReal, carrierImag, carrierOmega, carrierGateWidth *Buffer,
	carrierAnchorIdx, carrierAnchorWeight, numCarriersSnapshot *Buffer,
	numOsc, maxCarriers int,
	dt, couplingScale, gateWidthMin, gateWidthMax float32,
	binStarts, carrierBinnedIdx, binParams *Buffer,
	numBins int,
	particlePos *Buffer,
	spatialSigma, metabolicRate, offenderWeightFloor float32,
) {
	domainX := float32(e.GridSize[0]) * e.Spacing
	domainY := float32(e.GridSize[1]) * e.Spacing
	domainZ := float32(e.GridSize[2]) * e.Spacing

	prm := C.SpectralModeParams{
		num_osc:               C.uint32_t(numOsc),
		max_carriers:          C.uint32_t(maxCarriers),
		num_carriers:          C.uint32_t(maxCarriers),
		dt:                    C.float(dt),
		coupling_scale:        C.float(couplingScale),
		gate_width_min:        C.float(gateWidthMin),
		gate_width_max:        C.float(gateWidthMax),
		offender_weight_floor: C.float(offenderWeightFloor),
		domain_x:              C.float(domainX),
		domain_y:              C.float(domainY),
		domain_z:              C.float(domainZ),
		spatial_sigma:         C.float(spatialSigma),
		metabolic_rate:        C.float(metabolicRate),
	}

	e.check()
	C.manifold_coherence_update_oscillator_phases(
		e.ctx,
		oscPhase.cBuf, oscOmega.cBuf, oscAmp.cBuf,
		carrierReal.cBuf, carrierImag.cBuf, carrierOmega.cBuf, carrierGateWidth.cBuf,
		carrierAnchorIdx.cBuf, carrierAnchorWeight.cBuf,
		numCarriersSnapshot.cBuf,
		prm,
		binStarts.cBuf, carrierBinnedIdx.cBuf, binParams.cBuf,
		C.int64_t(numBins),
		particlePos.cBuf,
	)
	e.check()
	runtime.KeepAlive(oscPhase)
	runtime.KeepAlive(oscOmega)
	runtime.KeepAlive(oscAmp)
	runtime.KeepAlive(carrierReal)
	runtime.KeepAlive(carrierImag)
	runtime.KeepAlive(carrierOmega)
	runtime.KeepAlive(carrierGateWidth)
	runtime.KeepAlive(carrierAnchorIdx)
	runtime.KeepAlive(carrierAnchorWeight)
	runtime.KeepAlive(numCarriersSnapshot)
	runtime.KeepAlive(binStarts)
	runtime.KeepAlive(carrierBinnedIdx)
	runtime.KeepAlive(binParams)
	runtime.KeepAlive(particlePos)
	runtime.KeepAlive(e)
}

// ExclusiveScanU32 dispatches a complete hierarchical GPU scan. out has n+1 words.
func (e *Engine) ExclusiveScanU32(in, out *Buffer, n int) error {
	if e == nil || e.ctx == nil || in == nil || out == nil || n < 0 {
		return fmt.Errorf("sensorium: invalid exclusive scan arguments")
	}
	ok := C.manifold_exclusive_scan_u32(e.ctx, in.cBuf, out.cBuf, C.int64_t(n))
	runtime.KeepAlive(e)
	runtime.KeepAlive(in)
	runtime.KeepAlive(out)
	if !bool(ok) {
		return fmt.Errorf("sensorium scan: %s", C.GoString(C.manifold_last_error(e.ctx)))
	}
	return nil
}
