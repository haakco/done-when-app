// Package modelcalc provides a pure Go uncertainty model DAG validator,
// formula evaluator, seeded distribution sampler, Monte Carlo runner, and
// Spearman sensitivity / decision analyzer using only the standard library.
package modelcalc

import "fmt"

// Limits matching Custd's uncertainty engine with caller-specified iteration cap.
const (
	DefaultSampleCount = 2000
	MinSampleCount     = 2
	MaxSampleCount     = 20000
	MaxQuantities      = 100
	MinSamplesPerInput = 2
	MaxSamplesPerInput = 10000
	MaxTrials          = 1_000_000_000
	MaxFormulaDepth    = 32
	MaxFormulaNodes    = 512
	HistogramBinCount  = 20
	MaxScatterPoints   = 500
)

// QuantityKind identifies whether a quantity is sampled directly or computed.
type QuantityKind string

const (
	KindInput   QuantityKind = "input"
	KindFormula QuantityKind = "formula"
)

// InputShape identifies the parameterization carried by a QuantityInput.
type InputShape string

const (
	ShapeFixed      InputShape = "fixed"
	ShapePoint      InputShape = "point"
	ShapeRange      InputShape = "range"
	ShapeProportion InputShape = "proportion"
	ShapeSamples    InputShape = "samples"
	ShapeBound      InputShape = "bound"
)

// RangeDistribution selects the shape fitted to a range input.
type RangeDistribution string

const (
	DistUniform    RangeDistribution = "uniform"
	DistNormal     RangeDistribution = "normal"
	DistLogNormal  RangeDistribution = "lognormal"
	DistTriangular RangeDistribution = "triangular"
	DistPERT       RangeDistribution = "pert"
)

// SourceKind names what a bound input reads.
type SourceKind string

const SourceCounterForecast SourceKind = "counter_forecast"

// ForecastField names the counter forecast metric bound to an input.
type ForecastField string

const (
	FieldCompletionDays      ForecastField = "completion_days"
	FieldDeadlineProbability ForecastField = "deadline_probability"
	FieldRatePerDay          ForecastField = "rate_per_day"
)

// DecisionAction is the recommended choice for a threshold decision.
type DecisionAction string

const (
	DecisionAct  DecisionAction = "act"
	DecisionHold DecisionAction = "hold"
)

// ErrorCode classifies failures returned by validation, formula evaluation, or runs.
type ErrorCode string

const (
	ErrInvalidSampleCount   ErrorCode = "model_sample_count"
	ErrInvalidQuantityCount ErrorCode = "model_quantity_count"
	ErrDuplicateQuantity    ErrorCode = "model_duplicate_quantity"
	ErrInvalidQuantity      ErrorCode = "model_quantity_definition"
	ErrInvalidInput         ErrorCode = "model_input"
	ErrFormulaSyntax        ErrorCode = "model_formula_syntax"
	ErrFormulaLimit         ErrorCode = "model_formula_limit"
	ErrFormulaEval          ErrorCode = "model_formula_eval"
	ErrUnknownReference     ErrorCode = "model_unknown_reference"
	ErrCycle                ErrorCode = "model_cycle"
	ErrUnknownOutput        ErrorCode = "model_unknown_output"
	ErrInvalidDecision      ErrorCode = "model_decision"
	ErrNonFinite            ErrorCode = "model_non_finite"
	ErrUpstreamFailed       ErrorCode = "model_upstream_failed"
	ErrSourceMissing        ErrorCode = "model_input_source_missing"
)

// Error is the typed error returned for refused models and failed quantities.
type Error struct {
	Code     ErrorCode `json:"code"`
	Quantity string    `json:"quantity,omitempty"`
	Detail   string    `json:"detail"`
	cause    error
}

func (e *Error) Error() string {
	if e.Quantity == "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Detail)
	}
	return fmt.Sprintf("%s: quantity %q: %s", e.Code, e.Quantity, e.Detail)
}

func (e *Error) Unwrap() error { return e.cause }

func newError(code ErrorCode, quantity string, cause error) *Error {
	return &Error{Code: code, Quantity: quantity, Detail: cause.Error(), cause: cause}
}

// Quantity matches Custd's AppModelQuantity contract.
type Quantity struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Unit        string         `json:"unit,omitempty"`
	Kind        QuantityKind   `json:"kind"`
	Input       *QuantityInput `json:"input,omitempty"`
	Formula     string         `json:"formula,omitempty"`
}

// QuantityInput carries the parameters for one InputShape.
// Scale optionally multiplies sampled/default values for unit-consistent scaling.
type QuantityInput struct {
	Shape        InputShape        `json:"shape"`
	Value        *float64          `json:"value,omitempty"`
	Low          *float64          `json:"low,omitempty"`
	High         *float64          `json:"high,omitempty"`
	Mode         *float64          `json:"mode,omitempty"`
	Distribution RangeDistribution `json:"distribution,omitempty"`
	Successes    *int64            `json:"successes,omitempty"`
	Trials       *int64            `json:"trials,omitempty"`
	Samples      []float64         `json:"samples,omitempty"`
	Source       *InputSource      `json:"source,omitempty"`
	Scale        *float64          `json:"scale,omitempty"`
}

