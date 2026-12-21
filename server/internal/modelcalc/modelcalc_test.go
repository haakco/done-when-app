package modelcalc

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }

func TestParseAndEvalFormula(t *testing.T) {
	tests := []struct {
		name string
		expr string
		env  map[string]float64
		want float64
		refs []string
	}{
		{name: "precedence", expr: "2 + 3 * 4 ^ 2 - 1", want: 49},
		{name: "right associative power", expr: "2 ^ 3 ^ 2", want: 512},
		{name: "unary minus before power", expr: "-2 ^ 2", want: -4},
		{name: "power with negative exponent", expr: "2 ^ -3", want: 0.125},
		{name: "unary plus and parens", expr: "+(2 + 3) * (-4)", want: -20},
		{name: "scientific notation", expr: "1.5e2 + 2.5E-1", want: 150.25},
		{name: "comparisons", expr: "(a < b) + (a <= 2) + (b > 2) + (b >= 5) + (a == 2) + (a != b)", env: map[string]float64{"a": 2, "b": 5}, want: 6, refs: []string{"a", "b"}},
		{name: "comparison false", expr: "(a > b) + (a == b)", env: map[string]float64{"a": 2, "b": 5}, want: 0, refs: []string{"a", "b"}},
		{name: "math funcs", expr: "abs(-3) + sqrt(16) + round(2.6) + floor(2.9) + ceil(2.1)", want: 15},
		{name: "log and exp", expr: "log(exp(3))", want: 3},
		{name: "min and max variadic", expr: "min(5, 2, 9) + max(-1, 4, 3)", want: 6},
		{name: "if true branch", expr: "if(x > 0, x * 2, 99)", env: map[string]float64{"x": 4}, want: 8, refs: []string{"x"}},
		{name: "if short circuits div by zero", expr: "if(d != 0, n / d, 0)", env: map[string]float64{"n": 10, "d": 0}, want: 0, refs: []string{"d", "n"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseFormula(tc.expr)
			if err != nil {
				t.Fatalf("ParseFormula(%q) unexpected error: %v", tc.expr, err)
			}
			if !reflect.DeepEqual(parsed.References(), tc.refs) {
				t.Fatalf("References() = %v, want %v", parsed.References(), tc.refs)
			}
			got, err := parsed.Eval(tc.env)
			if err != nil {
				t.Fatalf("Eval(%q) unexpected error: %v", tc.expr, err)
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("Eval(%q) = %v, want %v", tc.expr, got, tc.want)
			}
		})
	}
}

func TestFormulaErrorsAndLimits(t *testing.T) {
	t.Run("eval errors", func(t *testing.T) {
		cases := []struct {
			expr string
			env  map[string]float64
		}{
			{"1 / 0", nil},
			{"a / b", map[string]float64{"a": 5, "b": 0}},
			{"sqrt(-1)", nil},
			{"log(0)", nil},
			{"log(-2)", nil},
			{"exp(1000)", nil},
			{"0 ^ -1", nil},
			{"(-2) ^ 0.5", nil},
		}
		for _, tc := range cases {
			parsed, err := ParseFormula(tc.expr)
			if err != nil {
				t.Fatalf("ParseFormula(%q) failed unexpectedly: %v", tc.expr, err)
			}
			if _, err := parsed.Eval(tc.env); err == nil {
				t.Fatalf("Eval(%q) expected error, got nil", tc.expr)
			}
		}
	})

	t.Run("syntax errors", func(t *testing.T) {
		for _, expr := range []string{"", "   ", "=1+2", "1 +", "unknown(1)", "sqrt(1, 2)", "if(1, 2)", "(1 + 2", "1 2"} {
			if _, err := ParseFormula(expr); !hasErrorCode(err, ErrFormulaSyntax) {
				t.Fatalf("ParseFormula(%q) err = %v, want %s", expr, err, ErrFormulaSyntax)
			}
		}
	})

	t.Run("depth limit", func(t *testing.T) {
		deep := strings.Repeat("(", MaxFormulaDepth+1) + "1" + strings.Repeat(")", MaxFormulaDepth+1)
		if _, err := ParseFormula(deep); !hasErrorCode(err, ErrFormulaLimit) {
			t.Fatalf("deep formula err = %v, want %s", err, ErrFormulaLimit)
		}
	})

	t.Run("node limit", func(t *testing.T) {
		wide := strings.TrimSuffix(strings.Repeat("1+", MaxFormulaNodes), "+")
		if _, err := ParseFormula(wide); !hasErrorCode(err, ErrFormulaLimit) {
			t.Fatalf("wide formula err = %v, want %s", err, ErrFormulaLimit)
		}
	})
}

