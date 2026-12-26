// Package forecast provides deterministic, pure-Go forecasting and plan
// critical-path simulation matching Custd's measurement DTO contracts.
package forecast

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"time"
)

// Supported forecast method slugs matching Custd's APP_FORECAST_METHODS.
const (
	MethodBayesianLinear = "bayesian_linear_regression"
	MethodSeasonal7Day   = "seasonal_7_day"
	MethodBootstrapRate  = "bootstrap_rate"
	MethodMonteCarlo     = "monte_carlo"
	MethodStorageRunway  = "storage_runway"
	MethodBetaBinomial   = "beta_binomial"
)

// Supported project kinds.
const (
	KindDeadlineForecast = "deadline_forecast"
	KindRunwayForecast   = "runway_forecast"
)

// Supported target completion directions.
const (
	DirectionIncrease = "increase"
	DirectionDecrease = "decrease"
)

// Forecast result status values.
const (
	StatusOK               = "ok"
	StatusCompleted        = "completed"
	StatusInsufficientData = "insufficient_data"
	StatusStalled          = "stalled"
)

// Warning codes matching Custd's measurement warning catalogue.
const (
	WarningSparseData            = "sparse_data"
	WarningNoFalseETA            = "no_false_eta"
	WarningNonPositiveTrend      = "non_positive_trend"
	WarningObservationsTruncated = "observations_truncated"
)

const (
	// MinObservations is the minimum number of measurements required before
	// computing a completion interval.
	MinObservations = 3
	// MaxObservations caps per-run observation inputs to keep memory and CPU bounded.
	MaxObservations = 10000
	// DefaultSimulations is used when Simulations is zero.
	DefaultSimulations = 2000
	// MaxSimulations bounds per-run simulation count.
	MaxSimulations = 10000
	// HistogramBinCount is the number of equal-width arrival histogram bins.
	HistogramBinCount = 20
	// IntervalConfidence is the share of draws inside the completion interval.
	IntervalConfidence = 0.9
	// PosteriorLineLimit bounds the posterior trajectories retained for display.
	PosteriorLineLimit = 20
	// PosteriorLinePoints is the number of points sampled along each trajectory.
	PosteriorLinePoints = 25
	// MaxHorizonDays bounds forward arrival search (10 years).
	MaxHorizonDays = 3650

	daysPerWeek            = 7
	weakPriorPrecision     = 1e-6
	weakNoisePrior         = 1e-3
	seasonalPriorPrecision = 0.01
	minRegressionScale     = 1e-12
	neverFractionWarning   = 0.05
	hoursPerDay            = 24.0
)

// Typed errors returned by Run.
var (
	ErrInvalidMethod      = errors.New("forecast: unsupported forecast method")
	ErrInvalidKind        = errors.New("forecast: unsupported project kind")
	ErrInvalidDirection   = errors.New("forecast: invalid target direction")
	ErrInvalidSimulations = errors.New("forecast: simulations must be between 1 and 10000")
	ErrNonFiniteValue     = errors.New("forecast: values must be finite numbers")
)

var validMethods = map[string]bool{
	MethodBayesianLinear: true,
	MethodSeasonal7Day:   true,
	MethodBootstrapRate:  true,
	MethodMonteCarlo:     true,
	MethodStorageRunway:  true,
	MethodBetaBinomial:   true,
}

// Observation is a single timestamped numeric measurement.
type Observation struct {
	ObservedAt time.Time `json:"observedAt"`
	Value      float64   `json:"value"`
}

// Target describes the value and direction a counter must reach.
type Target struct {
	UUID      string  `json:"uuid"`
	Value     float64 `json:"value"`
	Direction string  `json:"direction"`
}

// ProjectInput is the typed input to Run.
type ProjectInput struct {
	Kind           string        `json:"kind"`
	Method         string        `json:"method"`
	ForecastFrom   *time.Time    `json:"forecastFrom,omitempty"`
	DeliveryTarget *time.Time    `json:"deliveryTarget,omitempty"`
	Observations   []Observation `json:"observations"`
	Target         Target        `json:"target"`
	Seed           int64         `json:"seed"`
	Simulations    int           `json:"simulations"`
}

