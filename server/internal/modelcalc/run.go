package modelcalc

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"sort"
)

var quantityNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

type compiledQuantity struct {
	name    string
	kind    QuantityKind
	input   *preparedInput
	formula *ParsedFormula
}

func (q *compiledQuantity) refs() []string {
	if q.formula == nil {
		return nil
	}
	return q.formula.References()
}

type compiledModel struct {
	quantities map[string]*compiledQuantity
	declared   []string
	order      []string
}

// ValidateQuantities validates uniqueness, definitions, input shapes, formulas,
// unknown references, and acyclicity via Kahn's algorithm.
func ValidateQuantities(quantities []Quantity) error {
	_, err := compileModel(quantities)
	return err
}

func compileModel(quantities []Quantity) (*compiledModel, error) {
	if len(quantities) == 0 || len(quantities) > MaxQuantities {
		return nil, newError(ErrInvalidQuantityCount, "",
			fmt.Errorf("model has %d quantities; it needs 1 to %d", len(quantities), MaxQuantities))
	}
	m := &compiledModel{
		quantities: make(map[string]*compiledQuantity, len(quantities)),
		declared:   make([]string, 0, len(quantities)),
	}
	for i := range quantities {
		q, err := compileQuantity(&quantities[i])
		if err != nil {
			return nil, err
		}
		if _, exists := m.quantities[q.name]; exists {
			return nil, newError(ErrDuplicateQuantity, q.name, errors.New("quantity name is duplicated"))
		}
		m.quantities[q.name] = q
		m.declared = append(m.declared, q.name)
	}
	order, err := topoSort(m)
	if err != nil {
		return nil, err
	}
	m.order = order
	return m, nil
}

func compileQuantity(q *Quantity) (*compiledQuantity, error) {
	if !quantityNamePattern.MatchString(q.Name) {
		return nil, newError(ErrInvalidQuantity, q.Name,
			errors.New("name must start with a letter or _, then letters, digits, or _"))
	}
	switch q.Kind {
	case KindInput:
		if q.Formula != "" {
			return nil, newError(ErrInvalidQuantity, q.Name, errors.New("input quantity cannot carry a formula"))
		}
		if err := validateInput(q.Name, q.Input); err != nil {
			return nil, err
		}
		prepared := prepareInput(q.Input)
		return &compiledQuantity{name: q.Name, kind: KindInput, input: &prepared}, nil
	case KindFormula:
		if q.Input != nil {
			return nil, newError(ErrInvalidQuantity, q.Name, errors.New("formula quantity cannot carry an input"))
		}
		parsed, err := ParseFormula(q.Formula)
		if err != nil {
			return nil, retagQuantity(q.Name, err)
		}
		return &compiledQuantity{name: q.Name, kind: KindFormula, formula: parsed}, nil
	default:
		return nil, newError(ErrInvalidQuantity, q.Name, fmt.Errorf("kind must be %q or %q", KindInput, KindFormula))
	}
}

func retagQuantity(name string, err error) error {
	var typed *Error
	if errors.As(err, &typed) {
		return newError(typed.Code, name, typed.cause)
	}
	return newError(ErrFormulaSyntax, name, err)
}

func topoSort(m *compiledModel) ([]string, error) {
	inDegree := make(map[string]int, len(m.declared))
	dependents := make(map[string][]string, len(m.declared))
	for _, name := range m.declared {
		inDegree[name] = 0
	}
	for _, name := range m.declared {
		for _, ref := range m.quantities[name].refs() {
			if m.quantities[ref] == nil {
				return nil, newError(ErrUnknownReference, name, fmt.Errorf("references unknown quantity %q", ref))
			}
			inDegree[name]++
			dependents[ref] = append(dependents[ref], name)
		}
	}
	return kahnOrder(m.declared, inDegree, dependents)
}