func TestValidateQuantities(t *testing.T) {
	t.Run("valid out of order DAG", func(t *testing.T) {
		err := ValidateQuantities([]Quantity{
			{Name: "total", Kind: KindFormula, Formula: "hours * rate"},
			{Name: "hours", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(5), High: f64(10), Distribution: DistNormal}},
			{Name: "rate", Kind: KindInput, Input: &QuantityInput{Shape: ShapeFixed, Value: f64(50)}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("duplicate name", func(t *testing.T) {
		err := ValidateQuantities([]Quantity{
			{Name: "a", Kind: KindInput, Input: &QuantityInput{Shape: ShapeFixed, Value: f64(1)}},
			{Name: "a", Kind: KindInput, Input: &QuantityInput{Shape: ShapeFixed, Value: f64(2)}},
		})
		if !hasErrorCode(err, ErrDuplicateQuantity) {
			t.Fatalf("err = %v, want %s", err, ErrDuplicateQuantity)
		}
	})

	t.Run("unknown reference", func(t *testing.T) {
		err := ValidateQuantities([]Quantity{
			{Name: "total", Kind: KindFormula, Formula: "missing * 2"},
		})
		if !hasErrorCode(err, ErrUnknownReference) {
			t.Fatalf("err = %v, want %s", err, ErrUnknownReference)
		}
	})

	t.Run("self cycle", func(t *testing.T) {
		err := ValidateQuantities([]Quantity{
			{Name: "a", Kind: KindFormula, Formula: "a + 1"},
		})
		if !hasErrorCode(err, ErrCycle) {
			t.Fatalf("err = %v, want %s", err, ErrCycle)
		}
	})

	t.Run("multi-node cycle", func(t *testing.T) {
		err := ValidateQuantities([]Quantity{
			{Name: "a", Kind: KindFormula, Formula: "b + 1"},
			{Name: "b", Kind: KindFormula, Formula: "c * 2"},
			{Name: "c", Kind: KindFormula, Formula: "a - 1"},
		})
		if !hasErrorCode(err, ErrCycle) {
			t.Fatalf("err = %v, want %s", err, ErrCycle)
		}
	})

	t.Run("invalid inputs", func(t *testing.T) {
		bad := []QuantityInput{
			{Shape: ShapeRange, Low: f64(10), High: f64(5), Distribution: DistUniform},
			{Shape: ShapeRange, Low: f64(0), High: f64(10), Distribution: DistLogNormal},
			{Shape: ShapeRange, Low: f64(1), High: f64(10), Mode: f64(12), Distribution: DistTriangular},
			{Shape: ShapeRange, Low: f64(1), High: f64(10), Mode: f64(5), Distribution: DistNormal},
			{Shape: ShapeProportion, Successes: i64(5), Trials: i64(4)},
			{Shape: ShapeSamples, Samples: []float64{1}},
			{Shape: ShapeFixed, Value: f64(math.NaN())},
		}
		for i := range bad {
			err := ValidateQuantities([]Quantity{{Name: "x", Kind: KindInput, Input: &bad[i]}})
			if !hasErrorCode(err, ErrInvalidInput) {
				t.Fatalf("case %d err = %v, want %s", i, err, ErrInvalidInput)
			}
		}
	})
}

func TestRunDeterminismAndDistributions(t *testing.T) {
	req := RunRequest{
		Seed:        42,
		SampleCount: 4000,
		Quantities: []Quantity{
			{Name: "fixed_q", Kind: KindInput, Input: &QuantityInput{Shape: ShapeFixed, Value: f64(10), Scale: f64(2)}},
			{Name: "u", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(10), High: f64(20), Distribution: DistUniform}},
			{Name: "n", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(10), High: f64(20), Distribution: DistNormal}},
			{Name: "ln", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(2), High: f64(10), Distribution: DistLogNormal}},
			{Name: "tri", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(1), High: f64(10), Mode: f64(4), Distribution: DistTriangular}},
			{Name: "pert", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(1), High: f64(10), Mode: f64(4), Distribution: DistPERT}},
			{Name: "prop", Kind: KindInput, Input: &QuantityInput{Shape: ShapeProportion, Successes: i64(3), Trials: i64(10)}},
			{Name: "emp", Kind: KindInput, Input: &QuantityInput{Shape: ShapeSamples, Samples: []float64{10, 20, 30}}},
		},
	}

	first, err := Run(req)
	if err != nil {
		t.Fatalf("first Run failed: %v", err)
	}
	second, err := Run(req)
	if err != nil {
		t.Fatalf("second Run failed: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("identical seed produced different results")
	}

	byName := indexResults(first.Quantities)
	assertNear(t, "fixed_q mean", byName["fixed_q"].Summary.Mean, 20, 1e-9)
	assertNear(t, "uniform p5", byName["u"].Summary.Percentiles.P5, 10, 0.4)
	assertNear(t, "uniform p95", byName["u"].Summary.Percentiles.P95, 20, 0.4)
	assertNear(t, "normal mean", byName["n"].Summary.Mean, 15, 0.3)
	assertNear(t, "normal p5", byName["n"].Summary.Percentiles.P5, 10, 0.4)
	assertNear(t, "normal p95", byName["n"].Summary.Percentiles.P95, 20, 0.4)
	assertNear(t, "lognormal p5", byName["ln"].Summary.Percentiles.P5, 2, 0.35)
	assertNear(t, "lognormal p95", byName["ln"].Summary.Percentiles.P95, 10, 0.7)
	assertNear(t, "triangular mean", byName["tri"].Summary.Mean, 5.0, 0.25)
	assertNear(t, "pert mean", byName["pert"].Summary.Mean, (1+4*4+10)/6.0, 0.2)
	assertNear(t, "proportion mean", byName["prop"].Summary.Mean, 4.0/12.0, 0.03)
	assertNear(t, "empirical mean", byName["emp"].Summary.Mean, 20, 0.5)

	for name, res := range byName {
		sum := res.Summary
		if sum == nil {
			t.Fatalf("%s missing summary", name)
		}
		if !(sum.Min <= sum.Percentiles.P5 &&
			sum.Percentiles.P5 <= sum.Percentiles.P10 &&
			sum.Percentiles.P10 <= sum.Percentiles.P25 &&
			sum.Percentiles.P25 <= sum.Percentiles.P50 &&
			sum.Percentiles.P50 <= sum.Percentiles.P75 &&
			sum.Percentiles.P75 <= sum.Percentiles.P90 &&
			sum.Percentiles.P90 <= sum.Percentiles.P95 &&
			sum.Percentiles.P95 <= sum.Max) {
			t.Fatalf("%s percentiles not monotonic: %+v", name, sum.Percentiles)
		}
		if len(sum.Histogram.Bins) != HistogramBinCount || len(sum.Histogram.Counts) != HistogramBinCount {
			t.Fatalf("%s histogram bin count mismatch", name)
		}
		total := 0
		for _, c := range sum.Histogram.Counts {
			total += c
		}
		if total != req.SampleCount {
			t.Fatalf("%s histogram total = %d, want %d", name, total, req.SampleCount)
		}
	}

	if byName["tri"].Summary.Min < 1 || byName["tri"].Summary.Max > 10 {
		t.Fatalf("triangular samples escaped bounds: [%g, %g]", byName["tri"].Summary.Min, byName["tri"].Summary.Max)
	}
	if byName["pert"].Summary.Min < 1 || byName["pert"].Summary.Max > 10 {
		t.Fatalf("pert samples escaped bounds: [%g, %g]", byName["pert"].Summary.Min, byName["pert"].Summary.Max)
	}
}

