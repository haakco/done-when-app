package forecast

import "time"

const (
	defaultStoryMaxPoints   = 40
	defaultStorySimulations = 500
)

// StoryInput describes the project history to replay into a convergence story.
type StoryInput struct {
	Kind           string        `json:"kind"`
	Method         string        `json:"method"`
	ForecastFrom   *time.Time    `json:"forecastFrom,omitempty"`
	DeliveryTarget *time.Time    `json:"deliveryTarget,omitempty"`
	CompletedAt    *time.Time    `json:"completedAt,omitempty"`
	Observations   []Observation `json:"observations"`
	Target         Target        `json:"target"`
	Seed           int64         `json:"seed"`
	Simulations    int           `json:"simulations"`
	MaxPoints      int           `json:"maxPoints"`
}

// StoryPoint is one historical forecast snapshot in a convergence story.
type StoryPoint struct {
	ObservedAt        time.Time  `json:"observedAt"`
	ObservationCount  int        `json:"observationCount"`
	Value             float64    `json:"value"`
	P50               *time.Time `json:"p50,omitempty"`
	P85               *time.Time `json:"p85,omitempty"`
	P95               *time.Time `json:"p95,omitempty"`
	Actual            *time.Time `json:"actual,omitempty"`
	ProbabilityOnTime *float64   `json:"probabilityOnTime,omitempty"`
	WidthDays         *float64   `json:"widthDays,omitempty"`
	MovementDays      *float64   `json:"movementDays,omitempty"`
	Status            string     `json:"status"`
}

// StorySummary aggregates convergence statistics across all story points.
type StorySummary struct {
	PointCount              int        `json:"pointCount"`
	LatestP50               *time.Time `json:"latestP50,omitempty"`
	LatestP85               *time.Time `json:"latestP85,omitempty"`
	LatestP95               *time.Time `json:"latestP95,omitempty"`
	LatestProbabilityOnTime *float64   `json:"latestProbabilityOnTime,omitempty"`
	Actual                  *time.Time `json:"actual,omitempty"`
	Converged               bool       `json:"converged"`
	WidthChangeDays         *float64   `json:"widthChangeDays,omitempty"`
	MovementDays            *float64   `json:"movementDays,omitempty"`
	ErrorDays               *float64   `json:"errorDays,omitempty"`
}

// StoryResult matches the ConvergenceStory / AppForecastStory payload shape.
type StoryResult struct {
	Method   string       `json:"method"`
	Points   []StoryPoint `json:"points"`
	Summary  StorySummary `json:"summary"`
	Warnings []Warning    `json:"warnings,omitempty"`
}

// BuildStory replays the forecast at each eligible observation prefix and
// produces ordered convergence history points plus summary statistics.
func BuildStory(input StoryInput) StoryResult {
	method := input.Method
	if method == "" {
		method = MethodBayesianLinear
	}
	obs, err := filterAndSortObservations(input.Observations, input.ForecastFrom)
	if err != nil {
		return StoryResult{
			Method:   method,
			Points:   []StoryPoint{},
			Warnings: []Warning{{Code: WarningSparseData, Message: err.Error()}},
		}
	}
	if len(obs) < MinObservations {
		return StoryResult{
			Method:   method,
			Points:   []StoryPoint{},
			Summary:  StorySummary{Actual: input.CompletedAt},
			Warnings: sparseWarnings(),
		}
	}
	indices := selectStoryIndices(len(obs), input.MaxPoints)
	sims := storySimulations(input.Simulations)
	points, warnings := buildStoryPoints(input, method, obs, indices, sims)
	return StoryResult{
		Method:   method,
		Points:   points,
		Summary:  summarizeStory(points, input.CompletedAt),
		Warnings: warnings,
	}
}

func storySimulations(requested int) int {
	if requested <= 0 {
		return defaultStorySimulations
	}
	return min(requested, MaxSimulations)
}