// Warning carries a canonical warning code and human-readable message.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Percentiles holds completion date percentiles when those draws arrive.
type Percentiles struct {
	P10 *time.Time `json:"p10,omitempty"`
	P25 *time.Time `json:"p25,omitempty"`
	P50 *time.Time `json:"p50,omitempty"`
	P75 *time.Time `json:"p75,omitempty"`
	P85 *time.Time `json:"p85,omitempty"`
	P90 *time.Time `json:"p90,omitempty"`
	P95 *time.Time `json:"p95,omitempty"`
}

// RemainingDays holds remaining duration percentiles in days from the anchor.
type RemainingDays struct {
	P10 *float64 `json:"p10,omitempty"`
	P25 *float64 `json:"p25,omitempty"`
	P50 *float64 `json:"p50,omitempty"`
	P75 *float64 `json:"p75,omitempty"`
	P85 *float64 `json:"p85,omitempty"`
	P90 *float64 `json:"p90,omitempty"`
	P95 *float64 `json:"p95,omitempty"`
}

// TimeInterval is a closed time range.
type TimeInterval struct {
	Lower time.Time `json:"lower"`
	Upper time.Time `json:"upper"`
}

// HistogramBin counts arriving draws inside [Start, End).
type HistogramBin struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Count int       `json:"count"`
}

// ArrivalHistogram summarises arrival dates and non-arriving draws.
type ArrivalHistogram struct {
	Bins       []HistogramBin `json:"bins"`
	NeverCount int            `json:"neverCount"`
}

// PosteriorPoint is one timestamped value along a projected draw trajectory.
type PosteriorPoint struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// PosteriorLine is one sampled trajectory projected forward from the anchor.
type PosteriorLine struct {
	Points []PosteriorPoint `json:"points"`
}

// RunResult is the deterministic output of Run.
type RunResult struct {
	Method             string            `json:"method"`
	Kind               string            `json:"kind"`
	Status             string            `json:"status"`
	GeneratedAt        time.Time         `json:"generatedAt"`
	ForecastFrom       *time.Time        `json:"forecastFrom,omitempty"`
	InputCount         int               `json:"inputCount"`
	Percentiles        Percentiles       `json:"percentiles"`
	RemainingDays      RemainingDays     `json:"remainingDays"`
	CompletionInterval *TimeInterval     `json:"completionInterval,omitempty"`
	ProbabilityOnTime  *float64          `json:"probabilityOnTime,omitempty"`
	ArrivalHistogram   *ArrivalHistogram `json:"arrivalHistogram,omitempty"`
	PosteriorLines     []PosteriorLine   `json:"posteriorLines,omitempty"`
	RatePerDay         float64           `json:"ratePerDay"`
	RemainingWork      float64           `json:"remainingWork"`
	NeverFraction      float64           `json:"neverFraction"`
	Warnings           []Warning         `json:"warnings,omitempty"`
}

type normalizedInput struct {
	method         string
	kind           string
	direction      string
	forecastFrom   *time.Time
	deliveryTarget *time.Time
	observations   []Observation
	truncated      bool
	targetValue    float64
	seed           int64
	simulations    int
}

// Run computes a deterministic seeded forecast for a project's observations.
func Run(input ProjectInput) (RunResult, error) {
	norm, err := normalizeInput(input)
	if err != nil {
		return RunResult{}, err
	}
	result := baseResult(norm)
	if len(norm.observations) < MinObservations {
		result.Status = StatusInsufficientData
		result.Warnings = sparseWarnings()
		return result, nil
	}
	anchor := norm.observations[len(norm.observations)-1]
	if result.RemainingWork == 0 {
		return completedResult(result, norm, anchor), nil
	}
	draws, ratePerDay, lines, err := runSimulation(norm, anchor)
	if err != nil {
		return RunResult{}, err
	}
	result.RatePerDay = ratePerDay
	result.PosteriorLines = lines
	summariseDraws(&result, anchor.ObservedAt, draws, norm.deliveryTarget)
	return result, nil
}

