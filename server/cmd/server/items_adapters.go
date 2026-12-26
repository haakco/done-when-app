package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/config"
	"github.com/haakco/done-when-app/server/internal/forecast"
	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/internal/modelcalc"
)

const (
	hoursPerDay   = 24
	minutesPerDay = 24 * 60
	secondsPerDay = 24 * 60 * 60
)

type forecastAdapter struct{}

func (forecastAdapter) RunForecast(ctx context.Context, in items.ForecastInput) (items.ForecastRunDTO, error) {
	obs := make([]forecast.Observation, 0, len(in.Observations))
	for _, o := range in.Observations {
		obs = append(obs, forecast.Observation{ObservedAt: o.ObservedAt, Value: o.Value})
	}
	var priorRuns [][]forecast.Observation
	if len(in.PriorRuns) > 0 {
		priorRuns = make([][]forecast.Observation, 0, len(in.PriorRuns))
		for _, runObs := range in.PriorRuns {
			converted := make([]forecast.Observation, 0, len(runObs))
			for _, o := range runObs {
				converted = append(converted, forecast.Observation{ObservedAt: o.ObservedAt, Value: o.Value})
			}
			priorRuns = append(priorRuns, converted)
		}
	}
	direction := in.CompletionDirection
	if direction == "" && in.ProjectKind == forecast.KindRunwayForecast {
		direction = forecast.DirectionDecrease
	}
	method := normalizeForecastMethod(in.Method)
	sims := in.SampleCount
	if sims <= 0 {
		sims = forecast.DefaultSimulations
	}
	if sims > forecast.MaxSimulations {
		sims = forecast.MaxSimulations
	}
	res, err := forecast.RunContext(ctx, forecast.ProjectInput{
		Kind:           in.ProjectKind,
		Method:         method,
		ForecastFrom:   in.ForecastFrom,
		DeliveryTarget: in.TargetDate,
		Observations:   obs,
		PriorRuns:      priorRuns,
		Target: forecast.Target{
			Value:     in.TargetValue,
			Direction: direction,
		},
		Seed:        in.Seed,
		Simulations: sims,
	})
	if err != nil {
		return items.ForecastRunDTO{}, err
	}
	return buildForecastRunDTO(in, res, sims)
}

func normalizeForecastMethod(method string) string {
	switch method {
	case "", items.ForecastMethodBootstrap:
		return forecast.MethodBootstrapRate
	case items.ForecastMethodBayesian:
		return forecast.MethodBayesianLinear
	case items.ForecastMethodSeasonal7:
		return forecast.MethodSeasonal7Day
	default:
		return method
	}
}

func buildForecastRunDTO(in items.ForecastInput, res forecast.RunResult, sims int) (items.ForecastRunDTO, error) {
	percentiles := map[string]string{}
	addTimePct(percentiles, "p10", res.Percentiles.P10)
	addTimePct(percentiles, "p25", res.Percentiles.P25)
	addTimePct(percentiles, "p50", res.Percentiles.P50)
	addTimePct(percentiles, "p75", res.Percentiles.P75)
	addTimePct(percentiles, "p85", res.Percentiles.P85)
	addTimePct(percentiles, "p90", res.Percentiles.P90)
	addTimePct(percentiles, "p95", res.Percentiles.P95)

	warnings := make([]items.ForecastWarningDTO, 0, len(res.Warnings))
	for _, w := range res.Warnings {
		warnings = append(warnings, items.ForecastWarningDTO{Code: w.Code, Severity: items.ForecastSeverityWarning, Message: w.Message})
	}
	counterJSON, err := encodeCounter(res, in.PooledRuns)
	if err != nil {
		return items.ForecastRunDTO{}, err
	}
	dto := items.ForecastRunDTO{
		ForecastRunUUID: uuid.NewString(),
		ProjectUUID:     in.ProjectUUID,
		Status:          res.Status,
		Method:          in.Method,
		GeneratedAt:     res.GeneratedAt.UTC().Format(time.RFC3339Nano),
		InputCount:      res.InputCount,
		SampleCount:     sims,
		Seed:            in.Seed,
		Percentiles:     percentiles,
		Warnings:        warnings,
		Provenance: map[string]string{
			"engine": "done-when-forecast-v1",
			"method": res.Method,
		},
		Counter: counterJSON,
	}
	if in.ForecastFrom != nil {
		dto.ForecastFrom = in.ForecastFrom.UTC().Format(time.RFC3339Nano)
	}
	return dto, nil
}