func selectStoryIndices(total, maxPoints int) []int {
	if maxPoints <= 0 {
		maxPoints = defaultStoryMaxPoints
	}
	eligible := total - (MinObservations - 1)
	if eligible <= maxPoints {
		out := make([]int, eligible)
		for i := range out {
			out[i] = MinObservations - 1 + i
		}
		return out
	}
	out := make([]int, 0, maxPoints)
	start := MinObservations - 1
	end := total - 1
	for i := range maxPoints {
		idx := start + (i*(end-start))/(maxPoints-1)
		if len(out) == 0 || out[len(out)-1] != idx {
			out = append(out, idx)
		}
	}
	return out
}

func buildStoryPoints(
	input StoryInput, method string, obs []Observation, indices []int, sims int,
) ([]StoryPoint, []Warning) {
	points := make([]StoryPoint, 0, len(indices))
	var prevP50 *time.Time
	var warnings []Warning
	for step, endIdx := range indices {
		run, err := Run(ProjectInput{
			Kind:           input.Kind,
			Method:         method,
			DeliveryTarget: input.DeliveryTarget,
			Observations:   obs[:endIdx+1],
			Target:         input.Target,
			Seed:           input.Seed + int64(step),
			Simulations:    sims,
		})
		if err != nil {
			warnings = append(warnings, Warning{Code: WarningNoFalseETA, Message: err.Error()})
			continue
		}
		pt := toStoryPoint(obs[endIdx], endIdx+1, run, input.CompletedAt, prevP50)
		if run.Percentiles.P50 != nil {
			prevP50 = run.Percentiles.P50
		}
		points = append(points, pt)
	}
	return points, warnings
}

func toStoryPoint(
	anchor Observation, count int, run RunResult, actual, prevP50 *time.Time,
) StoryPoint {
	pt := StoryPoint{
		ObservedAt:        anchor.ObservedAt,
		ObservationCount:  count,
		Value:             anchor.Value,
		P50:               run.Percentiles.P50,
		P85:               run.Percentiles.P85,
		P95:               run.Percentiles.P95,
		Actual:            actual,
		ProbabilityOnTime: run.ProbabilityOnTime,
		WidthDays:         storyWidthDays(run.Percentiles),
		Status:            run.Status,
	}
	if prevP50 != nil && run.Percentiles.P50 != nil {
		diff := run.Percentiles.P50.Sub(*prevP50).Hours() / hoursPerDay
		pt.MovementDays = &diff
	}
	return pt
}

func storyWidthDays(p Percentiles) *float64 {
	if p.P95 == nil {
		return nil
	}
	low := p.P10
	if low == nil {
		low = p.P50
	}
	if low == nil {
		return nil
	}
	width := p.P95.Sub(*low).Hours() / hoursPerDay
	return &width
}

func summarizeStory(points []StoryPoint, actual *time.Time) StorySummary {
	summary := StorySummary{PointCount: len(points), Actual: actual}
	if len(points) == 0 {
		return summary
	}
	latest := points[len(points)-1]
	summary.LatestP50 = latest.P50
	summary.LatestP85 = latest.P85
	summary.LatestP95 = latest.P95
	summary.LatestProbabilityOnTime = latest.ProbabilityOnTime
	summary.WidthChangeDays = firstToLastDelta(points, func(p StoryPoint) *float64 { return p.WidthDays })
	summary.MovementDays = firstToLastTimeDeltaDays(points)
	summary.Converged = actual != nil || (summary.WidthChangeDays != nil && *summary.WidthChangeDays <= 0)
	if actual != nil && latest.P50 != nil {
		errDays := actual.Sub(*latest.P50).Hours() / hoursPerDay
		summary.ErrorDays = &errDays
	}
	return summary
}

func firstToLastDelta(points []StoryPoint, pick func(StoryPoint) *float64) *float64 {
	var first, last *float64
	for _, pt := range points {
		val := pick(pt)
		if val == nil {
			continue
		}
		if first == nil {
			first = val
		}
		last = val
	}
	if first == nil || last == nil || first == last {
		return nil
	}
	delta := *last - *first
	return &delta
}

func firstToLastTimeDeltaDays(points []StoryPoint) *float64 {
	var first, last *time.Time
	for _, pt := range points {
		if pt.P50 == nil {
			continue
		}
		if first == nil {
			first = pt.P50
		}
		last = pt.P50
	}
	if first == nil || last == nil || first == last {
		return nil
	}
	delta := last.Sub(*first).Hours() / hoursPerDay
	return &delta
}
