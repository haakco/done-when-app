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
	"github.com/haakco/done-when-app/server/internal/forecast"
	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/internal/modelcalc"
)

type forecastAdapter struct{}

func (forecastAdapter) RunForecast(_ context.Context, in items.ForecastInput) (items.ForecastRunDTO, error) {
	obs := make([]forecast.Observation, 0, len(in.Observations))
	for _, o := range in.Observations {
		obs = append(obs, forecast.Observation{ObservedAt: o.ObservedAt, Value: o.Value})
	}
	direction := forecast.DirectionIncrease
	if in.ProjectKind == forecast.KindRunwayForecast {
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
	res, err := forecast.Run(forecast.ProjectInput{
		Kind:           in.ProjectKind,
		Method:         method,
		ForecastFrom:   in.ForecastFrom,
		DeliveryTarget: in.TargetDate,
		Observations:   obs,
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
		warnings = append(warnings, items.ForecastWarningDTO{Code: w.Code, Message: w.Message})
	}
	counterJSON, err := json.Marshal(buildCounterPayload(res))
	if err != nil {
		return items.ForecastRunDTO{}, fmt.Errorf("encode counter payload: %w", err)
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

func buildCounterPayload(res forecast.RunResult) map[string]any {
	payload := map[string]any{
		"ratePerDay":    res.RatePerDay,
		"remainingWork": res.RemainingWork,
		"neverFraction": res.NeverFraction,
		"remainingDays": res.RemainingDays,
	}
	if res.ProbabilityOnTime != nil {
		payload["probabilityOnTime"] = *res.ProbabilityOnTime
	}
	if res.CompletionInterval != nil {
		payload["completionInterval"] = res.CompletionInterval
	}
	if res.ArrivalHistogram != nil {
		payload["arrivalHistogram"] = res.ArrivalHistogram
	}
	if len(res.PosteriorLines) > 0 {
		payload["posteriorLines"] = res.PosteriorLines
	}
	return payload
}

type modelCalcAdapter struct{}

func (modelCalcAdapter) RunModel(_ context.Context, in items.ModelCalcInput) (items.ModelCalcOutput, error) {
	var quantities []modelcalc.Quantity
	if err := json.Unmarshal(in.Quantities, &quantities); err != nil {
		return items.ModelCalcOutput{}, fmt.Errorf("decode model quantities: %w", err)
	}
	if err := applyModelOverrides(quantities, in.Overrides); err != nil {
		return items.ModelCalcOutput{}, err
	}
	boundValues := make(map[string]modelcalc.BoundValue, len(in.BoundValues))
	for _, b := range in.BoundValues {
		if b.Value != nil && math.IsNaN(*b.Value) == false && !math.IsInf(*b.Value, 0) {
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
	res, err := modelcalc.Run(req)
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
