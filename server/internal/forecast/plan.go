package forecast

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"time"
)

// Typed errors returned by RunPlanForecast.
var (
	ErrInvalidPlanInput      = errors.New("forecast: invalid plan forecast input")
	ErrEmptyPartUUID         = errors.New("forecast: plan part UUID is required")
	ErrDuplicatePart         = errors.New("forecast: duplicate plan part UUID")
	ErrMissingPrerequisite   = errors.New("forecast: plan part references missing prerequisite")
	ErrDuplicatePrerequisite = errors.New("forecast: plan part has duplicate prerequisite")
	ErrDependencyCycle       = errors.New("forecast: plan dependency cycle detected")
)

const maxPlanParts = 100

// DurationRange describes a triangular remaining-duration distribution in days.
type DurationRange struct {
	Min  float64 `json:"min"`
	Mode float64 `json:"mode"`
	Max  float64 `json:"max"`
}

// PlanPart is one node in a finish-to-start dependency graph.
type PlanPart struct {
	UUID           string           `json:"uuid"`
	Name           string           `json:"name,omitempty"`
	Required       bool             `json:"required"`
	Prerequisites  []string         `json:"prerequisites"`
	CompletedAt    *time.Time       `json:"completedAt,omitempty"`
	RemainingDraws []*time.Duration `json:"-"`
	DurationDays   *DurationRange   `json:"durationDays,omitempty"`
	NeverFraction  float64          `json:"neverFraction,omitempty"`
}

// PlanInput is the typed input to RunPlanForecast.
type PlanInput struct {
	AsOf        time.Time  `json:"asOf"`
	Horizon     time.Time  `json:"horizon"`
	Deadline    *time.Time `json:"deadline,omitempty"`
	Seed        int64      `json:"seed"`
	Simulations int        `json:"simulations"`
	Parts       []PlanPart `json:"parts"`
}

// PlanPartResult reports per-part critical-path statistics.
type PlanPartResult struct {
	UUID                 string     `json:"uuid"`
	Required             bool       `json:"required"`
	CriticalPathFraction float64    `json:"criticalPathFraction"`
	CompletedAt          *time.Time `json:"completedAt,omitempty"`
}

// PlanProgressPoint counts required parts complete at one observed timestamp.
type PlanProgressPoint struct {
	At        time.Time `json:"at"`
	Completed int       `json:"completed"`
}

// PlanProgressBand describes the projected required-part completion count band.
type PlanProgressBand struct {
	At     time.Time `json:"at"`
	Lower  int       `json:"lower"`
	Median int       `json:"median"`
	Upper  int       `json:"upper"`
}

// PlanForecastResult holds completion percentiles, deadline probability,
// progress curves, and per-part critical-path fractions.
type PlanForecastResult struct {
	AsOf                time.Time           `json:"asOf"`
	Horizon             time.Time           `json:"horizon"`
	RequiredParts       int                 `json:"requiredParts"`
	CompletedParts      int                 `json:"completedParts"`
	MissingParts        []string            `json:"missingParts"`
	Percentiles         Percentiles         `json:"percentiles"`
	CompletionInterval  *TimeInterval       `json:"completionInterval,omitempty"`
	DeadlineProbability *float64            `json:"deadlineProbability,omitempty"`
	HorizonMissFraction float64             `json:"horizonMissFraction"`
	Parts               []PlanPartResult    `json:"parts"`
	ObservedProgress    []PlanProgressPoint `json:"observedProgress"`
	ProjectedProgress   []PlanProgressBand  `json:"projectedProgress"`
	Order               []string            `json:"order"`
}

// maxDrawDays keeps a sampled duration inside time.Duration, which overflows past 106,751 days.
const maxDrawDays = 100_000

type visitState uint8

const (
	stateVisiting visitState = iota + 1
	stateVisited
)

// RunPlanForecast validates the dependency graph, orders parts topologically,
// runs a seeded Monte Carlo simulation, and computes per-part critical-path fractions.
func RunPlanForecast(input PlanInput) (PlanForecastResult, error) {
	return RunPlanForecastContext(context.Background(), input)
}