func normalizeInput(input ProjectInput) (normalizedInput, error) {
	method := input.Method
	if method == "" {
		method = MethodBayesianLinear
	}
	if !validMethods[method] {
		return normalizedInput{}, fmt.Errorf("%w: %q", ErrInvalidMethod, method)
	}
	kind, err := resolveKind(input.Kind, method)
	if err != nil {
		return normalizedInput{}, err
	}
	sims := input.Simulations
	if sims == 0 {
		sims = DefaultSimulations
	}
	if sims < 1 || sims > MaxSimulations {
		return normalizedInput{}, fmt.Errorf("%w: got %d", ErrInvalidSimulations, sims)
	}
	if isInvalidFloat(input.Target.Value) {
		return normalizedInput{}, fmt.Errorf("%w: target value", ErrNonFiniteValue)
	}
	obs, truncated, err := filterAndSortObservations(input.Observations, input.ForecastFrom)
	if err != nil {
		return normalizedInput{}, err
	}
	dir, err := resolveDirection(input.Target.Direction, kind, obs, input.Target.Value)
	if err != nil {
		return normalizedInput{}, err
	}
	return normalizedInput{
		method:         method,
		kind:           kind,
		direction:      dir,
		forecastFrom:   input.ForecastFrom,
		deliveryTarget: input.DeliveryTarget,
		observations:   obs,
		truncated:      truncated,
		targetValue:    input.Target.Value,
		seed:           input.Seed,
		simulations:    sims,
	}, nil
}

func resolveKind(kind, method string) (string, error) {
	if kind == "" {
		if method == MethodStorageRunway {
			return KindRunwayForecast, nil
		}
		return KindDeadlineForecast, nil
	}
	if kind != KindDeadlineForecast && kind != KindRunwayForecast {
		return "", fmt.Errorf("%w: %q", ErrInvalidKind, kind)
	}
	return kind, nil
}

func resolveDirection(dir, kind string, obs []Observation, target float64) (string, error) {
	if dir != "" {
		if dir != DirectionIncrease && dir != DirectionDecrease {
			return "", fmt.Errorf("%w: %q", ErrInvalidDirection, dir)
		}
		return dir, nil
	}
	if kind == KindRunwayForecast {
		return DirectionDecrease, nil
	}
	if len(obs) > 0 && target < obs[0].Value {
		return DirectionDecrease, nil
	}
	return DirectionIncrease, nil
}

func filterAndSortObservations(raw []Observation, from *time.Time) ([]Observation, bool, error) {
	obs := make([]Observation, 0, min(len(raw), MaxObservations))
	for _, point := range raw {
		if isInvalidFloat(point.Value) {
			return nil, false, fmt.Errorf("%w: observation value", ErrNonFiniteValue)
		}
		if from != nil && point.ObservedAt.Before(*from) {
			continue
		}
		obs = append(obs, Observation{ObservedAt: point.ObservedAt.UTC(), Value: point.Value})
	}
	slices.SortStableFunc(obs, func(a, b Observation) int {
		return a.ObservedAt.Compare(b.ObservedAt)
	})
	truncated := false
	if len(obs) > MaxObservations {
		obs = obs[len(obs)-MaxObservations:]
		truncated = true
	}
	return obs, truncated, nil
}

func baseResult(norm normalizedInput) RunResult {
	var generatedAt time.Time
	remaining := math.Abs(norm.targetValue)
	if len(norm.observations) > 0 {
		latest := norm.observations[len(norm.observations)-1]
		generatedAt = latest.ObservedAt
		remaining = computeRemainingWork(latest.Value, norm.targetValue, norm.direction)
	}
	res := RunResult{
		Method:        norm.method,
		Kind:          norm.kind,
		GeneratedAt:   generatedAt,
		ForecastFrom:  norm.forecastFrom,
		InputCount:    len(norm.observations),
		RemainingWork: remaining,
	}
	if norm.truncated {
		res.Warnings = append(res.Warnings, Warning{
			Code:    WarningObservationsTruncated,
			Message: fmt.Sprintf("only the newest %d observations were used", MaxObservations),
		})
	}
	return res
}

func computeRemainingWork(current, target float64, direction string) float64 {
	if direction == DirectionDecrease {
		return max(0, current-target)
	}
	return max(0, target-current)
}

func sparseWarnings() []Warning {
	return []Warning{
		{Code: WarningSparseData, Message: "at least 3 observations are required for a forecast"},
		{Code: WarningNoFalseETA, Message: "ETA withheld until enough history exists"},
	}
}

func completedResult(result RunResult, norm normalizedInput, anchor Observation) RunResult {
	result.Status = StatusCompleted
	draws := make([]float64, norm.simulations)
	summariseDraws(&result, anchor.ObservedAt, draws, norm.deliveryTarget)
	return result
}

