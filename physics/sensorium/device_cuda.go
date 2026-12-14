//go:build linux && cgo && cuda

package sensorium

/*
#include "bridge.h"
*/
import "C"

/*
Discover enumerates CUDA GPUs available on this host.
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
			Backend:      "cuda",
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
Open initializes an Engine pinned to the given CUDA device ordinal.
*/
func (c DeviceCatalog) Open(deviceID, gx, gy, gz int, spacing float32) (*Engine, error) {
	return NewCUDAEngine(deviceID, gx, gy, gz, spacing)
}
