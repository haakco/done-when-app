package modelcalc

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
)

// rangeZ is the 95th percentile of the standard normal distribution.
const rangeZ = 1.6448536269514722

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func newSeededRNG(seed int64) *rand.Rand {
	s1 := uint64(seed)
	s2 := s1 ^ 0x9e3779b97f4a7c15
	return rand.New(rand.NewPCG(s1, s2))
}

func validateInput(name string, input *QuantityInput) error {
	if input == nil {
		return newError(ErrInvalidInput, name, errors.New("input definition is required"))
	}
	if err := validateScale(input.Scale); err != nil {
		return newError(ErrInvalidInput, name, err)
	}
	var err error
	switch input.Shape {
	case ShapeFixed, ShapePoint:
		err = requireFinitePtr("value", input.Value)
	case ShapeRange:
		err = validateRangeInput(input)
	case ShapeProportion:
		err = validateProportionInput(input)
	case ShapeSamples:
		err = validateSamplesInput(input.Samples)
	case ShapeBound:
		err = validateSource(input.Source)
	default:
		err = fmt.Errorf("unsupported input shape %q", input.Shape)
	}
	if err != nil {
		return newError(ErrInvalidInput, name, err)
	}
	return nil
}

func validateScale(scale *float64) error {
	if scale == nil {
		return nil
	}
	return requireFinitePtr("scale", scale)
}

func validateRangeInput(input *QuantityInput) error {
	if err := requireFinitePtr("range low", input.Low); err != nil {
		return err
	}
	if err := requireFinitePtr("range high", input.High); err != nil {
		return err
	}
	if *input.Low >= *input.High {
		return errors.New("range low must be below high")
	}
	switch input.Distribution {
	case DistNormal, DistUniform:
		return rejectUnexpectedMode(input.Mode)
	case DistLogNormal:
		if *input.Low <= 0 {
			return errors.New("lognormal range needs low above 0")
		}
		return rejectUnexpectedMode(input.Mode)
	case DistTriangular, DistPERT:
		return validateMode(input.Mode, *input.Low, *input.High)
	default:
		return fmt.Errorf("unsupported range distribution %q", input.Distribution)
	}
}

func rejectUnexpectedMode(mode *float64) error {
	if mode != nil {
		return errors.New("mode is only valid for triangular and pert distributions")
	}
	return nil
}

func validateMode(mode *float64, low, high float64) error {
	if mode == nil {
		return nil
	}
	if math.IsNaN(*mode) || math.IsInf(*mode, 0) {
		return errors.New("mode must be a finite number")
	}
	if *mode < low || *mode > high {
		return errors.New("mode must be between low and high")
	}
	return nil
}

func validateProportionInput(input *QuantityInput) error {
	if input.Successes == nil || input.Trials == nil {
		return errors.New("proportion needs successes and trials")
	}
	if *input.Trials < 1 || *input.Trials > MaxTrials {
		return fmt.Errorf("trials must be 1 to %d", MaxTrials)
	}
	if *input.Successes < 0 || *input.Successes > *input.Trials {
		return errors.New("successes must be 0 to trials")
	}
	return nil
}

func validateSamplesInput(samples []float64) error {
	if len(samples) < MinSamplesPerInput || len(samples) > MaxSamplesPerInput {
		return fmt.Errorf("samples need %d to %d values", MinSamplesPerInput, MaxSamplesPerInput)
	}
	for i, v := range samples {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("samples[%d] is not a finite number", i)
		}
	}
	return nil
}

func validateSource(source *InputSource) error {
	if source == nil {
		return errors.New("bound input needs a source")
	}
	if !uuidPattern.MatchString(source.ProjectUUID) {
		return errors.New("source projectUuid must be a lowercase UUID")
	}
	switch source.Kind {
	case SourceCounterForecast:
		switch source.Field {
		case FieldCompletionDays, FieldDeadlineProbability, FieldRatePerDay:
			return nil
		default:
			return fmt.Errorf("unsupported source field %q", source.Field)
		}
	case SourceModelOutput:
		if !quantityNamePattern.MatchString(string(source.Field)) {
			return fmt.Errorf("unsupported model output field %q", source.Field)
		}
		return nil
	default:
		return fmt.Errorf("source kind must be %q or %q", SourceCounterForecast, SourceModelOutput)
	}
}

func requireFinitePtr(label string, v *float64) error {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return fmt.Errorf("%s must be a finite number", label)
	}
	return nil
}

type preparedInput struct {
	draw  func(rng *rand.Rand) float64
	scale float64
	bound bool
}

