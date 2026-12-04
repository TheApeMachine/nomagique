package algorithm

import (
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/equation"
)

func TestConvictionSampleRollingWindowSurge(t *testing.T) {
	Convey("Given a broad uptrend masked by final-tick bid-ask bounce", t, func() {
		sample := NewConvictionSample()
		conviction := equation.NewConviction()
		base := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		symbols := []string{"A/USD", "B/USD", "C/USD", "D/USD", "E/USD", "F/USD"}

		for step := range 12 {
			ts := base.Add(time.Duration(step) * 15 * time.Second)
			for idx, sym := range symbols {
				px := 100.0 + float64(step)*0.5 + float64(idx)*0.1
				// Alternate a tiny final-tick bounce down or flat on half the board.
				if step == 11 && idx%2 == 0 {
					px -= 0.05
				}

				input, ok, err := sample.Measure(ConvictionSampleInput{
					Symbol: sym,
					Price:  px,
					At:     ts,
				})
				So(err, ShouldBeNil)

				if step == 11 && idx == len(symbols)-1 {
					So(ok, ShouldBeTrue)
					So(input.Breadth, ShouldBeGreaterThanOrEqualTo, 0.35)
					So(input.Change, ShouldBeGreaterThan, 0)

					out, err := conviction.Measure(input)
					So(err, ShouldBeNil)
					So(int(out.Category), ShouldEqual, 1)
					So(out.SurgeScore, ShouldBeGreaterThan, 0)
					So(out.SlumpScore, ShouldEqual, 0)
				}
			}
		}
	})
}

func TestConvictionSampleBroadSelloffSlump(t *testing.T) {
	Convey("Given a broad rolling-window selloff", t, func() {
		sample := NewConvictionSample()
		conviction := equation.NewConviction()
		base := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		symbols := []string{"A/USD", "B/USD", "C/USD", "D/USD"}

		var last equation.ConvictionInput
		var ready bool

		for step := range 6 {
			ts := base.Add(time.Duration(step) * 20 * time.Second)
			for _, sym := range symbols {
				input, ok, err := sample.Measure(ConvictionSampleInput{
					Symbol: sym,
					Price:  100.0 - float64(step),
					At:     ts,
				})
				So(err, ShouldBeNil)
				last, ready = input, ok
			}
		}

		So(ready, ShouldBeTrue)
		So(last.Breadth, ShouldBeLessThan, 0)

		out, err := conviction.Measure(last)
		So(err, ShouldBeNil)
		So(int(out.Category), ShouldEqual, 3)
		So(out.SlumpScore, ShouldBeGreaterThan, 0)
		So(out.SurgeScore, ShouldEqual, 0)
	})
}

func TestConvictionSampleBoundsPointBuffer(t *testing.T) {
	Convey("Given 500 high-frequency ticks across 10 minutes", t, func() {
		sample := NewConvictionSample()
		base := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

		for i := range 500 {
			ts := base.Add(time.Duration(i) * 1200 * time.Millisecond)
			_, _, err := sample.Measure(ConvictionSampleInput{
				Symbol: "FAST/USD",
				Price:  100 + float64(i)*0.01,
				At:     ts,
			})
			So(err, ShouldBeNil)
		}

		raw, ok := sample.symbols.Load("FAST/USD")
		So(ok, ShouldBeTrue)
		state := raw.(*convictionSymbol)
		state.mu.Lock()
		n := len(state.points)
		state.mu.Unlock()
		So(n, ShouldBeLessThanOrEqualTo, convictionBuckets+3)
	})
}
