package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/items"
)

func forecastInput(count int) items.ForecastInput {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	deadline := base.Add(30 * 24 * time.Hour)
	obs := make([]items.ObservationInput, 0, count)
	for i := range count {
		obs = append(obs, items.ObservationInput{
			ObservedAt: base.Add(time.Duration(i) * 24 * time.Hour),
			Value:      float64(i * 10),
		})
	}
	return items.ForecastInput{
		ProjectUUID:  "019a0000-0000-7000-8000-000000000001",
		ProjectKind:  "deadline_forecast",
		TargetValue:  100,
		TargetDate:   &deadline,
		Method:       items.ForecastMethodBayesian,
		Seed:         42,
		SampleCount:  200,
		Observations: obs,
		Now:          base.Add(6 * 24 * time.Hour),
	}
}

// Every client reads the counter through this shape (AppForecastCounterResult in the Custd SDKs).
func TestForecastCounterMatchesTheClientContract(t *testing.T) {
	run, err := (forecastAdapter{}).RunForecast(context.Background(), forecastInput(6))
	if err != nil {
		t.Fatalf("RunForecast: %v", err)
	}
	var counter struct {
		CompletionInterval struct {
			Confidence float64   `json:"confidence"`
			Lower      time.Time `json:"lower"`
			Upper      time.Time `json:"upper"`
		} `json:"completionInterval"`
		DeadlineProbability *float64 `json:"deadlineProbability"`
		Rate                struct {
			PerDay    float64 `json:"perDay"`
			PerHour   float64 `json:"perHour"`
			PerMinute float64 `json:"perMinute"`
			PerSecond float64 `json:"perSecond"`
		} `json:"rate"`
		PooledRunCount int `json:"pooledRunCount"`
		Detail         *struct {
			ArrivalHistogram *struct {
				Bins       []json.RawMessage `json:"bins"`
				NeverCount int               `json:"neverCount"`
			} `json:"arrivalHistogram"`
			PosteriorLines []json.RawMessage `json:"posteriorLines"`
		} `json:"detail"`
	}
	decoder := json.NewDecoder(bytes.NewReader(run.Counter))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&counter); err != nil {
		t.Fatalf("counter does not match the contract: %v\n%s", err, run.Counter)
	}
	if counter.Detail == nil || counter.Detail.ArrivalHistogram == nil {
		t.Fatalf("counter has no detail.arrivalHistogram: %s", run.Counter)
	}
	if len(counter.Detail.ArrivalHistogram.Bins) == 0 || len(counter.Detail.PosteriorLines) == 0 {
		t.Fatalf("detail is empty: %s", run.Counter)
	}
	if counter.DeadlineProbability == nil || *counter.DeadlineProbability <= 0 {
		t.Fatalf("deadlineProbability missing: %s", run.Counter)
	}
	if counter.CompletionInterval.Confidence != 0.9 || counter.PooledRunCount != 1 {
		t.Fatalf("confidence or pooledRunCount wrong: %s", run.Counter)
	}
	if counter.Rate.PerDay <= 0 || math.Abs(counter.Rate.PerHour*24-counter.Rate.PerDay) > 1e-9 {
		t.Fatalf("rate wrong: %+v", counter.Rate)
	}
}

func TestForecastWithoutEnoughHistoryHasNoCounterResult(t *testing.T) {
	run, err := (forecastAdapter{}).RunForecast(context.Background(), forecastInput(2))
	if err != nil {
		t.Fatalf("RunForecast: %v", err)
	}
	if len(run.Counter) != 0 {
		t.Fatalf("expected no counter result, got %s", run.Counter)
	}
	if len(run.Warnings) == 0 || run.Warnings[0].Severity == "" {
		t.Fatalf("warnings need a severity: %+v", run.Warnings)
	}
}