func kahnOrder(declared []string, inDegree map[string]int, dependents map[string][]string) ([]string, error) {
	queue := make([]string, 0, len(declared))
	for _, name := range declared {
		if inDegree[name] == 0 {
			queue = append(queue, name)
		}
	}
	order := make([]string, 0, len(declared))
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		order = append(order, cur)
		for _, next := range dependents[cur] {
			inDegree[next]--
			if inDegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if len(order) != len(declared) {
		return nil, newError(ErrCycle, "", errors.New("model contains a dependency cycle"))
	}
	return order, nil
}

// Run executes a deterministic seeded Monte Carlo simulation across all quantities.
func Run(req RunRequest) (RunResult, error) {
	count, err := resolveSampleCount(req.SampleCount)
	if err != nil {
		return RunResult{}, err
	}
	model, err := compileModel(req.Quantities)
	if err != nil {
		return RunResult{}, err
	}
	if err := validateRunTargets(model, req.SensitivityOutput, req.Decision); err != nil {
		return RunResult{}, err
	}
	state := &runState{
		model:    model,
		count:    count,
		rng:      newSeededRNG(req.Seed),
		bound:    req.BoundValues,
		values:   make(map[string][]float64, len(model.order)),
		failures: make(map[string]*Error),
	}
	state.evaluateAll()
	result := RunResult{
		Seed:        req.Seed,
		SampleCount: count,
		Quantities:  state.summaries(),
	}
	state.populateAnalysis(&req, &result)
	return result, nil
}

func resolveSampleCount(requested int) (int, error) {
	if requested == 0 {
		return DefaultSampleCount, nil
	}
	if requested < MinSampleCount || requested > MaxSampleCount {
		return 0, newError(ErrInvalidSampleCount, "",
			fmt.Errorf("sample count %d must be between %d and %d", requested, MinSampleCount, MaxSampleCount))
	}
	return requested, nil
}

func validateRunTargets(m *compiledModel, sensitivityOutput string, decision *Decision) error {
	if sensitivityOutput != "" && m.quantities[sensitivityOutput] == nil {
		return newError(ErrUnknownOutput, sensitivityOutput, errors.New("sensitivity output is not a quantity"))
	}
	if decision == nil {
		return nil
	}
	if decision.Output == "" || m.quantities[decision.Output] == nil {
		return newError(ErrUnknownOutput, decision.Output, errors.New("decision output is not a quantity"))
	}
	if math.IsNaN(decision.Threshold) || math.IsInf(decision.Threshold, 0) ||
		math.IsNaN(decision.ValuePerUnit) || math.IsInf(decision.ValuePerUnit, 0) ||
		decision.ValuePerUnit <= 0 {
		return newError(ErrInvalidDecision, decision.Output,
			errors.New("decision needs a finite threshold and a positive valuePerUnit"))
	}
	return nil
}

type runState struct {
	model    *compiledModel
	count    int
	rng      *rand.Rand
	bound    map[string]BoundValue
	values   map[string][]float64
	failures map[string]*Error
}

func (s *runState) evaluateAll() {
	env := make(map[string]float64, len(s.model.order))
	for _, name := range s.model.order {
		q := s.model.quantities[name]
		if fail := s.upstreamFailure(q); fail != nil {
			s.failures[name] = fail
			continue
		}
		samples, fail := s.evalQuantity(q, env)
		if fail != nil {
			s.failures[name] = fail
			continue
		}
		s.values[name] = samples
	}
}

func (s *runState) upstreamFailure(q *compiledQuantity) *Error {
	for _, ref := range q.refs() {
		if s.failures[ref] != nil {
			return newError(ErrUpstreamFailed, q.name, fmt.Errorf("reads failed quantity %q", ref))
		}
	}
	return nil
}

func (s *runState) evalQuantity(q *compiledQuantity, env map[string]float64) ([]float64, *Error) {
	if q.kind == KindInput {
		return s.sampleInput(q)
	}
	samples := make([]float64, s.count)
	for i := range s.count {
		for _, ref := range q.refs() {
			env[ref] = s.values[ref][i]
		}
		val, err := q.formula.Eval(env)
		if err != nil {
			return nil, newError(ErrFormulaEval, q.name, fmt.Errorf("trial %d: %w", i, err))
		}
		samples[i] = val
	}
	return samples, nil
}

func (s *runState) sampleInput(q *compiledQuantity) ([]float64, *Error) {
	if q.input.bound {
		val, fail := resolveBound(q.name, s.bound, q.input.scale)
		if fail != nil {
			return nil, fail
		}
		samples := make([]float64, s.count)
		for i := range samples {
			samples[i] = val
		}
		return samples, nil
	}
	samples := make([]float64, s.count)
	for i := range samples {
		v := q.input.draw(s.rng) * q.input.scale
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, newError(ErrNonFinite, q.name, fmt.Errorf("sample %d is not finite", i))
		}
		samples[i] = v
	}
	return samples, nil
}