func runSimulation(norm normalizedInput, anchor Observation) ([]float64, float64, []PosteriorLine, error) {
	rng := newSeededRNG(norm.seed)
	if norm.method == MethodBayesianLinear || norm.method == MethodSeasonal7Day {
		return simulateRegression(norm, anchor, rng)
	}
	return simulateRateDraws(norm, anchor, rng)
}

func simulateRegression(norm normalizedInput, anchor Observation, rng *rand.Rand) ([]float64, float64, []PosteriorLine, error) {
	model := newCounterModel(norm.method)
	features, values := buildRegressionRows(model, norm.observations)
	posterior, err := fitModelPosterior(model, features, values)
	if err != nil {
		return nil, 0, nil, err
	}
	factor, err := cholesky(posterior.covariance)
	if err != nil {
		return nil, 0, nil, err
	}
	draws, kept := sampleRegressionArrivals(model, posterior, factor, anchor, norm, rng)
	ratePerDay := model.meanRatePerDay(posterior.mean)
	sorted := append([]float64(nil), draws...)
	sort.Float64s(sorted)
	lines := buildRegressionLines(model, anchor, kept, sorted, norm.deliveryTarget)
	return draws, ratePerDay, lines, nil
}

func sampleRegressionArrivals(
	model counterModel,
	posterior regressionPosterior,
	factor [][]float64,
	anchor Observation,
	norm normalizedInput,
	rng *rand.Rand,
) ([]float64, [][]float64) {
	rising := norm.direction == DirectionIncrease
	draws := make([]float64, norm.simulations)
	kept := make([][]float64, 0, min(PosteriorLineLimit, norm.simulations))
	for i := range norm.simulations {
		coeffs := drawPosteriorCoefficients(posterior, factor, rng)
		days, ok := model.arrivalDays(coeffs, anchor, norm.targetValue, rising)
		if !ok {
			days = math.Inf(1)
		}
		draws[i] = days
		if i < PosteriorLineLimit {
			kept = append(kept, coeffs)
		}
	}
	return draws, kept
}

func simulateRateDraws(norm normalizedInput, anchor Observation, rng *rand.Rand) ([]float64, float64, []PosteriorLine, error) {
	rates := intervalRates(norm.observations)
	if len(rates) == 0 {
		draws := infiniteDraws(norm.simulations)
		return draws, 0, nil, nil
	}
	meanRate := meanFloat(rates)
	remaining := computeRemainingWork(anchor.Value, norm.targetValue, norm.direction)
	rising := norm.direction == DirectionIncrease
	draws := make([]float64, norm.simulations)
	sampledRates := make([]float64, 0, min(PosteriorLineLimit, norm.simulations))
	for i := range norm.simulations {
		rate := sampleRate(norm.method, rates, meanRate, rng)
		draws[i] = arrivalFromRate(remaining, rate, rising)
		if i < PosteriorLineLimit {
			sampledRates = append(sampledRates, rate)
		}
	}
	sorted := append([]float64(nil), draws...)
	sort.Float64s(sorted)
	lines := buildLinearLines(anchor, sampledRates, sorted, norm.deliveryTarget)
	return draws, meanRate, lines, nil
}

func intervalRates(obs []Observation) []float64 {
	rates := make([]float64, 0, len(obs)-1)
	for i := 1; i < len(obs); i++ {
		days := obs[i].ObservedAt.Sub(obs[i-1].ObservedAt).Hours() / hoursPerDay
		if days <= 0 {
			continue
		}
		rates = append(rates, (obs[i].Value-obs[i-1].Value)/days)
	}
	return rates
}

func sampleRate(method string, rates []float64, meanRate float64, rng *rand.Rand) float64 {
	if method == MethodBootstrapRate || method == MethodStorageRunway {
		total := 0.0
		for range len(rates) {
			total += rates[rng.IntN(len(rates))]
		}
		return total / float64(len(rates))
	}
	stdErr := sampleStdErr(rates, meanRate)
	return meanRate + stdErr*rng.NormFloat64()
}

func arrivalFromRate(remaining, rate float64, rising bool) float64 {
	progress := rate
	if !rising {
		progress = -rate
	}
	if progress <= 0 {
		return math.Inf(1)
	}
	days := remaining / progress
	if days > MaxHorizonDays {
		return math.Inf(1)
	}
	return days
}