// RunPlanForecastContext validates and simulates a plan forecast, stopping promptly if ctx is canceled.
func RunPlanForecastContext(ctx context.Context, input PlanInput) (PlanForecastResult, error) {
	if err := ctx.Err(); err != nil {
		return PlanForecastResult{}, err
	}
	norm, err := normalizePlanInput(input)
	if err != nil {
		return PlanForecastResult{}, err
	}
	order, err := orderPlanParts(norm.Parts)
	if err != nil {
		return PlanForecastResult{}, err
	}
	result := initPlanResult(norm, order)
	needed := collectNeededParts(order, &result)
	if result.RequiredParts == 0 || len(result.MissingParts) > 0 {
		result.Parts = zeroPartResults(order)
		return result, nil
	}
	draws := resolvePlanDraws(norm, order, needed)
	if err := simulatePlan(ctx, &norm, order, needed, draws, &result); err != nil {
		return PlanForecastResult{}, err
	}
	return result, nil
}

func normalizePlanInput(input PlanInput) (PlanInput, error) {
	if input.AsOf.IsZero() {
		return PlanInput{}, fmt.Errorf("%w: asOf is required", ErrInvalidPlanInput)
	}
	if input.Horizon.IsZero() {
		input.Horizon = input.AsOf.AddDate(0, 0, MaxHorizonDays)
	}
	if !input.Horizon.After(input.AsOf) {
		return PlanInput{}, fmt.Errorf("%w: horizon must be after asOf", ErrInvalidPlanInput)
	}
	if input.Simulations == 0 {
		input.Simulations = DefaultSimulations
	}
	if input.Simulations < 1 || input.Simulations > MaxSimulations {
		return PlanInput{}, fmt.Errorf("%w: got %d", ErrInvalidSimulations, input.Simulations)
	}
	if err := validatePlanParts(input); err != nil {
		return PlanInput{}, err
	}
	return input, nil
}

func validatePlanParts(input PlanInput) error {
	if len(input.Parts) > maxPlanParts {
		return fmt.Errorf("%w: at most %d parts supported", ErrInvalidPlanInput, maxPlanParts)
	}
	for _, part := range input.Parts {
		if err := validateSinglePart(part, input); err != nil {
			return err
		}
	}
	return nil
}

func validateSinglePart(part PlanPart, input PlanInput) error {
	if len(part.RemainingDraws) > 0 && len(part.RemainingDraws) != input.Simulations {
		return fmt.Errorf("%w: part %q has %d draws, want %d", ErrInvalidPlanInput, part.UUID, len(part.RemainingDraws), input.Simulations)
	}
	if part.CompletedAt != nil && (part.CompletedAt.IsZero() || part.CompletedAt.After(input.AsOf)) {
		return fmt.Errorf("%w: part %q has invalid completedAt", ErrInvalidPlanInput, part.UUID)
	}
	for _, d := range part.RemainingDraws {
		if d != nil && *d < 0 {
			return fmt.Errorf("%w: part %q has negative duration draw", ErrInvalidPlanInput, part.UUID)
		}
	}
	if part.DurationDays != nil {
		r := *part.DurationDays
		if isInvalidFloat(r.Min) || isInvalidFloat(r.Mode) || isInvalidFloat(r.Max) || r.Min < 0 || r.Min > r.Mode || r.Mode > r.Max {
			return fmt.Errorf("%w: part %q has invalid durationDays", ErrInvalidPlanInput, part.UUID)
		}
	}
	if isInvalidFloat(part.NeverFraction) || part.NeverFraction < 0 || part.NeverFraction > 1 {
		return fmt.Errorf("%w: part %q has invalid neverFraction", ErrInvalidPlanInput, part.UUID)
	}
	return nil
}