func TestRunDefaultAndSampleCountBounds(t *testing.T) {
	base := []Quantity{{Name: "a", Kind: KindInput, Input: &QuantityInput{Shape: ShapePoint, Value: f64(3)}}}
	res, err := Run(RunRequest{Quantities: base, Seed: 1})
	if err != nil {
		t.Fatalf("default Run failed: %v", err)
	}
	if res.SampleCount != DefaultSampleCount {
		t.Fatalf("SampleCount = %d, want %d", res.SampleCount, DefaultSampleCount)
	}
	for _, bad := range []int{-1, 1, MaxSampleCount + 1} {
		if _, err := Run(RunRequest{Quantities: base, SampleCount: bad}); !hasErrorCode(err, ErrInvalidSampleCount) {
			t.Fatalf("SampleCount=%d err = %v, want %s", bad, err, ErrInvalidSampleCount)
		}
	}
}

func TestRunSensitivityAndDecision(t *testing.T) {
	req := RunRequest{
		Seed:              7,
		SampleCount:       3000,
		SensitivityOutput: "y",
		Decision:          &Decision{Output: "y", Threshold: 0, ValuePerUnit: 2},
		Quantities: []Quantity{
			{Name: "a", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(0), High: f64(10), Distribution: DistUniform}},
			{Name: "b", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(0), High: f64(10), Distribution: DistUniform}},
			{Name: "c", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(0), High: f64(10), Distribution: DistUniform}},
			{Name: "k", Kind: KindInput, Input: &QuantityInput{Shape: ShapeFixed, Value: f64(5)}},
			{Name: "y", Kind: KindFormula, Formula: "10 * a + b - 5 * c + k"},
		},
	}

	res, err := Run(req)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Sensitivity == nil || len(res.Sensitivity.Inputs) != 4 {
		t.Fatalf("unexpected sensitivity: %+v", res.Sensitivity)
	}
	inputs := res.Sensitivity.Inputs
	if inputs[0].Name != "a" || inputs[0].RankCorrelation <= 0.7 {
		t.Fatalf("expected 'a' as top positive driver, got %+v", inputs)
	}
	if inputs[1].Name != "c" || inputs[1].RankCorrelation >= -0.2 {
		t.Fatalf("expected 'c' as second negative driver, got %+v", inputs)
	}
	if inputs[2].Name != "b" || inputs[3].Name != "k" || inputs[3].RankCorrelation != 0 {
		t.Fatalf("expected 'b' then constant 'k' with rho=0, got %+v", inputs)
	}
	if len(inputs[0].Scatter) != MaxScatterPoints {
		t.Fatalf("scatter points = %d, want %d", len(inputs[0].Scatter), MaxScatterPoints)
	}
	shareSum := 0.0
	for _, in := range inputs {
		shareSum += in.Share
	}
	assertNear(t, "sensitivity share sum", shareSum, 1.0, 1e-9)

	if res.Decision == nil {
		t.Fatal("missing decision result")
	}
	if res.Decision.Recommended != DecisionAct || res.Decision.ActProbability <= 0.5 {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
	for _, entry := range res.Decision.Inputs {
		if entry.EVPPI > res.Decision.ExpectedValueOfPerfectInformation+1e-9 {
			t.Fatalf("EVPPI %g exceeded EVPI %g for %s", entry.EVPPI, res.Decision.ExpectedValueOfPerfectInformation, entry.Name)
		}
	}
}

