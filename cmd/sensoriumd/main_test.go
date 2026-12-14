package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestDaemonCLI(t *testing.T) {
	Convey("daemonCLI parses flags/weights and serves NodeDaemon cleanly until context cancellation", t, func() {
		var buf bytes.Buffer
		cli := daemonCLI{out: &buf}

		w, err := cli.parseWeights("1.0, 2.5, 4")
		So(err, ShouldBeNil)
		So(w, ShouldResemble, []float64{1.0, 2.5, 4.0})

		empty, err := cli.parseWeights("")
		So(err, ShouldBeNil)
		So(empty, ShouldBeNil)

		_, err = cli.parseWeights("1.0, -2")
		So(err, ShouldNotBeNil)

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		err = cli.run(ctx, []string{
			"-listen", "127.0.0.1:0",
			"-virtual-devices", "2",
			"-weights", "1,3",
		})
		So(err, ShouldBeNil)
		So(buf.String(), ShouldContainSubstring, "sensoriumd listening on 127.0.0.1:")
	})
}
