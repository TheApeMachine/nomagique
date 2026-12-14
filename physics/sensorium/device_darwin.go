//go:build darwin && cgo

package sensorium

/*
#include "bridge.h"
#include <stdlib.h>
*/
import "C"
import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"unsafe"
)

/*
Discover enumerates Apple8+ Metal GPUs available on this host.
*/
func (c DeviceCatalog) Discover() []Device {
	count := int(C.manifold_device_count())
	if count <= 0 {
		return nil
	}
	out := make([]Device, 0, count)
	for id := range count {
		var info C.ManifoldDeviceInfo
		if !bool(C.manifold_device_info(C.int32_t(id), &info)) {
			continue
		}
		dev := Device{
			ID:           int(info.id),
			Backend:      "metal",
			Name:         C.GoString(&info.name[0]),
			MemoryBytes:  uint64(info.memory_bytes),
			ComputeUnits: uint32(info.compute_units),
		}
		dev.Weight = c.DefaultWeight(dev)
		out = append(out, dev)
	}
	return out
}

/*
Open initializes an Engine pinned to the given Metal device index using the
embedded kernels.metallib.
*/
func (c DeviceCatalog) Open(deviceID, gx, gy, gz int, spacing float32) (*Engine, error) {
	if len(kernelMetallib) == 0 {
		return nil, fmt.Errorf("sensorium: kernels.metallib is empty")
	}
	file, err := os.CreateTemp("", "symm-sensorium-*.metallib")
	if err != nil {
		return nil, fmt.Errorf("sensorium: temp metallib: %w", err)
	}
	path := file.Name()
	if _, err := file.Write(kernelMetallib); err != nil {
		return nil, fmt.Errorf("sensorium: write metallib: %w", errors.Join(err, file.Close(), os.Remove(path)))
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("sensorium: close metallib: %w", errors.Join(err, os.Remove(path)))
	}
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))

	ctx := C.manifold_create_context_device(C.int32_t(deviceID), cPath)
	if removeErr := os.Remove(path); removeErr != nil && ctx == nil {
		return nil, fmt.Errorf("sensorium: device %d open failed and remove %s: %w", deviceID, path, removeErr)
	}
	if ctx == nil {
		return nil, fmt.Errorf("sensorium: failed to initialize Metal device %d", deviceID)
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
