package algorithm

import (
	"sync"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
	"github.com/theapemachine/nomagique/equation"
)

func cohortSampleTicker(symbol string, price float64, timestamp time.Time) CohortSampleInput {
	return CohortSampleInput{
		Symbol: symbol,
		Price:  price,
		At:     timestamp,
	}
}

func TestCohortSampleEmitsFeatureSchema(testingTB *testing.T) {
	Convey("Given ticker prices for a live cohort", testingTB, func() {
		sample := NewCohortSample()
		base := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
		symbols := []string{"ALPHA/USD", "BETA/USD", "GAMMA/USD"}
		var result equation.FeatureFrame
		ready := false

		for tick := range 4 {
			for symbolIndex, symbol := range symbols {
				frame, frameReady, err := sample.Measure(cohortSampleTicker(
					symbol,
					100+float64(tick*symbolIndex)+float64(tick),
					base.Add(time.Duration(tick)*time.Second),
				))

				So(err, ShouldBeNil)

				if frameReady {
					result = frame
					ready = true
				}
			}
		}

		Convey("It should emit cohort features with schema", func() {
			So(ready, ShouldBeTrue)
			So(result.Root, ShouldEqual, "features")
			So(result.Inputs, ShouldResemble, equation.CohortInputKeys)
			So(result.Features[0], ShouldBeGreaterThanOrEqualTo, 2)
			So(result.Features[5], ShouldBeGreaterThan, 0)
		})
	})
}

func TestCohortSampleColdStartReturnsEOF(testingTB *testing.T) {
	Convey("Given the first ticker price for a symbol", testingTB, func() {
		sample := NewCohortSample()
		frame := cohortSampleTicker(
			"ALPHA/USD",
			100,
			time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC),
		)

		output, ready, err := sample.Measure(frame)

		Convey("It should stage the sample as not ready, not validation-failed", func() {
			So(err, ShouldBeNil)
			So(ready, ShouldBeFalse)
			So(len(output.Features), ShouldEqual, 0)
		})
	})
}

func TestCohortSampleHistoryIsBounded(testingTB *testing.T) {
	Convey("Given a configured per-symbol history cap", testingTB, func() {
		historyCap := 8
		sample := NewCohortSample(CohortSampleConfig{HistoryCap: historyCap})
		base := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
		symbols := []string{"ALPHA/USD", "BETA/USD", "GAMMA/USD"}

		for tick := range 32 {
			for symbolIndex, symbol := range symbols {
				_, _, _ = sample.Measure(cohortSampleTicker(
					symbol,
					100+float64(tick)+float64(symbolIndex),
					base.Add(time.Duration(tick)*time.Second),
				))
			}
		}

		Convey("It should retain no more than the configured cap per symbol", func() {
			for _, symbol := range symbols {
				symbolState := sample.symbols[symbol]
				So(symbolState, ShouldNotBeNil)
				So(len(symbolState.returns), ShouldBeLessThanOrEqualTo, historyCap)
				So(len(symbolState.times), ShouldBeLessThanOrEqualTo, historyCap)
			}
		})
	})
}

func TestCohortSampleConcurrentMeasure(testingTB *testing.T) {
	Convey("Given concurrent Measure calls across symbols", testingTB, func() {
		sample := NewCohortSample()
		base := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
		symbols := []string{"ALPHA/USD", "BETA/USD", "GAMMA/USD", "DELTA/USD"}

		var wg sync.WaitGroup

		for symbolIndex, symbol := range symbols {
			wg.Add(1)

			go func(symbolIndex int, symbol string) {
				defer wg.Done()

				for tick := range 16 {
					_, _, _ = sample.Measure(cohortSampleTicker(
						symbol,
						100+float64(tick)+float64(symbolIndex),
						base.Add(time.Duration(tick)*time.Second),
					))
				}
			}(symbolIndex, symbol)
		}

		wg.Wait()

		Convey("It should retain per-symbol price history after concurrent measures", func() {
			for _, symbol := range symbols {
				state := sample.symbols[symbol]
				So(state, ShouldNotBeNil)
				So(len(state.prices), ShouldBeGreaterThan, 10)
				So(len(state.returns), ShouldBeGreaterThan, 10)
			}
		})
	})
}

func TestCohortSampleMeasureManySharesBoard(testingTB *testing.T) {
	Convey("Given a warmed cohort board", testingTB, func() {
		sample := NewCohortSample()
		base := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
		symbols := []string{"ALPHA/USD", "BETA/USD", "GAMMA/USD", "DELTA/USD"}

		for tick := range 4 {
			inputs := make([]CohortSampleInput, 0, len(symbols))

			for symbolIndex, symbol := range symbols {
				inputs = append(inputs, cohortSampleTicker(
					symbol,
					100+float64(tick*symbolIndex)+float64(tick),
					base.Add(time.Duration(tick)*time.Second),
				))
			}

			frames, err := sample.MeasureMany(inputs)
			So(err, ShouldBeNil)

			if tick == 3 {
				Convey("MeasureMany emits a frame per ready symbol", func() {
					So(len(frames), ShouldBeGreaterThanOrEqualTo, 1)

					for _, frame := range frames {
						So(frame.Inputs, ShouldResemble, equation.CohortInputKeys)
						So(frame.Features[0], ShouldBeGreaterThanOrEqualTo, 2)
					}
				})
			}
		}
	})
}

