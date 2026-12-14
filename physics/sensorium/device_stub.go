//go:build !cgo || (!darwin && (!linux || !cuda))

package sensorium

import "fmt"

/*
Discover returns no GPU devices on builds without a native Metal or CUDA backend.
*/
func (c DeviceCatalog) Discover() []Device {
	return nil
}

/*
Open fails when no native GPU backend is compiled into this binary.
*/
func (c DeviceCatalog) Open(deviceID, gx, gy, gz int, spacing float32) (*Engine, error) {
	return nil, fmt.Errorf("sensorium: GPU device %d requires Darwin Metal or Linux CUDA with CGo", deviceID)
}
