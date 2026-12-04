package algorithm

import (
	"math"
	"sort"

	"github.com/theapemachine/nomagique/statistic"
	"gonum.org/v1/gonum/stat"
)

/*
pairCorrelationCohort computes Pearson correlation on forward-filled bar returns
with Hayashi-Yoshida covariance fallback when grid alignment is incomplete.
*/
func pairCorrelationCohort(
	left *cohortSymbol,
	right *cohortSymbol,
	gridInterval int64,
	windowStart int64,
	currentTime int64,
	window int,
) (float64, bool) {
	leftGrid := gridReturnsCohort(left, gridInterval, windowStart, window)
	rightGrid := gridReturnsCohort(right, gridInterval, windowStart, window)

	if len(leftGrid) == window && len(rightGrid) == window {
		if correlation, ok := pearsonCohort(leftGrid, rightGrid); ok {
			return correlation, true
		}
	}

	return hayashiYoshidaCohort(
		returnIntervalsCohort(left, windowStart, currentTime),
		returnIntervalsCohort(right, windowStart, currentTime),
	)
}

func gridReturnsCohort(
	symbolState *cohortSymbol,
	gridInterval int64,
	windowStart int64,
	window int,
) []float64 {
	if symbolState == nil ||
		len(symbolState.prices) == 0 ||
		gridInterval <= 0 ||
		window < cohortMinimumWindow {
		return nil
	}

	prices := make([]float64, 0, window+1)

	for index := 0; index <= window; index++ {
		cutoff := windowStart + int64(index)*gridInterval
		price, ok := priceAtCohort(symbolState, cutoff)

		if !ok {
			return nil
		}

		prices = append(prices, price)
	}

	return logReturnsCohort(prices)
}

func pearsonCohort(left, right []float64) (float64, bool) {
	if len(left) != len(right) || len(left) < cohortMinimumWindow {
		return 0, false
	}

	meanLeft := stat.Mean(left, nil)
	meanRight := stat.Mean(right, nil)
	var leftVariance float64
	var rightVariance float64
	var covariance float64

	for index := range left {
		leftDelta := left[index] - meanLeft
		rightDelta := right[index] - meanRight

		leftVariance += leftDelta * leftDelta
		rightVariance += rightDelta * rightDelta
		covariance += leftDelta * rightDelta
	}

	if leftVariance <= 0 || rightVariance <= 0 {
		return 0, false
	}

	correlation := covariance / math.Sqrt(leftVariance*rightVariance)

	if math.IsNaN(correlation) || math.IsInf(correlation, 0) {
		return 0, false
	}

	return math.Max(-1, math.Min(1, correlation)), true
}

/*
priceAtCohort forward-fills the last observed price at or before timestamp.
Synthetic grid cutoffs almost never equal exchange trade times.
*/
func priceAtCohort(symbolState *cohortSymbol, timestamp int64) (float64, bool) {
	if symbolState == nil || len(symbolState.times) == 0 {
		return 0, false
	}

	var price float64
	found := false

	for index, observed := range symbolState.times {
		if observed > timestamp {
			break
		}

		if index >= len(symbolState.prices) {
			continue
		}

		candidate := symbolState.prices[index]

		if candidate <= 0 {
			continue
		}

		price = candidate
		found = true
	}

	return price, found
}

func cohortFeatures(
	window int,
	barSpacingSeconds float64,
	energy float64,
	pairCorrelations, peerCorrelations, peerEnergies []float64,
) []float64 {
	features := []float64{
		float64(window),
		float64(len(pairCorrelations)),
		float64(len(peerCorrelations)),
		float64(len(peerEnergies)),
		barSpacingSeconds,
		energy,
	}

	features = append(features, pairCorrelations...)
	features = append(features, peerCorrelations...)
	features = append(features, peerEnergies...)

	return features
}

func appendRingInt64(values []int64, value int64, capacity int) []int64 {
	values = append(values, value)

	if len(values) <= capacity {
		return values
	}

	return values[len(values)-capacity:]
}

func logReturnsCohort(prices []float64) []float64 {
	if len(prices) < 2 {
		return nil
	}

	returns := make([]float64, 0, len(prices)-1)

	for index := 1; index < len(prices); index++ {
		if prices[index-1] <= 0 || prices[index] <= 0 {
			continue
		}

		returns = append(returns, math.Log(prices[index]/prices[index-1]))
	}

	return returns
}

type cohortReturnInterval struct {
	start int64
	end   int64
	value float64
}

func returnIntervalsCohort(
	symbolState *cohortSymbol,
	windowStart int64,
	currentTime int64,
) []cohortReturnInterval {
	if symbolState == nil || len(symbolState.times) < 2 {
		return nil
	}

	intervals := make([]cohortReturnInterval, 0, len(symbolState.times)-1)

	for index := 1; index < len(symbolState.times); index++ {
		start := symbolState.times[index-1]
		end := symbolState.times[index]

		if end <= windowStart || start >= currentTime || end <= start {
			continue
		}

		previous := symbolState.prices[index-1]
		current := symbolState.prices[index]

		if previous <= 0 || current <= 0 {
			continue
		}

		intervals = append(intervals, cohortReturnInterval{
			start: start,
			end:   end,
			value: math.Log(current / previous),
		})
	}

	return intervals
}

func hayashiYoshidaCohort(
	left []cohortReturnInterval,
	right []cohortReturnInterval,
) (float64, bool) {
	if len(left) == 0 || len(right) == 0 {
		return 0, false
	}

	covariance := 0.0
	leftVariance := 0.0
	rightVariance := 0.0

	for _, interval := range left {
		leftVariance += interval.value * interval.value
	}

	for _, interval := range right {
		rightVariance += interval.value * interval.value
	}

	if leftVariance <= 0 || rightVariance <= 0 {
		return 0, false
	}

	for _, leftInterval := range left {
		for _, rightInterval := range right {
			if leftInterval.start < rightInterval.end &&
				rightInterval.start < leftInterval.end {
				covariance += leftInterval.value * rightInterval.value
			}
		}
	}

	correlation := covariance / math.Sqrt(leftVariance*rightVariance)

	if math.IsNaN(correlation) || math.IsInf(correlation, 0) {
		return 0, false
	}

	return math.Max(-1, math.Min(1, correlation)), true
}

/*
medianAbsoluteIntervalsCohort returns median(|r|) when active bars dominate, falling
back to mean(|r|) so same-price multi-fill sweeps do not zero out energy.
*/
func medianAbsoluteIntervalsCohort(intervals []cohortReturnInterval) float64 {
	if len(intervals) == 0 {
		return 0
	}

	absValues := make([]float64, 0, len(intervals))
	sum := 0.0

	for _, interval := range intervals {
		absVal := math.Abs(interval.value)
		absValues = append(absValues, absVal)
		sum += absVal
	}

	if median, ok := statistic.MedianOf(absValues); ok && median > 0 {
		return median
	}

	return sum / float64(len(absValues))
}

/*
peerCorrelationQuantile matches equation.Cohort's LinInterp median quantile so
peerCorrelations and target correlation sit on the exact same estimator.
*/
func peerCorrelationQuantile(values []float64) (float64, bool) {
	if len(values) == 0 {
		return 0, false
	}

	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return stat.Quantile(0.5, stat.LinInterp, sorted, nil), true
}
