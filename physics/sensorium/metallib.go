//go:build darwin && cgo

package sensorium

import (
	_ "embed"

	"github.com/theapemachine/errnie"
)

//go:embed kernels.metallib
var kernelMetallib []byte

/*
NewEmbeddedEngine loads the package-built kernels.metallib directly from memory
into a Metal context.
*/
func NewEmbeddedEngine(gx, gy, gz int, spacing float32) (*Engine, error) {
	if len(kernelMetallib) == 0 {
		return nil, errnie.Error(errnie.Err(
			errnie.Internal,
			"manifold: kernels.metallib is empty",
			nil,
		))
	}

	engine, err := newEngineFromData(-1, kernelMetallib, gx, gy, gz, spacing)
	if err != nil {
		return nil, errnie.Error(errnie.Err(
			errnie.Internal,
			"manifold: new engine",
			err,
		))
	}

	return engine, nil
}
