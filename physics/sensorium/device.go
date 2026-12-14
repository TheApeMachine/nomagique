package sensorium

import "math"

/*
Device describes one physical GPU compute device (Metal or CUDA) discovered on
the host.
*/
type Device struct {
	ID           int
	Backend      string
	Name         string
	MemoryBytes  uint64
	ComputeUnits uint32
	Weight       float64
}

/*
DeviceCatalog discovers local GPU devices and opens per-device Engines for
distributed slab execution.
*/
type DeviceCatalog struct{}

/*
DefaultWeight computes a positive normalized scheduling weight from a device's
compute capacity and usable memory.
*/
func (c DeviceCatalog) DefaultWeight(d Device) float64 {
	memGiB := float64(d.MemoryBytes) / float64(uint64(1)<<30)
	compute := float64(d.ComputeUnits)
	score := math.Max(1.0, compute) * math.Max(1.0, memGiB)
	if !math.IsNaN(score) && !math.IsInf(score, 0) && score > 0 {
		return score
	}
	return 1
}