func addTimePct(dst map[string]string, key string, t *time.Time) {
	if t != nil {
		dst[key] = t.UTC().Format(time.RFC3339Nano)
	}
}

// encodeCounter returns no result when there was too little history to simulate.
func encodeCounter(res forecast.RunResult, pooledRuns int) (json.RawMessage, error) {
	if res.ArrivalHistogram == nil {
		return nil, nil
	}
	counter := items.ForecastCounterDTO{
		DeadlineProbability: res.ProbabilityOnTime,
		Rate: items.ForecastRateDTO{
			PerDay:    res.RatePerDay,
			PerHour:   res.RatePerDay / hoursPerDay,
			PerMinute: res.RatePerDay / minutesPerDay,
			PerSecond: res.RatePerDay / secondsPerDay,
		},
		PooledRunCount: max(1, pooledRuns),
		Detail: items.ForecastDetailDTO{
			ArrivalHistogram: buildHistogramDTO(*res.ArrivalHistogram),
			PosteriorLines:   buildPosteriorLineDTOs(res.PosteriorLines),
		},
	}
	if res.CompletionInterval != nil {
		counter.CompletionInterval = &items.ForecastIntervalDTO{
			Confidence: forecast.IntervalConfidence,
			Lower:      res.CompletionInterval.Lower,
			Upper:      res.CompletionInterval.Upper,
		}
	}
	raw, err := json.Marshal(counter)
	if err != nil {
		return nil, fmt.Errorf("encode counter result: %w", err)
	}
	return raw, nil
}

func buildHistogramDTO(histogram forecast.ArrivalHistogram) items.ForecastHistogramDTO {
	bins := make([]items.ForecastHistogramBinDTO, 0, len(histogram.Bins))
	for _, bin := range histogram.Bins {
		bins = append(bins, items.ForecastHistogramBinDTO{Start: bin.Start, End: bin.End, Count: bin.Count})
	}
	return items.ForecastHistogramDTO{Bins: bins, NeverCount: histogram.NeverCount}
}

func buildPosteriorLineDTOs(lines []forecast.PosteriorLine) []items.ForecastLineDTO {
	out := make([]items.ForecastLineDTO, 0, len(lines))
	for _, line := range lines {
		points := make([]items.ForecastPointDTO, 0, len(line.Points))
		for _, point := range line.Points {
			points = append(points, items.ForecastPointDTO{At: point.At, Value: point.Value})
		}
		out = append(out, items.ForecastLineDTO{Points: points})
	}
	return out
}

type modelCalcAdapter struct{}

func (modelCalcAdapter) RunModel(ctx context.Context, in items.ModelCalcInput) (items.ModelCalcOutput, error) {
	var quantities []modelcalc.Quantity
	if err := json.Unmarshal(in.Quantities, &quantities); err != nil {
		return items.ModelCalcOutput{}, fmt.Errorf("decode model quantities: %w", err)
	}
	if err := applyModelOverrides(quantities, in.Overrides); err != nil {
		return items.ModelCalcOutput{}, err
	}
	boundValues := make(map[string]modelcalc.BoundValue, len(in.BoundValues))
	for _, b := range in.BoundValues {
		if b.Value != nil && !math.IsNaN(*b.Value) && !math.IsInf(*b.Value, 0) {
			boundValues[b.Quantity] = modelcalc.BoundValue{Value: *b.Value}
		} else {
			reason := b.Detail
			if reason == "" {
				reason = b.State
			}
			boundValues[b.Quantity] = modelcalc.BoundValue{Missing: reason}
		}
	}
	req := modelcalc.RunRequest{
		Quantities:        quantities,
		BoundValues:       boundValues,
		Seed:              in.Seed,
		SampleCount:       in.SampleCount,
		SensitivityOutput: in.SensitivityOutput,
	}
	if in.Decision != nil {
		req.Decision = &modelcalc.Decision{
			Output:       in.Decision.Output,
			Threshold:    in.Decision.Threshold,
			ValuePerUnit: in.Decision.ValuePerUnit,
		}
		if in.Decision.MinimumWorthwhile != nil {
			req.Decision.MinimumWorthwhile = *in.Decision.MinimumWorthwhile
		}
	}
	res, err := modelcalc.RunContext(ctx, req)
	if err != nil {
		return items.ModelCalcOutput{}, err
	}
	return marshalModelCalcOutput(res, in.Outputs, in.BoundValues)
}