func resolveBound(name string, bound map[string]BoundValue, scale float64) (float64, *Error) {
	val, ok := bound[name]
	switch {
	case !ok:
		return 0, newError(ErrSourceMissing, name, errors.New("bound source was not resolved"))
	case val.Missing != "":
		return 0, newError(ErrSourceMissing, name, errors.New(val.Missing))
	}
	scaled := val.Value * scale
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
		return 0, newError(ErrSourceMissing, name, errors.New("bound source value is not finite"))
	}
	return scaled, nil
}

func (s *runState) summaries() []QuantityResult {
	buf := make([]float64, 0, s.count)
	results := make([]QuantityResult, 0, len(s.model.declared))
	for _, name := range s.model.declared {
		res := QuantityResult{Name: name, Error: s.failures[name]}
		if res.Error == nil {
			buf = append(buf[:0], s.values[name]...)
			summary := summarizeSamples(s.values[name], buf)
			res.Summary = &summary
		}
		results = append(results, res)
	}
	return results
}

func summarizeSamples(samples, sorted []float64) QuantitySummary {
	slices.Sort(sorted)
	mean, sd := meanAndStdDev(samples)
	return QuantitySummary{
		Mean:   mean,
		StdDev: sd,
		Min:    sorted[0],
		Max:    sorted[len(sorted)-1],
		Percentiles: Percentiles{
			P5:  interpolateSorted(sorted, 0.05),
			P10: interpolateSorted(sorted, 0.10),
			P25: interpolateSorted(sorted, 0.25),
			P50: interpolateSorted(sorted, 0.50),
			P75: interpolateSorted(sorted, 0.75),
			P90: interpolateSorted(sorted, 0.90),
			P95: interpolateSorted(sorted, 0.95),
		},
		Histogram: buildHistogram(sorted),
	}
}

func meanAndStdDev(samples []float64) (float64, float64) {
	mean := meanOf(samples)
	if len(samples) < 2 {
		return mean, 0
	}
	sumSq := 0.0
	for _, v := range samples {
		d := v - mean
		sumSq += d * d
	}
	return mean, math.Sqrt(sumSq / float64(len(samples)-1))
}

func meanOf(samples []float64) float64 {
	total := 0.0
	for _, v := range samples {
		total += v
	}
	return total / float64(len(samples))
}

func interpolateSorted(sorted []float64, p float64) float64 {
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	w := pos - float64(lo)
	return sorted[lo]*(1-w) + sorted[hi]*w
}

func buildHistogram(sorted []float64) Histogram {
	lo, hi := sorted[0], sorted[len(sorted)-1]
	width := (hi - lo) / HistogramBinCount
	counts := make([]int, HistogramBinCount)
	for _, v := range sorted {
		bin := 0
		if width > 0 {
			bin = min(int((v-lo)/width), HistogramBinCount-1)
		}
		counts[bin]++
	}
	bins := make([]HistogramBin, HistogramBinCount)
	for i := range bins {
		bLo := lo + float64(i)*width
		bHi := bLo + width
		if i == HistogramBinCount-1 {
			bHi = hi
		}
		bins[i] = HistogramBin{Min: bLo, Max: bHi, Count: counts[i]}
	}
	return Histogram{Min: lo, Max: hi, Counts: counts, Bins: bins}
}

func (s *runState) populateAnalysis(req *RunRequest, result *RunResult) {
	inputs := s.successfulInputs()
	scratch := newRankScratch(s.count)
	inputRanks := make(map[string][]float64, len(inputs))
	for _, name := range inputs {
		inputRanks[name] = slices.Clone(scratch.ranks(s.values[name]))
	}
	primary := primarySensitivityOutput(s.model, req)
	for _, name := range s.model.declared {
		if s.model.quantities[name].kind != KindFormula || s.values[name] == nil {
			continue
		}
		sens := s.computeSensitivity(name, inputs, inputRanks, scratch)
		result.Sensitivities = append(result.Sensitivities, sens)
		if name == primary {
			copied := sens
			result.Sensitivity = &copied
		}
	}
	if result.Sensitivity == nil && primary != "" && s.values[primary] != nil {
		sens := s.computeSensitivity(primary, inputs, inputRanks, scratch)
		result.Sensitivity = &sens
	}
	if req.Decision != nil && s.values[req.Decision.Output] != nil {
		dec := evaluateDecision(req.Decision, s.values[req.Decision.Output], inputs, s.values, scratch)
		result.Decision = &dec
	}
}

