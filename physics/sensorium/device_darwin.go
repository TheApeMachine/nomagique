//go:build darwin && cgo

package sensorium

/*
#include "bridge.h"
#include <stdlib.h>
*/
import "C"
import (
	"fmt"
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
Open initializes an Engine pinned to the given Metal device index directly from
the embedded kernels.metallib in memory.
*/
func (c DeviceCatalog) Open(deviceID, gx, gy, gz int, spacing float32) (*Engine, error) {
	if len(kernelMetallib) == 0 {
		return nil, fmt.Errorf("sensorium: kernels.metallib is empty")
	}
	return newEngineFromData(deviceID, kernelMetallib, gx, gy, gz, spacing)
}