func TestRunIsolatesBoundAndFormulaFailures(t *testing.T) {
	req := RunRequest{
		Seed:        9,
		SampleCount: 100,
		Quantities: []Quantity{
			{Name: "missing_src", Kind: KindInput, Input: &QuantityInput{
				Shape:  ShapeBound,
				Source: &InputSource{Kind: SourceCounterForecast, ProjectUUID: "11111111-2222-3333-4444-555555555555", Field: FieldRatePerDay},
			}},
			{Name: "downstream", Kind: KindFormula, Formula: "missing_src * 2"},
			{Name: "bad_div", Kind: KindFormula, Formula: "10 / 0"},
			{Name: "ok", Kind: KindFormula, Formula: "3 + 4"},
		},
	}
	res, err := Run(req)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	byName := indexResults(res.Quantities)
	if byName["missing_src"].Error == nil || byName["missing_src"].Error.Code != ErrSourceMissing {
		t.Fatalf("missing_src = %+v, want %s", byName["missing_src"], ErrSourceMissing)
	}
	if byName["downstream"].Error == nil || byName["downstream"].Error.Code != ErrUpstreamFailed {
		t.Fatalf("downstream = %+v, want %s", byName["downstream"], ErrUpstreamFailed)
	}
	if byName["bad_div"].Error == nil || byName["bad_div"].Error.Code != ErrFormulaEval {
		t.Fatalf("bad_div = %+v, want %s", byName["bad_div"], ErrFormulaEval)
	}
	if byName["ok"].Summary == nil || byName["ok"].Summary.Mean != 7 {
		t.Fatalf("ok = %+v, want mean 7", byName["ok"])
	}
}

