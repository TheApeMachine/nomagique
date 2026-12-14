package algorithm

import (
	"math"
	"sync"
	"time"

	"github.com/theapemachine/errnie"
	"github.com/theapemachine/nomagique/equation"
	"github.com/theapemachine/nomagique/statistic"
)

const (
	convictionMinPeers         = 2
	defaultSurgeGate           = 0.35
	defaultConvictionWindow    = 5 * time.Minute
	defaultConvictionFreshness = 2 * time.Minute
	convictionBuckets          = 60
)

/*
ConvictionSampleConfig sets rolling horizon, peer freshness, and surge gate.
*/
type ConvictionSampleConfig struct {
	Window         time.Duration
	Freshness      time.Duration
	SurgeThreshold float64
}

/*
ConvictionSample turns symbol price streams into Conviction inputs.
*/
type ConvictionSample struct {
	config  ConvictionSampleConfig
	symbols *sync.Map
}

/*
ConvictionSampleInput is one observed ticker price.
*/
type ConvictionSampleInput struct {
	Symbol string
	Price  float64
	At     time.Time
}

type convictionPoint struct {
	at    time.Time
	price float64
}

/*
convictionSymbol holds per-symbol sampling state that feeds equation Measure and Map outputs into resonance features.
*/
type convictionSymbol struct {
	mu      sync.Mutex
	last    float64
	at      time.Time
	change  float64
	ready   bool
	cadence time.Duration
	points  []convictionPoint
}

/*
NewConvictionSample returns a board-breadth conviction sampler.
*/
func NewConvictionSample(config ...ConvictionSampleConfig) *ConvictionSample {
	return &ConvictionSample{
		config:  convictionSampleConfig(config),
		symbols: &sync.Map{},
	}
}

func convictionSampleConfig(configs []ConvictionSampleConfig) ConvictionSampleConfig {
	resolved := ConvictionSampleConfig{
		Window:         defaultConvictionWindow,
		Freshness:      defaultConvictionFreshness,
		SurgeThreshold: defaultSurgeGate,
	}

	if len(configs) == 0 {
		return resolved
	}

	cfg := configs[0]
	if cfg.Window > 0 {
		resolved.Window = cfg.Window
	}
	if cfg.Freshness > 0 {
		resolved.Freshness = cfg.Freshness
	}
	if cfg.SurgeThreshold > 0 {
		resolved.SurgeThreshold = math.Min(1, cfg.SurgeThreshold)
	}

	return resolved
}

/*
Measure observes one price and emits conviction input once a peer cohort exists.
*/
func (sample *ConvictionSample) Measure(
	input ConvictionSampleInput,
) (equation.ConvictionInput, bool, error) {
	if input.Symbol == "" || input.Price <= 0 || input.At.IsZero() {
		return equation.ConvictionInput{}, false, errnie.Error(errnie.Err(
			errnie.Validation,
			"conviction-sample: symbol, positive price, and timestamp required",
			nil,
		))
	}

	if math.IsNaN(input.Price) || math.IsInf(input.Price, 0) {
		return equation.ConvictionInput{}, false, errnie.Error(errnie.Err(
			errnie.Validation,
			"conviction-sample: price is non-finite",
			nil,
		))
	}

	symbol := sample.symbol(input.Symbol)
	symbol.mu.Lock()

	if !symbol.at.IsZero() && !input.At.After(symbol.at) {
		symbol.mu.Unlock()
		return equation.ConvictionInput{}, false, nil
	}

	if len(symbol.points) == 0 {
		symbol.points = append(symbol.points, convictionPoint{at: input.At, price: input.Price})
		symbol.last = input.Price
		symbol.at = input.At
		symbol.mu.Unlock()
		return equation.ConvictionInput{}, false, nil
	}

	step := max(time.Second, sample.config.Window/convictionBuckets)
	bucket := input.At.UnixNano() / int64(step)
	lastIdx := len(symbol.points) - 1
	lastBucket := symbol.points[lastIdx].at.UnixNano() / int64(step)

	if lastIdx > 0 && bucket == lastBucket {
		symbol.points[lastIdx] = convictionPoint{at: input.At, price: input.Price}
	}
	if lastIdx == 0 || bucket != lastBucket {
		symbol.points = append(symbol.points, convictionPoint{at: input.At, price: input.Price})
	}

	cutoff := input.At.Add(-sample.config.Window)
	for len(symbol.points) > 2 && !symbol.points[1].at.After(cutoff) {
		symbol.points = symbol.points[1:]
	}

	symbol.change = math.Log(input.Price / symbol.points[0].price)
	symbol.cadence = input.At.Sub(symbol.at)
	symbol.ready = true
	symbol.last = input.Price
	symbol.at = input.At
	change := symbol.change
	symbol.mu.Unlock()

	stats, ok := sample.statistics()
	if !ok {
		return equation.ConvictionInput{}, false, nil
	}

	return equation.ConvictionInput{
		Breadth:         stats.breadth,
		Change:          change,
		SurgeThreshold:  stats.surgeThreshold,
		ChangeThreshold: stats.changeThreshold,
		Leader:          stats.leader == input.Symbol && stats.leaderMagnitude > 0,
	}, true, nil
}