func applyModelOverrides(quantities []modelcalc.Quantity, overrides []items.ModelInputOverrideDTO) error {
	if len(overrides) == 0 {
		return nil
	}
	byName := make(map[string]json.RawMessage, len(overrides))
	for _, o := range overrides {
		byName[o.Name] = o.Input
	}
	for i := range quantities {
		raw, ok := byName[quantities[i].Name]
		if !ok {
			continue
		}
		var input modelcalc.QuantityInput
		if err := json.Unmarshal(raw, &input); err != nil {
			return fmt.Errorf("decode override for %q: %w", quantities[i].Name, err)
		}
		quantities[i].Input = &input
	}
	return nil
}

func marshalModelCalcOutput(res modelcalc.RunResult, outputs []string, bound []items.BoundInputDTO) (items.ModelCalcOutput, error) {
	selected := res.Quantities
	if len(outputs) > 0 {
		want := make(map[string]bool, len(outputs))
		for _, name := range outputs {
			want[name] = true
		}
		filtered := make([]modelcalc.QuantityResult, 0, len(outputs))
		for _, q := range res.Quantities {
			if want[q.Name] {
				filtered = append(filtered, q)
			}
		}
		selected = filtered
	}
	qBytes, err := json.Marshal(selected)
	if err != nil {
		return items.ModelCalcOutput{}, err
	}
	var sBytes json.RawMessage
	if res.Sensitivity != nil {
		sBytes, err = json.Marshal(res.Sensitivity)
		if err != nil {
			return items.ModelCalcOutput{}, err
		}
	}
	var iBytes json.RawMessage
	if res.Decision != nil {
		iBytes, err = json.Marshal(res.Decision)
		if err != nil {
			return items.ModelCalcOutput{}, err
		}
	}
	return items.ModelCalcOutput{
		Quantities:  qBytes,
		Sensitivity: sBytes,
		Information: iBytes,
		BoundInputs: bound,
	}, nil
}

func buildVerifiedEmailLookup(cfg config.Config) items.VerifiedEmailLookup {
	if cfg.AuthIssuer == "" {
		return nil
	}
	userinfo := auth.NewUserinfoClient(cfg.AuthIssuer, nil)
	return func(ctx context.Context, account items.AccountIdentity) (string, error) {
		email, err := userinfo.VerifiedEmail(ctx, account.AccessToken, account.PrincipalID)
		if errors.Is(err, auth.ErrTokenRefused) {
			return "", fmt.Errorf("%w: %w", items.ErrUserRefused, err)
		}
		if errors.Is(err, auth.ErrUserinfoUnavailable) {
			return "", fmt.Errorf("%w: %w", items.ErrUserUnavailable, err)
		}
		return email, err
	}
}

func buildAccountVerifier(verifier *auth.MultiAudienceVerifier) items.AccountVerifier {
	if verifier == nil {
		return nil
	}
	return func(ctx context.Context, token string) (items.AccountIdentity, error) {
		owner, _, err := verifier.Verify(ctx, token)
		if err != nil {
			if errors.Is(err, auth.ErrKeysUnavailable) {
				return items.AccountIdentity{}, items.ErrUserUnavailable
			}
			return items.AccountIdentity{}, items.ErrUserRefused
		}
		return items.AccountIdentity{
			PrincipalID: owner.ID,
		}, nil
	}
}