func TestCalculateOverrides(t *testing.T) {
	quantities := []Quantity{
		{Name: "hours", Kind: KindInput, Input: &QuantityInput{Shape: ShapeRange, Low: f64(5), High: f64(15), Distribution: DistNormal}},
		{Name: "rate", Kind: KindInput, Input: &QuantityInput{Shape: ShapeFixed, Value: f64(100)}},
		{Name: "linked", Kind: KindInput, Input: &QuantityInput{
			Shape:  ShapeBound,
			Source: &InputSource{Kind: SourceCounterForecast, ProjectUUID: "11111111-2222-3333-4444-555555555555", Field: FieldCompletionDays},
		}},
		{Name: "total", Kind: KindFormula, Formula: "hours * rate + linked"},
	}

	res, err := Calculate(CalculateRequest{
		Quantities:  quantities,
		BoundValues: map[string]BoundValue{"linked": {Value: 50}},
	})
	if err != nil {
		t.Fatalf("Calculate baseline failed: %v", err)
	}
	if got := calcMap(res)["total"]; got != 1050 {
		t.Fatalf("baseline total = %v, want 1050", got)
	}

	res, err = Calculate(CalculateRequest{
		Quantities: quantities,
		Overrides:  map[string]float64{"hours": 2, "linked": 10},
	})
	if err != nil {
		t.Fatalf("Calculate override failed: %v", err)
	}
	if got := calcMap(res)["total"]; got != 210 {
		t.Fatalf("override total = %v, want 210", got)
	}

	if _, err := Calculate(CalculateRequest{Quantities: quantities, Overrides: map[string]float64{"nope": 1}}); !hasErrorCode(err, ErrUnknownReference) {
		t.Fatalf("unknown override err = %v, want %s", err, ErrUnknownReference)
	}
	if _, err := Calculate(CalculateRequest{Quantities: quantities, Overrides: map[string]float64{"hours": math.Inf(1)}}); !hasErrorCode(err, ErrNonFinite) {
		t.Fatalf("non-finite override err = %v, want %s", err, ErrNonFinite)
	}
}

func hasErrorCode(err error, code ErrorCode) bool {
	var typed *Error
	return errors.As(err, &typed) && typed.Code == code
}

func indexResults(items []QuantityResult) map[string]QuantityResult {
	out := make(map[string]QuantityResult, len(items))
	for _, item := range items {
		out[item.Name] = item
	}
	return out
}

func calcMap(res CalculateResult) map[string]float64 {
	out := make(map[string]float64, len(res.Values))
	for _, item := range res.Values {
		if item.Value != nil {
			out[item.Name] = *item.Value
		}
	}
	return out
}

func assertNear(t *testing.T, label string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s = %v, want %v (±%v)", label, got, want, tol)
	}
}
