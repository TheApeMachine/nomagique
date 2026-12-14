//go:build (darwin && cgo) || (linux && cuda && cgo)

package sensorium

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestDeviceCatalog(t *testing.T) {
	Convey("DeviceCatalog discovers local GPUs and opens an Engine by device ID", t, func() {
		var catalog DeviceCatalog
		devices := catalog.Discover()
		So(len(devices), ShouldBeGreaterThan, 0)
		So(devices[0].ID, ShouldEqual, 0)
		So(devices[0].Name, ShouldNotBeEmpty)
		So(devices[0].MemoryBytes, ShouldBeGreaterThan, 0)
		So(devices[0].Weight, ShouldBeGreaterThan, 0)

		engine, err := catalog.Open(devices[0].ID, 8, 8, 8, 0.125)
		So(err, ShouldBeNil)
		So(engine, ShouldNotBeNil)
		engine.Close()
	})

	Convey("DeviceCatalog rejects invalid device IDs cleanly", t, func() {
		var catalog DeviceCatalog
		_, err := catalog.Open(9999, 8, 8, 8, 0.125)
		So(err, ShouldNotBeNil)
	})
}