func summariseDraws(result *RunResult, anchor time.Time, draws []float64, deadline *time.Time) {
	sorted := append([]float64(nil), draws...)
	sort.Float64s(sorted)
	result.NeverFraction = float64(countInfinite(sorted)) / float64(len(sorted))
	result.Percentiles, result.RemainingDays = buildPercentiles(anchor, sorted)
	result.CompletionInterval = buildInterval(anchor, sorted)
	result.ProbabilityOnTime = probabilityOnTime(anchor, sorted, deadline)
	result.ArrivalHistogram = buildHistogram(anchor, sorted)
	if result.Status == StatusCompleted {
		return
	}
	applyTrendWarnings(result)
}

func applyTrendWarnings(result *RunResult) {
	result.Status = StatusOK
	if result.NeverFraction > neverFractionWarning {
		result.Warnings = append(result.Warnings, Warning{
			Code:    WarningNoFalseETA,
			Message: "some posterior draws never reach the target, so the completion date is not bounded",
		})
	}
	if result.NeverFraction > 0.5 {
		result.Status = StatusStalled
		result.Warnings = append(result.Warnings, Warning{
			Code:    WarningNonPositiveTrend,
			Message: "the trend is not moving toward the target",
		})
	}
}

func buildPercentiles(anchor time.Time, sorted []float64) (Percentiles, RemainingDays) {
	var p Percentiles
	var r RemainingDays
	assign := func(q float64, dstTime **time.Time, dstDays **float64) {
		days, ok := sortedQuantile(sorted, q)
		if !ok {
			return
		}
		at := daysAfter(anchor, days)
		d := days
		*dstTime = &at
		*dstDays = &d
	}
	assign(0.10, &p.P10, &r.P10)
	assign(0.25, &p.P25, &r.P25)
	assign(0.50, &p.P50, &r.P50)
	assign(0.75, &p.P75, &r.P75)
	assign(0.85, &p.P85, &r.P85)
	assign(0.90, &p.P90, &r.P90)
	assign(0.95, &p.P95, &r.P95)
	return p, r
}

func buildInterval(anchor time.Time, sorted []float64) *TimeInterval {
	low, lowOK := sortedQuantile(sorted, (1-IntervalConfidence)/2)
	high, highOK := sortedQuantile(sorted, (1+IntervalConfidence)/2)
	if !lowOK || !highOK {
		return nil
	}
	return &TimeInterval{Lower: daysAfter(anchor, low), Upper: daysAfter(anchor, high)}
}

func sortedQuantile(sorted []float64, percentile float64) (float64, bool) {
	if len(sorted) == 0 {
		return 0, false
	}
	pos := percentile * float64(len(sorted)-1)
	low, high := int(math.Floor(pos)), int(math.Ceil(pos))
	if math.IsInf(sorted[high], 1) {
		return 0, false
	}
	weight := pos - float64(low)
	return sorted[low]*(1-weight) + sorted[high]*weight, true
}

func countInfinite(sorted []float64) int {
	return len(sorted) - sort.Search(len(sorted), func(i int) bool { return math.IsInf(sorted[i], 1) })
}

func probabilityOnTime(anchor time.Time, sorted []float64, deadline *time.Time) *float64 {
	if deadline == nil || len(sorted) == 0 {
		return nil
	}
	limit := deadline.Sub(anchor).Hours() / hoursPerDay
	reached := sort.Search(len(sorted), func(i int) bool { return sorted[i] > limit })
	prob := float64(reached) / float64(len(sorted))
	return &prob
}

func buildHistogram(anchor time.Time, sorted []float64) *ArrivalHistogram {
	never := countInfinite(sorted)
	hist := &ArrivalHistogram{Bins: []HistogramBin{}, NeverCount: never}
	finite := sorted[:len(sorted)-never]
	if len(finite) == 0 {
		return hist
	}
	low, high := finite[0], finite[len(finite)-1]
	width := (high - low) / HistogramBinCount
	hist.Bins = make([]HistogramBin, HistogramBinCount)
	for i := range hist.Bins {
		hist.Bins[i] = HistogramBin{
			Start: daysAfter(anchor, low+width*float64(i)),
			End:   daysAfter(anchor, low+width*float64(i+1)),
		}
	}
	for _, days := range finite {
		idx := 0
		if width > 0 {
			idx = min(int((days-low)/width), HistogramBinCount-1)
		}
		hist.Bins[idx].Count++
	}
	return hist
}