func prepareInput(input *QuantityInput) preparedInput {
	scale := 1.0
	if input.Scale != nil {
		scale = *input.Scale
	}
	switch input.Shape {
	case ShapeFixed, ShapePoint:
		v := *input.Value
		return preparedInput{draw: func(*rand.Rand) float64 { return v }, scale: scale}
	case ShapeRange:
		return prepareRangeInput(input, scale)
	case ShapeProportion:
		alpha := float64(*input.Successes) + 1
		beta := float64(*input.Trials-*input.Successes) + 1
		return preparedInput{
			draw:  func(rng *rand.Rand) float64 { return sampleBeta(rng, alpha, beta) },
			scale: scale,
		}
	case ShapeSamples:
		samples := append([]float64(nil), input.Samples...)
		return preparedInput{
			draw:  func(rng *rand.Rand) float64 { return samples[rng.IntN(len(samples))] },
			scale: scale,
		}
	case ShapeBound:
		return preparedInput{scale: scale, bound: true}
	default:
		return preparedInput{scale: scale}
	}
}

// prepareRangeInput converts low/high into sampling parameters.
// Normal, lognormal, and uniform treat [low, high] as a 90% interval (p5..p95)
// matching Custd's libs/go/measurement; triangular and PERT treat [low, high]
// as strict bounds with optional mode (defaulting to the midpoint).
func prepareRangeInput(input *QuantityInput, scale float64) preparedInput {
	lo, hi := *input.Low, *input.High
	switch input.Distribution {
	case DistNormal:
		mean, sd := (lo+hi)/2, (hi-lo)/(2*rangeZ)
		return preparedInput{
			draw:  func(rng *rand.Rand) float64 { return mean + rng.NormFloat64()*sd },
			scale: scale,
		}
	case DistLogNormal:
		logLo, logHi := math.Log(lo), math.Log(hi)
		mu, sigma := (logLo+logHi)/2, (logHi-logLo)/(2*rangeZ)
		return preparedInput{
			draw:  func(rng *rand.Rand) float64 { return math.Exp(mu + rng.NormFloat64()*sigma) },
			scale: scale,
		}
	case DistUniform:
		width := (hi - lo) / 0.9
		minV, maxV := lo-0.05*width, hi+0.05*width
		return preparedInput{
			draw:  func(rng *rand.Rand) float64 { return minV + rng.Float64()*(maxV-minV) },
			scale: scale,
		}
	case DistTriangular:
		mode := resolveMode(input.Mode, lo, hi)
		return preparedInput{
			draw:  func(rng *rand.Rand) float64 { return sampleTriangular(rng, lo, mode, hi) },
			scale: scale,
		}
	case DistPERT:
		mode := resolveMode(input.Mode, lo, hi)
		alpha := 1 + 4*(mode-lo)/(hi-lo)
		beta := 1 + 4*(hi-mode)/(hi-lo)
		return preparedInput{
			draw:  func(rng *rand.Rand) float64 { return lo + sampleBeta(rng, alpha, beta)*(hi-lo) },
			scale: scale,
		}
	default:
		return preparedInput{scale: scale}
	}
}

func resolveMode(mode *float64, lo, hi float64) float64 {
	if mode != nil {
		return *mode
	}
	return (lo + hi) / 2
}

func sampleTriangular(rng *rand.Rand, lo, mode, hi float64) float64 {
	span := hi - lo
	cutoff := (mode - lo) / span
	u := rng.Float64()
	if u < cutoff {
		return lo + math.Sqrt(u*span*(mode-lo))
	}
	return hi - math.Sqrt((1-u)*span*(hi-mode))
}

func sampleBeta(rng *rand.Rand, alpha, beta float64) float64 {
	x := sampleGamma(rng, alpha)
	y := sampleGamma(rng, beta)
	return x / (x + y)
}

func sampleGamma(rng *rand.Rand, shape float64) float64 {
	if shape < 1 {
		u := positiveUniform(rng)
		return sampleGamma(rng, shape+1) * math.Pow(u, 1/shape)
	}
	shift := shape - 1.0/3.0
	scale := 1 / math.Sqrt(9*shift)
	for {
		z := rng.NormFloat64()
		v := 1 + scale*z
		if v <= 0 {
			continue
		}
		v = v * v * v
		u := positiveUniform(rng)
		if u < 1-0.0331*z*z*z*z || math.Log(u) < 0.5*z*z+shift*(1-v+math.Log(v)) {
			return shift * v
		}
	}
}

func positiveUniform(rng *rand.Rand) float64 {
	for {
		if u := rng.Float64(); u > 0 {
			return u
		}
	}
}