func orderPlanParts(parts []PlanPart) ([]PlanPart, error) {
	byID := make(map[string]PlanPart, len(parts))
	for _, part := range parts {
		if part.UUID == "" {
			return nil, ErrEmptyPartUUID
		}
		if _, dup := byID[part.UUID]; dup {
			return nil, fmt.Errorf("%w: %q", ErrDuplicatePart, part.UUID)
		}
		byID[part.UUID] = part
	}
	if err := validatePrerequisites(parts, byID); err != nil {
		return nil, err
	}
	order := make([]PlanPart, 0, len(parts))
	states := make(map[string]visitState, len(parts))
	for _, part := range parts {
		if err := visitPart(part.UUID, byID, states, &order); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func validatePrerequisites(parts []PlanPart, byID map[string]PlanPart) error {
	for _, part := range parts {
		seen := make(map[string]bool, len(part.Prerequisites))
		for _, pre := range part.Prerequisites {
			if _, ok := byID[pre]; !ok {
				return fmt.Errorf("%w: part %q -> %q", ErrMissingPrerequisite, part.UUID, pre)
			}
			if seen[pre] {
				return fmt.Errorf("%w: part %q -> %q", ErrDuplicatePrerequisite, part.UUID, pre)
			}
			seen[pre] = true
		}
	}
	return nil
}

func visitPart(id string, byID map[string]PlanPart, states map[string]visitState, order *[]PlanPart) error {
	switch states[id] {
	case stateVisited:
		return nil
	case stateVisiting:
		return fmt.Errorf("%w: at part %q", ErrDependencyCycle, id)
	}
	states[id] = stateVisiting
	part := byID[id]
	for _, pre := range part.Prerequisites {
		if err := visitPart(pre, byID, states, order); err != nil {
			return err
		}
	}
	states[id] = stateVisited
	*order = append(*order, part)
	return nil
}

func initPlanResult(input PlanInput, order []PlanPart) PlanForecastResult {
	ids := make([]string, len(order))
	for i, part := range order {
		ids[i] = part.UUID
	}
	return PlanForecastResult{
		AsOf:              input.AsOf.UTC(),
		Horizon:           input.Horizon.UTC(),
		MissingParts:      []string{},
		ObservedProgress:  observedProgress(order),
		ProjectedProgress: []PlanProgressBand{},
		Order:             ids,
	}
}

func collectNeededParts(order []PlanPart, result *PlanForecastResult) map[string]bool {
	needed := make(map[string]bool, len(order))
	for i := len(order) - 1; i >= 0; i-- {
		part := order[i]
		if part.Required {
			result.RequiredParts++
			if part.CompletedAt != nil {
				result.CompletedParts++
			}
		}
		if (!part.Required && !needed[part.UUID]) || part.CompletedAt != nil {
			continue
		}
		if len(part.RemainingDraws) == 0 && part.DurationDays == nil && part.NeverFraction < 1.0 {
			result.MissingParts = append(result.MissingParts, part.UUID)
		}
		for _, pre := range part.Prerequisites {
			needed[pre] = true
		}
	}
	return needed
}

func resolvePlanDraws(input PlanInput, order []PlanPart, needed map[string]bool) map[string][]*time.Duration {
	rng := newSeededRNG(input.Seed)
	horizonDays := min(input.Horizon.Sub(input.AsOf).Hours()/hoursPerDay, maxDrawDays)
	resolved := make(map[string][]*time.Duration, len(order))
	for _, part := range order {
		if (!part.Required && !needed[part.UUID]) || part.CompletedAt != nil {
			continue
		}
		if len(part.RemainingDraws) > 0 {
			resolved[part.UUID] = part.RemainingDraws
			continue
		}
		if part.NeverFraction >= 1.0 || part.DurationDays == nil {
			resolved[part.UUID] = make([]*time.Duration, input.Simulations)
			continue
		}
		resolved[part.UUID] = sampleDurationDraws(*part.DurationDays, part.NeverFraction, horizonDays, input.Simulations, rng)
	}
	return resolved
}

// sampleDurationDraws leaves a draw nil when it never finishes or ends past the horizon.
func sampleDurationDraws(r DurationRange, neverFraction, horizonDays float64, count int, rng *rand.Rand) []*time.Duration {
	draws := make([]*time.Duration, count)
	for i := range count {
		if neverFraction > 0 && rng.Float64() < neverFraction {
			continue
		}
		days := sampleTriangular(r.Min, r.Mode, r.Max, rng)
		if days > horizonDays {
			continue
		}
		d := time.Duration(math.Round(days * float64(24*time.Hour)))
		draws[i] = &d
	}
	return draws
}

func sampleTriangular(low, mode, high float64, rng *rand.Rand) float64 {
	if high <= low {
		return low
	}
	u := rng.Float64()
	cutoff := (mode - low) / (high - low)
	if u < cutoff {
		return low + math.Sqrt(u*(high-low)*(mode-low))
	}
	return high - math.Sqrt((1-u)*(high-low)*(high-mode))
}

func simulatePlan(
	ctx context.Context,
	input *PlanInput,
	order []PlanPart,
	needed map[string]bool,
	draws map[string][]*time.Duration,
	result *PlanForecastResult,
) error {
	finishes := make(map[string]time.Time, len(order))
	drivers := make(map[string]string, len(order))
	criticalCounts := make(map[string]int, len(order))
	arrivals := make([]float64, input.Simulations)
	progress := newProgressTracker(input, result.RequiredParts)

	for trial := range input.Simulations {
		if trial%ctxCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		clear(finishes)
		clear(drivers)
		for _, part := range order {
			if !part.Required && !needed[part.UUID] {
				continue
			}
			finishes[part.UUID], drivers[part.UUID] = evaluatePart(part, input, trial, draws, finishes)
		}
		progress.record(order, finishes)
		finish := requiredFinish(order, finishes)
		if finish.IsZero() {
			arrivals[trial] = math.Inf(1)
			continue
		}
		arrivals[trial] = finish.Sub(input.AsOf).Hours() / hoursPerDay
		creditCriticalPath(order, finishes, drivers, finish, criticalCounts)
	}

	finishPlanResult(input, order, arrivals, progress, criticalCounts, result)
	return nil
}

func evaluatePart(
	part PlanPart,
	input *PlanInput,
	trial int,
	draws map[string][]*time.Duration,
	finishes map[string]time.Time,
) (time.Time, string) {
	if part.CompletedAt != nil {
		return *part.CompletedAt, ""
	}
	draw := draws[part.UUID][trial]
	if draw == nil {
		return time.Time{}, ""
	}
	start, driver := input.AsOf, ""
	for _, pre := range part.Prerequisites {
		at := finishes[pre]
		if at.IsZero() {
			return time.Time{}, ""
		}
		if at.After(start) {
			start, driver = at, pre
		}
	}
	finish := start.Add(*draw)
	if finish.After(input.Horizon) {
		return time.Time{}, ""
	}
	return finish, driver
}

func requiredFinish(order []PlanPart, finishes map[string]time.Time) time.Time {
	var latest time.Time
	for _, part := range order {
		if !part.Required {
			continue
		}
		at := finishes[part.UUID]
		if at.IsZero() {
			return time.Time{}
		}
		if at.After(latest) {
			latest = at
		}
	}
	return latest
}

func creditCriticalPath(
	order []PlanPart,
	finishes map[string]time.Time,
	drivers map[string]string,
	latest time.Time,
	counts map[string]int,
) {
	visited := make(map[string]bool, len(order))
	for _, part := range order {
		if !part.Required || !finishes[part.UUID].Equal(latest) {
			continue
		}
		cur := part.UUID
		for cur != "" && !visited[cur] {
			visited[cur] = true
			counts[cur]++
			cur = drivers[cur]
		}
	}
}

func finishPlanResult(
	input *PlanInput,
	order []PlanPart,
	arrivals []float64,
	progress *progressTracker,
	criticalCounts map[string]int,
	result *PlanForecastResult,
) {
	sort.Float64s(arrivals)
	result.HorizonMissFraction = float64(countInfinite(arrivals)) / float64(len(arrivals))
	result.Percentiles, _ = buildPercentiles(input.AsOf, arrivals)
	result.CompletionInterval = buildInterval(input.AsOf, arrivals)
	result.DeadlineProbability = probabilityOnTime(input.AsOf, arrivals, input.Deadline)
	result.ProjectedProgress = progress.bands(input.Simulations)
	result.Parts = make([]PlanPartResult, len(order))
	for i, part := range order {
		result.Parts[i] = PlanPartResult{
			UUID:                 part.UUID,
			Required:             part.Required,
			CriticalPathFraction: float64(criticalCounts[part.UUID]) / float64(input.Simulations),
			CompletedAt:          part.CompletedAt,
		}
	}
}

func zeroPartResults(order []PlanPart) []PlanPartResult {
	out := make([]PlanPartResult, len(order))
	for i, part := range order {
		out[i] = PlanPartResult{
			UUID:        part.UUID,
			Required:    part.Required,
			CompletedAt: part.CompletedAt,
		}
	}
	return out
}

func observedProgress(order []PlanPart) []PlanProgressPoint {
	dates := make([]time.Time, 0, len(order))
	for _, part := range order {
		if part.Required && part.CompletedAt != nil {
			dates = append(dates, part.CompletedAt.UTC())
		}
	}
	slices.SortFunc(dates, time.Time.Compare)
	points := make([]PlanProgressPoint, 0, len(dates))
	for i, date := range dates {
		if i+1 == len(dates) || !date.Equal(dates[i+1]) {
			points = append(points, PlanProgressPoint{At: date, Completed: i + 1})
		}
	}
	return points
}

type progressTracker struct {
	dates      []time.Time
	histograms [][]int
	buckets    []int
}

func newProgressTracker(input *PlanInput, required int) *progressTracker {
	dates := []time.Time{input.AsOf.UTC()}
	for days := 1; days <= 4096; days += max(1, days/3) {
		at := input.AsOf.AddDate(0, 0, days).UTC()
		if !at.Before(input.Horizon) {
			break
		}
		dates = append(dates, at)
	}
	if input.Deadline != nil && input.Deadline.After(input.AsOf) && input.Deadline.Before(input.Horizon) {
		dates = append(dates, input.Deadline.UTC())
	}
	dates = append(dates, input.Horizon.UTC())
	slices.SortFunc(dates, time.Time.Compare)
	dates = slices.CompactFunc(dates, time.Time.Equal)
	hists := make([][]int, len(dates))
	for i := range dates {
		hists[i] = make([]int, required+1)
	}
	return &progressTracker{dates: dates, histograms: hists, buckets: make([]int, len(dates))}
}

func (p *progressTracker) record(order []PlanPart, finishes map[string]time.Time) {
	clear(p.buckets)
	for _, part := range order {
		at := finishes[part.UUID]
		if !part.Required || at.IsZero() {
			continue
		}
		idx := sort.Search(len(p.dates), func(i int) bool { return !p.dates[i].Before(at) })
		if idx < len(p.buckets) {
			p.buckets[idx]++
		}
	}
	count := 0
	for i, added := range p.buckets {
		count += added
		p.histograms[i][count]++
	}
}

func (p *progressTracker) bands(trials int) []PlanProgressBand {
	bands := make([]PlanProgressBand, len(p.dates))
	for i, at := range p.dates {
		hist := p.histograms[i]
		bands[i] = PlanProgressBand{
			At:     at,
			Lower:  countPercentile(hist, trials, 5),
			Median: countPercentile(hist, trials, 50),
			Upper:  countPercentile(hist, trials, 95),
		}
	}
	return bands
}

func countPercentile(hist []int, trials, percentile int) int {
	threshold := (trials*percentile + 99) / 100
	total := 0
	for count, freq := range hist {
		total += freq
		if total >= threshold {
			return count
		}
	}
	return len(hist) - 1
}