// InputSource describes where a bound input reads its live value from.
type InputSource struct {
	Kind        SourceKind    `json:"kind"`
	ProjectUUID string        `json:"projectUuid"`
	Field       ForecastField `json:"field"`
}

// BoundValue holds the resolved runtime value (or reason missing) for a bound input.
type BoundValue struct {
	Value   float64
	Missing string
}

// Decision defines a threshold decision matching Custd's AppModelDecision.
// Acting pays ValuePerUnit * (output - Threshold); holding pays 0.
type Decision struct {
	Output            string  `json:"output"`
	Threshold         float64 `json:"threshold"`
	ValuePerUnit      float64 `json:"valuePerUnit"`
	MinimumWorthwhile float64 `json:"minimumWorthwhile,omitempty"`
}

// RunRequest configures a deterministic Monte Carlo run.
type RunRequest struct {
	Quantities        []Quantity            `json:"quantities"`
	BoundValues       map[string]BoundValue `json:"-"`
	Seed              int64                 `json:"seed"`
	SampleCount       int                   `json:"sampleCount,omitempty"`
	SensitivityOutput string                `json:"sensitivityOutput,omitempty"`
	Decision          *Decision             `json:"decision,omitempty"`
}

// RunResult matches Custd's AppModelRun payload plus extended percentiles and per-output sensitivity.
type RunResult struct {
	Seed          int64               `json:"seed"`
	SampleCount   int                 `json:"sampleCount"`
	Quantities    []QuantityResult    `json:"quantities"`
	Sensitivity   *SensitivityResult  `json:"sensitivity,omitempty"`
	Sensitivities []SensitivityResult `json:"sensitivities,omitempty"`
	Decision      *DecisionResult     `json:"decision,omitempty"`
}

// QuantityResult matches Custd's AppModelQuantityResult.
type QuantityResult struct {
	Name    string           `json:"name"`
	Summary *QuantitySummary `json:"summary,omitempty"`
	Error   *Error           `json:"error,omitempty"`
}

// QuantitySummary reports descriptive stats, percentiles, and histogram bins.
type QuantitySummary struct {
	Mean        float64     `json:"mean"`
	StdDev      float64     `json:"stdDev"`
	Min         float64     `json:"min"`
	Max         float64     `json:"max"`
	Percentiles Percentiles `json:"percentiles"`
	Histogram   Histogram   `json:"histogram"`
}

// Percentiles reports standard uncertainty quantiles.
type Percentiles struct {
	P5  float64 `json:"p5"`
	P10 float64 `json:"p10"`
	P25 float64 `json:"p25"`
	P50 float64 `json:"p50"`
	P75 float64 `json:"p75"`
	P90 float64 `json:"p90"`
	P95 float64 `json:"p95"`
}

// HistogramBin describes one equal-width histogram bucket.
type HistogramBin struct {
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Count int     `json:"count"`
}

// Histogram holds both Custd's compact Counts slice and explicit Bins.
type Histogram struct {
	Min    float64        `json:"min"`
	Max    float64        `json:"max"`
	Counts []int          `json:"counts"`
	Bins   []HistogramBin `json:"bins"`
}

// ScatterPoint pairs one trial's input and output samples.
type ScatterPoint struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// SensitivityEntry ranks one input's Spearman correlation with an output.
type SensitivityEntry struct {
	Name            string         `json:"name"`
	RankCorrelation float64        `json:"rankCorrelation"`
	Share           float64        `json:"share"`
	Scatter         []ScatterPoint `json:"scatter,omitempty"`
}

// SensitivityResult lists inputs ranked by |RankCorrelation| descending for one output.
type SensitivityResult struct {
	Output string             `json:"output"`
	Inputs []SensitivityEntry `json:"inputs"`
}

// InformationValueEntry holds one input's estimated EVPPI for a decision.
type InformationValueEntry struct {
	Name  string  `json:"name"`
	EVPPI float64 `json:"evppi"`
	Share float64 `json:"share"`
}

// DecisionResult reports threshold decision probability and value of information.
type DecisionResult struct {
	Output                            string                  `json:"output"`
	Threshold                         float64                 `json:"threshold"`
	Recommended                       DecisionAction          `json:"recommended"`
	ActProbability                    float64                 `json:"actProbability"`
	ExpectedValueOfPerfectInformation float64                 `json:"expectedValueOfPerfectInformation"`
	Inputs                            []InformationValueEntry `json:"inputs"`
}

// CalculateRequest evaluates a model at point values with optional input overrides.
type CalculateRequest struct {
	Quantities  []Quantity            `json:"quantities"`
	Overrides   map[string]float64    `json:"overrides,omitempty"`
	BoundValues map[string]BoundValue `json:"-"`
}

// CalculateValue is one quantity's point evaluation outcome.
type CalculateValue struct {
	Name  string   `json:"name"`
	Value *float64 `json:"value,omitempty"`
	Error *Error   `json:"error,omitempty"`
}

// CalculateResult holds point evaluations in model declaration order.
type CalculateResult struct {
	Values []CalculateValue `json:"values"`
}
