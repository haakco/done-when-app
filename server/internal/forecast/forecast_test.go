package forecast

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"
)

func baseTime() time.Time {
	return time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
}

func linearObs(start time.Time, count int, stepPerDay float64, startVal float64) []Observation {
	obs := make([]Observation, count)
	for i := range count {
		obs[i] = Observation{
			ObservedAt: start.AddDate(0, 0, i),
			Value:      startVal + float64(i)*stepPerDay,
		}
	}
	return obs
}

func TestRunDeadlineForecastIncreasingCounter(t *testing.T) {
	t0 := baseTime()
	obs := linearObs(t0, 6, 10, 0)   // 0, 10, 20, 30, 40, 50 (rate = 10/day)
	deadline := t0.AddDate(0, 0, 12) // target 100 expected at day 10

	res, err := Run(ProjectInput{
		Kind:           KindDeadlineForecast,
		Method:         MethodBayesianLinear,
		DeliveryTarget: &deadline,
		Observations:   obs,
		Target:         Target{UUID: "t1", Value: 100, Direction: DirectionIncrease},
		Seed:           42,
		Simulations:    1000,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Status != StatusOK {
		t.Fatalf("status = %q, want %q", res.Status, StatusOK)
	}
	if res.InputCount != 6 {
		t.Fatalf("inputCount = %d, want 6", res.InputCount)
	}
	if res.RemainingWork != 50 {
		t.Fatalf("remainingWork = %v, want 50", res.RemainingWork)
	}
	if math.Abs(res.RatePerDay-10) > 0.1 {
		t.Fatalf("ratePerDay = %v, want ~10", res.RatePerDay)
	}
	if res.Percentiles.P50 == nil || res.Percentiles.P10 == nil || res.Percentiles.P95 == nil {
		t.Fatalf("expected percentiles to be populated: %+v", res.Percentiles)
	}
	wantMedian := t0.AddDate(0, 0, 10)
	diffDays := math.Abs(res.Percentiles.P50.Sub(wantMedian).Hours() / 24)
	if diffDays > 0.25 {
		t.Fatalf("p50 = %s, want within 0.25d of %s", res.Percentiles.P50, wantMedian)
	}
	assertPercentileOrder(t, res.Percentiles)
	if res.ProbabilityOnTime == nil || *res.ProbabilityOnTime < 0.99 {
		t.Fatalf("probabilityOnTime = %v, want >= 0.99", res.ProbabilityOnTime)
	}
	if len(res.PosteriorLines) != PosteriorLineLimit {
		t.Fatalf("posteriorLines = %d, want %d", len(res.PosteriorLines), PosteriorLineLimit)
	}
}

func assertPercentileOrder(t *testing.T, p Percentiles) {
	t.Helper()
	seq := []*time.Time{p.P10, p.P25, p.P50, p.P75, p.P85, p.P90, p.P95}
	for i := 1; i < len(seq); i++ {
		if seq[i-1] != nil && seq[i] != nil && seq[i].Before(*seq[i-1]) {
			t.Fatalf("percentiles out of order at index %d: %s > %s", i, seq[i-1], seq[i])
		}
	}
}

func TestRunAlternativeMethods(t *testing.T) {
	t0 := baseTime()
	obs := []Observation{
		{ObservedAt: t0, Value: 0},
		{ObservedAt: t0.AddDate(0, 0, 1), Value: 9},
		{ObservedAt: t0.AddDate(0, 0, 2), Value: 20},
		{ObservedAt: t0.AddDate(0, 0, 3), Value: 29},
		{ObservedAt: t0.AddDate(0, 0, 4), Value: 41},
		{ObservedAt: t0.AddDate(0, 0, 5), Value: 50},
		{ObservedAt: t0.AddDate(0, 0, 6), Value: 60},
		{ObservedAt: t0.AddDate(0, 0, 7), Value: 71},
	}
	methods := []string{MethodSeasonal7Day, MethodBootstrapRate, MethodMonteCarlo, MethodBetaBinomial}
	for _, method := range methods {
		t.Run(method, func(t *testing.T) {
			res, err := Run(ProjectInput{
				Method:       method,
				Observations: obs,
				Target:       Target{UUID: "t1", Value: 120, Direction: DirectionIncrease},
				Seed:         7,
				Simulations:  500,
			})
			if err != nil {
				t.Fatalf("Run(%s) failed: %v", method, err)
			}
			if res.Status != StatusOK {
				t.Fatalf("status = %q, want %q", res.Status, StatusOK)
			}
			if res.Percentiles.P50 == nil {
				t.Fatalf("method %s missing p50", method)
			}
			assertPercentileOrder(t, res.Percentiles)
			assertHistogramTotal(t, res.ArrivalHistogram, 500)
		})
	}
}

func TestRunInsufficientData(t *testing.T) {
	t0 := baseTime()
	for _, count := range []int{0, 1, 2} {
		obs := linearObs(t0, count, 5, 0)
		res, err := Run(ProjectInput{
			Observations: obs,
			Target:       Target{UUID: "t1", Value: 50, Direction: DirectionIncrease},
			Seed:         1,
			Simulations:  100,
		})
		if err != nil {
			t.Fatalf("count=%d unexpected error: %v", count, err)
		}
		if res.Status != StatusInsufficientData {
			t.Fatalf("count=%d status = %q, want %q", count, res.Status, StatusInsufficientData)
		}
		if res.Percentiles.P50 != nil || res.CompletionInterval != nil {
			t.Fatalf("count=%d expected nil ETA for insufficient data", count)
		}
		if !hasWarning(res.Warnings, WarningSparseData) || !hasWarning(res.Warnings, WarningNoFalseETA) {
			t.Fatalf("count=%d expected sparse warnings, got %+v", count, res.Warnings)
		}
	}
}

func hasWarning(warnings []Warning, code string) bool {
	for _, w := range warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

func TestRunStalledProgress(t *testing.T) {
	t0 := baseTime()
	obs := []Observation{
		{ObservedAt: t0, Value: 50},
		{ObservedAt: t0.AddDate(0, 0, 1), Value: 48},
		{ObservedAt: t0.AddDate(0, 0, 2), Value: 46},
		{ObservedAt: t0.AddDate(0, 0, 3), Value: 44},
	}
	res, err := Run(ProjectInput{
		Method:       MethodBootstrapRate,
		Observations: obs,
		Target:       Target{UUID: "t1", Value: 100, Direction: DirectionIncrease},
		Seed:         3,
		Simulations:  200,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Status != StatusStalled {
		t.Fatalf("status = %q, want %q", res.Status, StatusStalled)
	}
	if !hasWarning(res.Warnings, WarningNonPositiveTrend) {
		t.Fatalf("expected %s warning, got %+v", WarningNonPositiveTrend, res.Warnings)
	}
	if res.ArrivalHistogram == nil || res.ArrivalHistogram.NeverCount != 200 {
		t.Fatalf("expected neverCount=200, got %+v", res.ArrivalHistogram)
	}
	assertHistogramTotal(t, res.ArrivalHistogram, 200)
}

func TestRunDeterministicSeeding(t *testing.T) {
	t0 := baseTime()
	obs := []Observation{
		{ObservedAt: t0, Value: 0},
		{ObservedAt: t0.AddDate(0, 0, 1), Value: 5},
		{ObservedAt: t0.AddDate(0, 0, 2), Value: 19},
		{ObservedAt: t0.AddDate(0, 0, 3), Value: 22},
		{ObservedAt: t0.AddDate(0, 0, 4), Value: 40},
	}
	input := ProjectInput{
		Method:       MethodBayesianLinear,
		Observations: obs,
		Target:       Target{UUID: "t1", Value: 100, Direction: DirectionIncrease},
		Seed:         12345,
		Simulations:  400,
	}
	r1, err := Run(input)
	if err != nil {
		t.Fatalf("first Run failed: %v", err)
	}
	r2, err := Run(input)
	if err != nil {
		t.Fatalf("second Run failed: %v", err)
	}
	b1, err := json.Marshal(r1)
	if err != nil {
		t.Fatalf("marshal r1: %v", err)
	}
	b2, err := json.Marshal(r2)
	if err != nil {
		t.Fatalf("marshal r2: %v", err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("same seed produced different results")
	}

	input.Seed = 99999
	r3, err := Run(input)
	if err != nil {
		t.Fatalf("third Run failed: %v", err)
	}
	b3, err := json.Marshal(r3)
	if err != nil {
		t.Fatalf("marshal r3: %v", err)
	}
	if string(b1) == string(b3) {
		t.Fatalf("different seeds produced identical results")
	}
}

func TestRunArrivalHistogramBinTotals(t *testing.T) {
	t0 := baseTime()
	obs := []Observation{
		{ObservedAt: t0, Value: 0},
		{ObservedAt: t0.AddDate(0, 0, 1), Value: 4},
		{ObservedAt: t0.AddDate(0, 0, 2), Value: 15},
		{ObservedAt: t0.AddDate(0, 0, 3), Value: 21},
		{ObservedAt: t0.AddDate(0, 0, 4), Value: 33},
	}
	const sims = 750
	res, err := Run(ProjectInput{
		Method:       MethodBayesianLinear,
		Observations: obs,
		Target:       Target{UUID: "t1", Value: 80, Direction: DirectionIncrease},
		Seed:         77,
		Simulations:  sims,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	assertHistogramTotal(t, res.ArrivalHistogram, sims)
}

func assertHistogramTotal(t *testing.T, hist *ArrivalHistogram, wantTotal int) {
	t.Helper()
	if hist == nil {
		t.Fatalf("expected non-nil arrivalHistogram")
	}
	sum := hist.NeverCount
	for _, bin := range hist.Bins {
		if bin.Count < 0 {
			t.Fatalf("negative histogram bin count: %+v", bin)
		}
		sum += bin.Count
	}
	if sum != wantTotal {
		t.Fatalf("histogram total (bins + neverCount) = %d, want %d", sum, wantTotal)
	}
}

func TestRunRunwayForecastDecreasingCounter(t *testing.T) {
	t0 := baseTime()
	obs := linearObs(t0, 6, -10, 100) // 100, 90, 80, 70, 60, 50
	deadline := t0.AddDate(0, 0, 12)  // runway hits 0 at day 10

	res, err := Run(ProjectInput{
		Kind:           KindRunwayForecast,
		Method:         MethodStorageRunway,
		DeliveryTarget: &deadline,
		Observations:   obs,
		Target:         Target{UUID: "disk", Value: 0, Direction: DirectionDecrease},
		Seed:           9,
		Simulations:    500,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Status != StatusOK {
		t.Fatalf("status = %q, want %q", res.Status, StatusOK)
	}
	if res.RemainingWork != 50 {
		t.Fatalf("remainingWork = %v, want 50", res.RemainingWork)
	}
	if res.RatePerDay >= 0 {
		t.Fatalf("ratePerDay = %v, want negative for decreasing runway", res.RatePerDay)
	}
	wantZero := t0.AddDate(0, 0, 10)
	if res.Percentiles.P50 == nil || !res.Percentiles.P50.Equal(wantZero) {
		t.Fatalf("p50 = %v, want %s", res.Percentiles.P50, wantZero)
	}
	assertHistogramTotal(t, res.ArrivalHistogram, 500)
}

func TestRunForecastFromAndCompleted(t *testing.T) {
	t0 := baseTime()
	obs := []Observation{
		{ObservedAt: t0, Value: 100}, // before ForecastFrom
		{ObservedAt: t0.AddDate(0, 0, 1), Value: 0},
		{ObservedAt: t0.AddDate(0, 0, 2), Value: 10},
		{ObservedAt: t0.AddDate(0, 0, 3), Value: 20},
		{ObservedAt: t0.AddDate(0, 0, 4), Value: 30},
	}
	from := t0.AddDate(0, 0, 1)
	res, err := Run(ProjectInput{
		ForecastFrom: &from,
		Observations: obs,
		Target:       Target{UUID: "t1", Value: 30, Direction: DirectionIncrease},
		Seed:         1,
		Simulations:  100,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.InputCount != 4 {
		t.Fatalf("inputCount = %d, want 4", res.InputCount)
	}
	if res.Status != StatusCompleted {
		t.Fatalf("status = %q, want %q", res.Status, StatusCompleted)
	}
	if res.RemainingWork != 0 {
		t.Fatalf("remainingWork = %v, want 0", res.RemainingWork)
	}
}

func TestRunValidationErrors(t *testing.T) {
	t0 := baseTime()
	base := ProjectInput{
		Observations: linearObs(t0, 4, 1, 0),
		Target:       Target{UUID: "t1", Value: 10},
		Simulations:  100,
	}
	cases := []struct {
		name string
		edit func(*ProjectInput)
		want error
	}{
		{"invalid method", func(in *ProjectInput) { in.Method = "unknown" }, ErrInvalidMethod},
		{"invalid kind", func(in *ProjectInput) { in.Kind = "unknown" }, ErrInvalidKind},
		{"invalid direction", func(in *ProjectInput) { in.Target.Direction = "sideways" }, ErrInvalidDirection},
		{"too many sims", func(in *ProjectInput) { in.Simulations = MaxSimulations + 1 }, ErrInvalidSimulations},
		{"negative sims", func(in *ProjectInput) { in.Simulations = -1 }, ErrInvalidSimulations},
		{"nan target", func(in *ProjectInput) { in.Target.Value = math.NaN() }, ErrNonFiniteValue},
		{"inf obs", func(in *ProjectInput) { in.Observations[0].Value = math.Inf(1) }, ErrNonFiniteValue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			in.Observations = append([]Observation(nil), base.Observations...)
			tc.edit(&in)
			_, err := Run(in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestBuildStoryOrderingAndActual(t *testing.T) {
	t0 := baseTime()
	obs := linearObs(t0, 8, 10, 0)
	// Supply unsorted input to verify BuildStory orders chronologically.
	shuffled := []Observation{obs[5], obs[0], obs[3], obs[7], obs[2], obs[1], obs[6], obs[4]}
	completedAt := t0.AddDate(0, 0, 10)

	story := BuildStory(StoryInput{
		Method:       MethodBayesianLinear,
		CompletedAt:  &completedAt,
		Observations: shuffled,
		Target:       Target{UUID: "t1", Value: 100, Direction: DirectionIncrease},
		Seed:         55,
		Simulations:  300,
	})
	wantPoints := 8 - (MinObservations - 1)
	if len(story.Points) != wantPoints {
		t.Fatalf("points len = %d, want %d", len(story.Points), wantPoints)
	}
	for i := 1; i < len(story.Points); i++ {
		if !story.Points[i].ObservedAt.After(story.Points[i-1].ObservedAt) {
			t.Fatalf("story points not strictly ordered at %d", i)
		}
		if story.Points[i].Actual == nil || !story.Points[i].Actual.Equal(completedAt) {
			t.Fatalf("story point %d missing actual completion", i)
		}
	}
	if story.Summary.PointCount != wantPoints {
		t.Fatalf("summary pointCount = %d, want %d", story.Summary.PointCount, wantPoints)
	}
	if !story.Summary.Converged {
		t.Fatalf("expected completed story to be marked converged")
	}
	if story.Summary.ErrorDays == nil || math.Abs(*story.Summary.ErrorDays) > 0.5 {
		t.Fatalf("errorDays = %v, want near 0", story.Summary.ErrorDays)
	}
}

func TestBuildStorySparseAndMaxPoints(t *testing.T) {
	t0 := baseTime()
	sparse := BuildStory(StoryInput{
		Observations: linearObs(t0, 2, 10, 0),
		Target:       Target{UUID: "t1", Value: 50},
	})
	if len(sparse.Points) != 0 {
		t.Fatalf("expected 0 points for sparse story, got %d", len(sparse.Points))
	}
	if !hasWarning(sparse.Warnings, WarningSparseData) {
		t.Fatalf("expected sparse warning, got %+v", sparse.Warnings)
	}

	capped := BuildStory(StoryInput{
		Observations: linearObs(t0, 20, 5, 0),
		Target:       Target{UUID: "t1", Value: 200},
		MaxPoints:    5,
		Simulations:  100,
		Seed:         11,
	})
	if len(capped.Points) != 5 {
		t.Fatalf("capped points len = %d, want 5", len(capped.Points))
	}
	if capped.Points[0].ObservationCount != MinObservations {
		t.Fatalf("first point count = %d, want %d", capped.Points[0].ObservationCount, MinObservations)
	}
	if capped.Points[4].ObservationCount != 20 {
		t.Fatalf("last point count = %d, want 20", capped.Points[4].ObservationCount)
	}
}

func TestRunPlanForecastParallelVsSequentialAndOptional(t *testing.T) {
	t0 := baseTime()
	deadline := t0.AddDate(0, 0, 12)

	// Parallel: A (10d) and B (4d) plus standalone optional C (50d, no evidence needed).
	parallel, err := RunPlanForecast(PlanInput{
		AsOf:        t0,
		Deadline:    &deadline,
		Seed:        42,
		Simulations: 500,
		Parts: []PlanPart{
			{UUID: "a", Required: true, DurationDays: &DurationRange{Min: 10, Mode: 10, Max: 10}},
			{UUID: "b", Required: true, DurationDays: &DurationRange{Min: 4, Mode: 4, Max: 4}},
			{UUID: "opt", Required: false},
		},
	})
	if err != nil {
		t.Fatalf("parallel RunPlanForecast failed: %v", err)
	}
	if parallel.RequiredParts != 2 {
		t.Fatalf("requiredParts = %d, want 2", parallel.RequiredParts)
	}
	if len(parallel.MissingParts) != 0 {
		t.Fatalf("unexpected missingParts: %v", parallel.MissingParts)
	}
	wantParallel := t0.AddDate(0, 0, 10)
	if parallel.Percentiles.P50 == nil || !parallel.Percentiles.P50.Equal(wantParallel) {
		t.Fatalf("parallel p50 = %v, want %s", parallel.Percentiles.P50, wantParallel)
	}
	if parallel.DeadlineProbability == nil || *parallel.DeadlineProbability != 1 {
		t.Fatalf("parallel deadlineProbability = %v, want 1", parallel.DeadlineProbability)
	}
	pMap := partResultMap(parallel.Parts)
	if pMap["a"].CriticalPathFraction != 1 {
		t.Fatalf("parallel part a cp = %v, want 1", pMap["a"].CriticalPathFraction)
	}
	if pMap["b"].CriticalPathFraction != 0 {
		t.Fatalf("parallel part b cp = %v, want 0", pMap["b"].CriticalPathFraction)
	}
	if pMap["opt"].CriticalPathFraction != 0 {
		t.Fatalf("optional part cp = %v, want 0", pMap["opt"].CriticalPathFraction)
	}

	// Sequential: B depends on A => finishes at day 14, misses day-12 deadline.
	sequential, err := RunPlanForecast(PlanInput{
		AsOf:        t0,
		Deadline:    &deadline,
		Seed:        42,
		Simulations: 500,
		Parts: []PlanPart{
			{UUID: "b", Required: true, Prerequisites: []string{"a"}, DurationDays: &DurationRange{Min: 4, Mode: 4, Max: 4}},
			{UUID: "a", Required: true, DurationDays: &DurationRange{Min: 10, Mode: 10, Max: 10}},
			{UUID: "opt", Required: false, DurationDays: &DurationRange{Min: 30, Mode: 30, Max: 30}},
		},
	})
	if err != nil {
		t.Fatalf("sequential RunPlanForecast failed: %v", err)
	}
	wantSeq := t0.AddDate(0, 0, 14)
	if sequential.Percentiles.P50 == nil || !sequential.Percentiles.P50.Equal(wantSeq) {
		t.Fatalf("sequential p50 = %v, want %s", sequential.Percentiles.P50, wantSeq)
	}
	if sequential.DeadlineProbability == nil || *sequential.DeadlineProbability != 0 {
		t.Fatalf("sequential deadlineProbability = %v, want 0", sequential.DeadlineProbability)
	}
	sMap := partResultMap(sequential.Parts)
	if sMap["a"].CriticalPathFraction != 1 || sMap["b"].CriticalPathFraction != 1 {
		t.Fatalf("sequential parts should both be critical: %+v", sMap)
	}
	if sMap["opt"].CriticalPathFraction != 0 {
		t.Fatalf("optional part should not be critical: %+v", sMap["opt"])
	}
}

func TestRunPlanForecastStochasticAndCompleted(t *testing.T) {
	t0 := baseTime()
	doneAt := t0.AddDate(0, 0, -2)
	deadline := t0.AddDate(0, 0, 15)
	res, err := RunPlanForecast(PlanInput{
		AsOf:        t0,
		Deadline:    &deadline,
		Seed:        77,
		Simulations: 1000,
		Parts: []PlanPart{
			{UUID: "done", Required: true, CompletedAt: &doneAt},
			{UUID: "long", Required: true, Prerequisites: []string{"done"}, DurationDays: &DurationRange{Min: 8, Mode: 12, Max: 20}},
			{UUID: "short", Required: true, Prerequisites: []string{"done"}, DurationDays: &DurationRange{Min: 1, Mode: 3, Max: 6}},
		},
	})
	if err != nil {
		t.Fatalf("RunPlanForecast failed: %v", err)
	}
	if res.CompletedParts != 1 || res.RequiredParts != 3 {
		t.Fatalf("completed/required = %d/%d, want 1/3", res.CompletedParts, res.RequiredParts)
	}
	if len(res.ObservedProgress) != 1 || res.ObservedProgress[0].Completed != 1 {
		t.Fatalf("unexpected observedProgress: %+v", res.ObservedProgress)
	}
	if len(res.ProjectedProgress) == 0 {
		t.Fatalf("expected projectedProgress bands")
	}
	assertPercentileOrder(t, res.Percentiles)
	pm := partResultMap(res.Parts)
	if pm["long"].CriticalPathFraction <= pm["short"].CriticalPathFraction {
		t.Fatalf("expected long cp > short cp, got %v vs %v", pm["long"].CriticalPathFraction, pm["short"].CriticalPathFraction)
	}
	if pm["done"].CriticalPathFraction != 0 {
		t.Fatalf("completed part before asOf should not drive critical path, got %v", pm["done"].CriticalPathFraction)
	}
}

func TestRunPlanForecastOptionalPrerequisiteAndHorizonMiss(t *testing.T) {
	t0 := baseTime()
	horizon := t0.AddDate(0, 0, 10)
	short := 4 * 24 * time.Hour
	res, err := RunPlanForecast(PlanInput{
		AsOf:        t0,
		Horizon:     horizon,
		Simulations: 2,
		Parts: []PlanPart{
			{UUID: "opt-pre", Required: false, RemainingDraws: []*time.Duration{&short, &short}},
			{UUID: "req", Required: true, Prerequisites: []string{"opt-pre"}, RemainingDraws: []*time.Duration{&short, nil}},
		},
	})
	if err != nil {
		t.Fatalf("RunPlanForecast failed: %v", err)
	}
	if res.HorizonMissFraction != 0.5 {
		t.Fatalf("horizonMissFraction = %v, want 0.5", res.HorizonMissFraction)
	}
	pm := partResultMap(res.Parts)
	if pm["opt-pre"].CriticalPathFraction != 0.5 {
		t.Fatalf("opt-pre cp = %v, want 0.5", pm["opt-pre"].CriticalPathFraction)
	}
}

func TestRunPlanForecastGraphErrors(t *testing.T) {
	t0 := baseTime()
	cases := []struct {
		name  string
		parts []PlanPart
		want  error
	}{
		{
			name: "cycle rejected",
			parts: []PlanPart{
				{UUID: "a", Required: true, Prerequisites: []string{"b"}, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
				{UUID: "b", Required: true, Prerequisites: []string{"a"}, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
			},
			want: ErrDependencyCycle,
		},
		{
			name: "missing prerequisite rejected",
			parts: []PlanPart{
				{UUID: "a", Required: true, Prerequisites: []string{"ghost"}, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
			},
			want: ErrMissingPrerequisite,
		},
		{
			name: "duplicate part rejected",
			parts: []PlanPart{
				{UUID: "a", Required: true, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
				{UUID: "a", Required: true, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
			},
			want: ErrDuplicatePart,
		},
		{
			name: "duplicate prerequisite rejected",
			parts: []PlanPart{
				{UUID: "a", Required: true, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
				{UUID: "b", Required: true, Prerequisites: []string{"a", "a"}, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
			},
			want: ErrDuplicatePrerequisite,
		},
		{
			name: "empty uuid rejected",
			parts: []PlanPart{
				{UUID: "", Required: true, DurationDays: &DurationRange{Min: 1, Mode: 1, Max: 1}},
			},
			want: ErrEmptyPartUUID,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := RunPlanForecast(PlanInput{AsOf: t0, Simulations: 100, Parts: tc.parts})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func partResultMap(parts []PlanPartResult) map[string]PlanPartResult {
	out := make(map[string]PlanPartResult, len(parts))
	for _, part := range parts {
		out[part.UUID] = part
	}
	return out
}