func TestPriceAtCohortForwardFills(testingTB *testing.T) {
	Convey("priceAtCohort uses the last price at or before the cutoff", testingTB, func() {
		state := &cohortSymbol{
			times:  []int64{1_000, 2_000, 3_000},
			prices: []float64{10, 11, 12},
		}

		price, ok := priceAtCohort(state, 2_500)
		So(ok, ShouldBeTrue)
		So(price, ShouldEqual, 11)

		price, ok = priceAtCohort(state, 500)
		So(ok, ShouldBeFalse)
		So(price, ShouldEqual, 0)

		price, ok = priceAtCohort(state, 3_000)
		So(ok, ShouldBeTrue)
		So(price, ShouldEqual, 12)
	})
}

func TestCohortSampleMixedCadenceFlatPrintsAndPerPeerBoard(testingTB *testing.T) {
	Convey("Given mixed high-frequency peers and slower target altcoin with flat prints", testingTB, func() {
		sample := NewCohortSample(CohortSampleConfig{BarInterval: 10 * time.Second})
		cohort := equation.NewCohort()
		base := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

		btcPx, solPx, ethPx, altPx, lagPx := 100.0, 20.0, 50.0, 10.0, 30.0
		// BTC, SOL, and ALT share market-wide 30s impulse waves (bar%3 == 2), while
		// ALT prints flat on the remaining 2/3 of bars so median(|r|) == 0 without mean fallback.
		for bar := range 20 {
			impulse := 0.0
			if bar%3 == 2 {
				impulse = 1.0
			}
			btcPx *= 1 + 0.002 + 0.012*impulse
			solPx *= 1 + 0.002 + 0.015*impulse
			ethPx *= 1 + 0.001 + 0.003*float64(bar%2)
			altPx *= 1 + 0.04*impulse
			lagPx *= 1 - 0.003*impulse

			for sub := range 5 {
				ts := base.Add(time.Duration(bar)*10*time.Second + time.Duration(sub)*time.Second)
				_, _, err := sample.Measure(cohortSampleTicker("BTC/USD", btcPx, ts))
				So(err, ShouldBeNil)
				_, _, err = sample.Measure(cohortSampleTicker("SOL/USD", solPx, ts))
				So(err, ShouldBeNil)
				_, _, err = sample.Measure(cohortSampleTicker("ETH/USD", ethPx, ts))
				So(err, ShouldBeNil)
			}

			tsBar := base.Add(time.Duration(bar) * 10 * time.Second)
			_, _, err := sample.Measure(cohortSampleTicker("LEADER/USD", altPx, tsBar))
			So(err, ShouldBeNil)
			_, _, err = sample.Measure(cohortSampleTicker("LAGGARD/USD", lagPx, tsBar))
			So(err, ShouldBeNil)
		}

		frames, err := sample.EmitMany([]string{"LEADER/USD", "LAGGARD/USD"})
		So(err, ShouldBeNil)

		leaderFrame, ok := frames["LEADER/USD"]
		So(ok, ShouldBeTrue)
		// peerCorrelations count is bounded by peer count (5), not P*(P-1)/2 (10).
		So(leaderFrame.Features[2], ShouldBeLessThanOrEqualTo, 5)

		out, err := cohort.Measure(leaderFrame)
		So(err, ShouldBeNil)
		So(out.Eligible, ShouldBeTrue)
		So(out.HerdScore, ShouldBeGreaterThan, 0)
		So(out.PeakScore, ShouldBeGreaterThan, 0)
	})
}

func BenchmarkCohortSample(testingTB *testing.B) {
	sample := NewCohortSample()
	base := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	symbols := []string{"ALPHA/USD", "BETA/USD", "GAMMA/USD", "DELTA/USD"}

	for tick := range 8 {
		for symbolIndex, symbol := range symbols {
			_, _, _ = sample.Measure(cohortSampleTicker(
				symbol,
				100+float64(tick)+float64(symbolIndex),
				base.Add(time.Duration(tick)*time.Second),
			))
		}
	}

	testingTB.ReportAllocs()
	testingTB.ResetTimer()

	for tick := range testingTB.N {
		symbol := symbols[tick%len(symbols)]
		_, _, _ = sample.Measure(cohortSampleTicker(
			symbol,
			100+float64(tick%97),
			base.Add(time.Duration(tick)*time.Second),
		))
	}
}