func primarySensitivityOutput(m *compiledModel, req *RunRequest) string {
	if req.SensitivityOutput != "" {
		return req.SensitivityOutput
	}
	if req.Decision != nil {
		return req.Decision.Output
	}
	for _, name := range m.declared {
		if m.quantities[name].kind == KindFormula {
			return name
		}
	}
	return ""
}

func (s *runState) successfulInputs() []string {
	var inputs []string
	for _, name := range s.model.order {
		if s.model.quantities[name].kind == KindInput && s.values[name] != nil {
			inputs = append(inputs, name)
		}
	}
	return inputs
}

func (s *runState) computeSensitivity(
	output string,
	inputs []string,
	inputRanks map[string][]float64,
	scratch *rankScratch,
) SensitivityResult {
	outSamples := s.values[output]
	outRanks := slices.Clone(scratch.ranks(outSamples))
	entries := make([]SensitivityEntry, 0, len(inputs))
	totalAbs := 0.0
	for _, name := range inputs {
		if name == output {
			continue
		}
		rho := pearson(inputRanks[name], outRanks)
		totalAbs += math.Abs(rho)
		entries = append(entries, SensitivityEntry{
			Name:            name,
			RankCorrelation: rho,
			Scatter:         buildScatter(s.values[name], outSamples),
		})
	}
	for i := range entries {
		if totalAbs > 0 {
			entries[i].Share = math.Abs(entries[i].RankCorrelation) / totalAbs
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return math.Abs(entries[i].RankCorrelation) > math.Abs(entries[j].RankCorrelation)
	})
	return SensitivityResult{Output: output, Inputs: entries}
}

func buildScatter(inSamples, outSamples []float64) []ScatterPoint {
	n := min(len(inSamples), MaxScatterPoints)
	points := make([]ScatterPoint, n)
	for i := range n {
		points[i] = ScatterPoint{Input: inSamples[i], Output: outSamples[i]}
	}
	return points
}

type rankScratch struct {
	order  []int
	ranked []float64
}

func newRankScratch(size int) *rankScratch {
	return &rankScratch{order: make([]int, size), ranked: make([]float64, size)}
}

func (r *rankScratch) ranks(values []float64) []float64 {
	for i := range r.order {
		r.order[i] = i
	}
	slices.SortFunc(r.order, func(a, b int) int { return cmp.Compare(values[a], values[b]) })
	for start := 0; start < len(r.order); {
		end := start + 1
		for end < len(r.order) && values[r.order[end]] == values[r.order[start]] {
			end++
		}
		avg := float64(start+end+1) / 2
		for _, idx := range r.order[start:end] {
			r.ranked[idx] = avg
		}
		start = end
	}
	return r.ranked
}

func pearson(x, y []float64) float64 {
	meanX, meanY := meanOf(x), meanOf(y)
	cov, varX, varY := 0.0, 0.0, 0.0
	for i := range x {
		dx, dy := x[i]-meanX, y[i]-meanY
		cov += dx * dy
		varX += dx * dx
		varY += dy * dy
	}
	if varX == 0 || varY == 0 {
		return 0
	}
	return cov / math.Sqrt(varX*varY)
}

func evaluateDecision(
	d *Decision,
	outSamples []float64,
	inputs []string,
	allValues map[string][]float64,
	scratch *rankScratch,
) DecisionResult {
	trialValues := make([]float64, len(outSamples))
	acts := 0
	for i, sample := range outSamples {
		trialValues[i] = d.ValuePerUnit * (sample - d.Threshold)
		if sample > d.Threshold {
			acts++
		}
	}
	act := meanOf(trialValues) > 0
	recommended := DecisionHold
	if act {
		recommended = DecisionAct
	}
	evpi := 0.0
	for _, v := range trialValues {
		evpi += recoveredValue(act, v)
	}
	evpi /= float64(len(outSamples))
	entries := rankEVPPI(inputs, d.Output, allValues, trialValues, act, scratch)
	return DecisionResult{
		Output:                            d.Output,
		Threshold:                         d.Threshold,
		Recommended:                       recommended,
		ActProbability:                    float64(acts) / float64(len(outSamples)),
		ExpectedValueOfPerfectInformation: evpi,
		Inputs:                            entries,
	}
}