/*
convictionStats holds per-symbol sampling state that feeds equation Measure and Map outputs into resonance features.
*/
type convictionStats struct {
	leader          string
	leaderMagnitude float64
	breadth         float64
	surgeThreshold  float64
	changeThreshold float64
}

/*
(…).statistics supports algorithm sampling that supplies equation inputs symm maps into runtime.Envelope.
*/
func (sample *ConvictionSample) statistics() (convictionStats, bool) {
	type peer struct {
		symbol  string
		change  float64
		at      time.Time
		cadence time.Duration
	}

	peers := make([]peer, 0)
	latest := time.Time{}

	sample.symbols.Range(func(key, untyped any) bool {
		state := untyped.(*convictionSymbol)
		state.mu.Lock()
		defer state.mu.Unlock()

		if !state.ready {
			return true
		}

		if state.at.After(latest) {
			latest = state.at
		}

		peers = append(peers, peer{
			symbol:  key.(string),
			change:  state.change,
			at:      state.at,
			cadence: state.cadence,
		})

		return true
	})

	if len(peers) < convictionMinPeers {
		return convictionStats{}, false
	}

	alive := make([]peer, 0, len(peers))
	for _, peer := range peers {
		limit := sample.config.Freshness

		if peer.cadence > limit {
			limit = peer.cadence
		}

		if latest.Sub(peer.at) > limit {
			continue
		}

		alive = append(alive, peer)
	}

	if len(alive) < convictionMinPeers {
		return convictionStats{}, false
	}

	stats := convictionStats{surgeThreshold: sample.config.SurgeThreshold}
	advances, declines := 0, 0
	magnitudes := make([]float64, 0, len(alive))

	for _, peer := range alive {
		magnitude := math.Abs(peer.change)
		magnitudes = append(magnitudes, magnitude)

		if peer.change > 0 {
			advances++
		}
		if peer.change < 0 {
			declines++
		}
		if magnitude > stats.leaderMagnitude {
			stats.leader = peer.symbol
			stats.leaderMagnitude = magnitude
		}
	}

	stats.breadth = float64(advances-declines) / float64(len(alive))

	if medianMagnitude, ok := statistic.MedianOf(magnitudes); ok && medianMagnitude > 0 {
		stats.changeThreshold = medianMagnitude
	}

	return stats, true
}

/*
(…).symbol supports algorithm sampling that supplies equation inputs symm maps into runtime.Envelope.
*/
func (sample *ConvictionSample) symbol(name string) *convictionSymbol {
	if existing, ok := sample.symbols.Load(name); ok {
		return existing.(*convictionSymbol)
	}

	created := &convictionSymbol{}
	actual, _ := sample.symbols.LoadOrStore(name, created)
	return actual.(*convictionSymbol)
}