func buildRegressionLines(
	model counterModel, anchor Observation, kept [][]float64, sorted []float64, deadline *time.Time,
) []PosteriorLine {
	end := pathEnd(anchor.ObservedAt, sorted, deadline)
	step := end.Sub(anchor.ObservedAt) / (PosteriorLinePoints - 1)
	lines := make([]PosteriorLine, 0, len(kept))
	for _, coeffs := range kept {
		pts := make([]PosteriorPoint, PosteriorLinePoints)
		for i := range PosteriorLinePoints {
			at := anchor.ObservedAt.Add(step * time.Duration(i)).UTC()
			pts[i] = PosteriorPoint{At: at, Value: model.valueAt(coeffs, anchor, at)}
		}
		lines = append(lines, PosteriorLine{Points: pts})
	}
	return lines
}

func buildLinearLines(
	anchor Observation, rates []float64, sorted []float64, deadline *time.Time,
) []PosteriorLine {
	end := pathEnd(anchor.ObservedAt, sorted, deadline)
	step := end.Sub(anchor.ObservedAt) / (PosteriorLinePoints - 1)
	lines := make([]PosteriorLine, 0, len(rates))
	for _, rate := range rates {
		pts := make([]PosteriorPoint, PosteriorLinePoints)
		for i := range PosteriorLinePoints {
			at := anchor.ObservedAt.Add(step * time.Duration(i)).UTC()
			days := at.Sub(anchor.ObservedAt).Hours() / hoursPerDay
			pts[i] = PosteriorPoint{At: at, Value: anchor.Value + rate*days}
		}
		lines = append(lines, PosteriorLine{Points: pts})
	}
	return lines
}

func pathEnd(anchor time.Time, sorted []float64, deadline *time.Time) time.Time {
	days := 1.0
	if upper, ok := sortedQuantile(sorted, 0.95); ok {
		days = max(days, upper)
	}
	if deadline != nil {
		days = max(days, deadline.Sub(anchor).Hours()/hoursPerDay)
	}
	return daysAfter(anchor, min(days, MaxHorizonDays))
}

func daysAfter(anchor time.Time, days float64) time.Time {
	clamped := min(max(days, -MaxHorizonDays), MaxHorizonDays)
	return anchor.Add(time.Duration(math.Round(clamped * float64(24*time.Hour)))).UTC()
}

func infiniteDraws(n int) []float64 {
	draws := make([]float64, n)
	for i := range draws {
		draws[i] = math.Inf(1)
	}
	return draws
}

func isInvalidFloat(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0)
}

func meanFloat(values []float64) float64 {
	total := 0.0
	for _, v := range values {
		total += v
	}
	return total / float64(len(values))
}

func sampleStdErr(values []float64, mean float64) float64 {
	if len(values) < 2 {
		return math.Abs(mean) * 0.25
	}
	ss := 0.0
	for _, v := range values {
		diff := v - mean
		ss += diff * diff
	}
	variance := ss / float64(len(values)-1)
	return math.Sqrt(variance / float64(len(values)))
}

func newSeededRNG(seed int64) *rand.Rand {
	u := uint64(seed)
	return rand.New(rand.NewPCG(u, u^0x9e3779b97f4a7c15))
}

// counterModel represents the conjugate linear or seasonal 7-day regression model.
type counterModel struct {
	method    string
	width     int
	features  func(origin, at time.Time) []float64
	rateIndex func(day time.Weekday) int
}

func newCounterModel(method string) counterModel {
	if method == MethodSeasonal7Day {
		return counterModel{
			method:    MethodSeasonal7Day,
			width:     1 + daysPerWeek,
			features:  weekdayFeatures,
			rateIndex: func(day time.Weekday) int { return 1 + int(day) },
		}
	}
	return counterModel{
		method:    MethodBayesianLinear,
		width:     2,
		features:  linearFeatures,
		rateIndex: func(time.Weekday) int { return 1 },
	}
}

func linearFeatures(origin, at time.Time) []float64 {
	return []float64{1, at.Sub(origin).Hours() / hoursPerDay}
}

func weekdayFeatures(origin, at time.Time) []float64 {
	features := make([]float64, 1+daysPerWeek)
	features[0] = 1
	walkUTCDays(origin, at, func(day time.Weekday, span float64) bool {
		features[1+int(day)] += span
		return true
	})
	return features
}