func recoveredValue(act bool, total float64) float64 {
	if act {
		return math.Max(-total, 0)
	}
	return math.Max(total, 0)
}

func rankEVPPI(
	inputs []string,
	output string,
	allValues map[string][]float64,
	trialValues []float64,
	act bool,
	scratch *rankScratch,
) []InformationValueEntry {
	entries := make([]InformationValueEntry, 0, len(inputs))
	total := 0.0
	for _, name := range inputs {
		if name == output {
			continue
		}
		evppi := binnedEVPPI(scratch, allValues[name], trialValues, act)
		total += evppi
		entries = append(entries, InformationValueEntry{Name: name, EVPPI: evppi})
	}
	for i := range entries {
		if total > 0 {
			entries[i].Share = entries[i].EVPPI / total
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].EVPPI > entries[j].EVPPI
	})
	return entries
}

func binnedEVPPI(scratch *rankScratch, input, trialValues []float64, act bool) float64 {
	scratch.ranks(input)
	count := len(scratch.order)
	bins := max(int(math.Sqrt(float64(count))), 1)
	total := 0.0
	for b := range bins {
		start, end := b*count/bins, (b+1)*count/bins
		binTotal := 0.0
		for _, idx := range scratch.order[start:end] {
			binTotal += trialValues[idx]
		}
		total += recoveredValue(act, binTotal)
	}
	return total / float64(count)
}

// Calculate performs deterministic point evaluation using optional input overrides.
func Calculate(req CalculateRequest) (CalculateResult, error) {
	model, err := compileModel(req.Quantities)
	if err != nil {
		return CalculateResult{}, err
	}
	if err := validateOverrides(model, req.Overrides); err != nil {
		return CalculateResult{}, err
	}
	env := make(map[string]float64, len(model.order))
	failures := make(map[string]*Error)
	for _, name := range model.order {
		q := model.quantities[name]
		val, fail := calculateQuantity(q, req.Overrides, req.BoundValues, env, failures)
		if fail != nil {
			failures[name] = fail
			continue
		}
		env[name] = val
	}
	return buildCalculateResult(model.declared, env, failures), nil
}

func validateOverrides(m *compiledModel, overrides map[string]float64) error {
	for name, v := range overrides {
		if m.quantities[name] == nil {
			return newError(ErrUnknownReference, name, errors.New("override references unknown quantity"))
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return newError(ErrNonFinite, name, errors.New("override value must be finite"))
		}
	}
	return nil
}

func calculateQuantity(
	q *compiledQuantity,
	overrides map[string]float64,
	bound map[string]BoundValue,
	env map[string]float64,
	failures map[string]*Error,
) (float64, *Error) {
	if ov, ok := overrides[q.name]; ok {
		return ov, nil
	}
	if q.kind == KindInput {
		if q.input.bound {
			return resolveBound(q.name, bound, q.input.scale)
		}
		val := q.input.point * q.input.scale
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return 0, newError(ErrNonFinite, q.name, errors.New("point value is not finite"))
		}
		return val, nil
	}
	for _, ref := range q.refs() {
		if failures[ref] != nil {
			return 0, newError(ErrUpstreamFailed, q.name, fmt.Errorf("reads failed quantity %q", ref))
		}
	}
	val, err := q.formula.Eval(env)
	if err != nil {
		return 0, newError(ErrFormulaEval, q.name, err)
	}
	return val, nil
}

func buildCalculateResult(declared []string, env map[string]float64, failures map[string]*Error) CalculateResult {
	values := make([]CalculateValue, 0, len(declared))
	for _, name := range declared {
		entry := CalculateValue{Name: name, Error: failures[name]}
		if entry.Error == nil {
			v := env[name]
			entry.Value = &v
		}
		values = append(values, entry)
	}
	return CalculateResult{Values: values}
}