func walkUTCDays(from, to time.Time, visit func(time.Weekday, float64) bool) {
	cursor := from.UTC()
	for cursor.Before(to) {
		next := time.Date(cursor.Year(), cursor.Month(), cursor.Day()+1, 0, 0, 0, 0, time.UTC)
		if next.After(to) {
			next = to.UTC()
		}
		if !visit(cursor.Weekday(), next.Sub(cursor).Hours()/hoursPerDay) {
			return
		}
		cursor = next
	}
}

func buildRegressionRows(model counterModel, obs []Observation) ([][]float64, []float64) {
	origin := obs[0]
	features := make([][]float64, len(obs))
	values := make([]float64, len(obs))
	for i, pt := range obs {
		features[i] = model.features(origin.ObservedAt, pt.ObservedAt)
		values[i] = pt.Value - origin.Value
	}
	return features, values
}

type regressionPosterior struct {
	mean       []float64
	covariance [][]float64
	shape      float64
	scale      float64
}

func fitModelPosterior(model counterModel, features [][]float64, values []float64) (regressionPosterior, error) {
	avgRate := 0.0
	if model.method == MethodSeasonal7Day {
		linear := newCounterModel(MethodBayesianLinear)
		fit, err := fitNormalInverseGamma(linearFeatureRows(features), values, linear.priorMean(0), linear.priorPrecision())
		if err != nil {
			return regressionPosterior{}, err
		}
		avgRate = fit.mean[1]
	}
	return fitNormalInverseGamma(features, values, model.priorMean(avgRate), model.priorPrecision())
}

func linearFeatureRows(rows [][]float64) [][]float64 {
	out := make([][]float64, len(rows))
	for i, row := range rows {
		total := 0.0
		for _, span := range row[1:] {
			total += span
		}
		out[i] = []float64{1, total}
	}
	return out
}

func (m counterModel) priorMean(avgRate float64) []float64 {
	mean := make([]float64, m.width)
	if m.method == MethodSeasonal7Day {
		for i := 1; i < m.width; i++ {
			mean[i] = avgRate
		}
	}
	return mean
}

func (m counterModel) priorPrecision() [][]float64 {
	diagVal := weakPriorPrecision
	if m.method == MethodSeasonal7Day {
		diagVal = seasonalPriorPrecision
	}
	prec := make([][]float64, m.width)
	for i := range m.width {
		prec[i] = make([]float64, m.width)
		if i == 0 {
			prec[i][i] = weakPriorPrecision
			continue
		}
		prec[i][i] = diagVal
	}
	return prec
}

func (m counterModel) meanRatePerDay(coeffs []float64) float64 {
	total := 0.0
	for day := range daysPerWeek {
		total += coeffs[m.rateIndex(time.Weekday(day))]
	}
	return total / daysPerWeek
}

func (m counterModel) arrivalDays(coeffs []float64, anchor Observation, target float64, rising bool) (float64, bool) {
	if (rising && anchor.Value >= target) || (!rising && anchor.Value <= target) {
		return 0, true
	}
	if !m.canMoveToward(coeffs, rising) {
		return 0, false
	}
	value, elapsed, reached := anchor.Value, 0.0, false
	horizon := anchor.ObservedAt.AddDate(0, 0, MaxHorizonDays)
	walkUTCDays(anchor.ObservedAt, horizon, func(day time.Weekday, span float64) bool {
		rate := coeffs[m.rateIndex(day)]
		next := value + rate*span
		if rate != 0 && (value-target)*(next-target) <= 0 {
			elapsed += (target - value) / rate
			reached = true
			return false
		}
		value, elapsed = next, elapsed+span
		return true
	})
	return elapsed, reached
}

func (m counterModel) canMoveToward(coeffs []float64, rising bool) bool {
	for _, rate := range coeffs[1:] {
		if (rising && rate > 0) || (!rising && rate < 0) {
			return true
		}
	}
	return false
}

func (m counterModel) valueAt(coeffs []float64, anchor Observation, at time.Time) float64 {
	val := anchor.Value
	walkUTCDays(anchor.ObservedAt, at, func(day time.Weekday, span float64) bool {
		val += coeffs[m.rateIndex(day)] * span
		return true
	})
	return val
}

func fitNormalInverseGamma(features [][]float64, values, priorMean []float64, priorPrec [][]float64) (regressionPosterior, error) {
	prec := addGram(priorPrec, features)
	priorRHS := matVec(priorPrec, priorMean)
	rhs := addVec(priorRHS, transposeVec(features, values))
	factor, err := cholesky(prec)
	if err != nil {
		return regressionPosterior{}, err
	}
	mean := choleskySolve(factor, rhs)
	quad := dot(values, values) + dot(priorMean, priorRHS) - dot(mean, rhs)
	return regressionPosterior{
		mean:       mean,
		covariance: choleskyInverse(factor),
		shape:      weakNoisePrior + float64(len(values))/2,
		scale:      max(weakNoisePrior+quad/2, minRegressionScale),
	}, nil
}

func drawPosteriorCoefficients(posterior regressionPosterior, factor [][]float64, rng *rand.Rand) []float64 {
	sigma := math.Sqrt(posterior.scale / sampleGamma(posterior.shape, rng))
	normals := make([]float64, len(posterior.mean))
	for i := range normals {
		normals[i] = rng.NormFloat64()
	}
	coeffs := append([]float64(nil), posterior.mean...)
	for r := range coeffs {
		for c := 0; c <= r; c++ {
			coeffs[r] += sigma * factor[r][c] * normals[c]
		}
	}
	return coeffs
}

func sampleGamma(shape float64, rng *rand.Rand) float64 {
	if shape < 1 {
		u := rng.Float64()
		for u == 0 {
			u = rng.Float64()
		}
		return sampleGamma(shape+1, rng) * math.Pow(u, 1/shape)
	}
	shift := shape - 1.0/3.0
	scale := 1 / math.Sqrt(9*shift)
	for {
		z := rng.NormFloat64()
		c := 1 + scale*z
		if c <= 0 {
			continue
		}
		c = c * c * c
		u := rng.Float64()
		if u == 0 {
			continue
		}
		if u < 1-0.0331*z*z*z*z || math.Log(u) < 0.5*z*z+shift*(1-c+math.Log(c)) {
			return shift * c
		}
	}
}

func addGram(base, rows [][]float64) [][]float64 {
	out := make([][]float64, len(base))
	for i := range base {
		out[i] = append([]float64(nil), base[i]...)
	}
	for _, row := range rows {
		for i := range row {
			for j := range row {
				out[i][j] += row[i] * row[j]
			}
		}
	}
	return out
}

func matVec(matrix [][]float64, vec []float64) []float64 {
	out := make([]float64, len(matrix))
	for i, row := range matrix {
		out[i] = dot(row, vec)
	}
	return out
}

func transposeVec(rows [][]float64, values []float64) []float64 {
	out := make([]float64, len(rows[0]))
	for i, row := range rows {
		for j, feat := range row {
			out[j] += feat * values[i]
		}
	}
	return out
}

func addVec(a, b []float64) []float64 {
	out := make([]float64, len(a))
	for i := range a {
		out[i] = a[i] + b[i]
	}
	return out
}

func dot(a, b []float64) float64 {
	total := 0.0
	for i := range a {
		total += a[i] * b[i]
	}
	return total
}

func cholesky(matrix [][]float64) ([][]float64, error) {
	n := len(matrix)
	factor := make([][]float64, n)
	for r := range n {
		factor[r] = make([]float64, n)
		for c := 0; c <= r; c++ {
			sum := matrix[r][c] - dot(factor[r][:c], factor[c][:c])
			if r == c {
				if sum <= 0 {
					return nil, errors.New("forecast: matrix is not positive definite")
				}
				factor[r][c] = math.Sqrt(sum)
				continue
			}
			factor[r][c] = sum / factor[c][c]
		}
	}
	return factor, nil
}

func choleskySolve(factor [][]float64, rhs []float64) []float64 {
	n := len(rhs)
	y := make([]float64, n)
	for r := range n {
		y[r] = (rhs[r] - dot(factor[r][:r], y[:r])) / factor[r][r]
	}
	x := make([]float64, n)
	for r := n - 1; r >= 0; r-- {
		sum := y[r]
		for c := r + 1; c < n; c++ {
			sum -= factor[c][r] * x[c]
		}
		x[r] = sum / factor[r][r]
	}
	return x
}

func choleskyInverse(factor [][]float64) [][]float64 {
	n := len(factor)
	inv := make([][]float64, n)
	for c := range n {
		unit := make([]float64, n)
		unit[c] = 1
		inv[c] = choleskySolve(factor, unit)
	}
	return inv
}
