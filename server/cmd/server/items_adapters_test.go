package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/items"
)

func TestForecastAdapterRunsDeterministically(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	obs := make([]items.ObservationInput, 0, 6)
	for i := range 6 {
		obs = append(obs, items.ObservationInput{
			ObservedAt: base.Add(time.Duration(i) * 24 * time.Hour),
			Value:      float64(i * 10),
		})
	}
	in := items.ForecastInput{
		ProjectUUID:  "019a0000-0000-7000-8000-000000000001",
		ProjectKind:  "deadline_forecast",
		TargetValue:  100,
		Method:       items.ForecastMethodBootstrap,
		Seed:         42,
		SampleCount:  200,
		Observations: obs,
		Now:          base.Add(6 * 24 * time.Hour),
	}
	first, err := (forecastAdapter{}).RunForecast(context.Background(), in)
	if err != nil {
		t.Fatalf("first RunForecast error: %v", err)
	}
	if first.Status != "ok" || first.Percentiles["p50"] == "" || len(first.Counter) == 0 {
		t.Fatalf("unexpected forecast DTO: %+v", first)
	}
	second, err := (forecastAdapter{}).RunForecast(context.Background(), in)
	if err != nil {
		t.Fatalf("second RunForecast error: %v", err)
	}
	if first.Percentiles["p50"] != second.Percentiles["p50"] {
		t.Fatalf("expected deterministic p50, got %q vs %q", first.Percentiles["p50"], second.Percentiles["p50"])
	}
}

func TestModelCalcAdapterRunsWithOverrides(t *testing.T) {
	quantities := json.RawMessage(`[
		{"name":"a","kind":"input","input":{"shape":"fixed","value":10}},
		{"name":"b","kind":"input","input":{"shape":"fixed","value":5}},
		{"name":"total","kind":"formula","formula":"a * 2 + b"}
	]`)
	out, err := (modelCalcAdapter{}).RunModel(context.Background(), items.ModelCalcInput{
		ModelUUID:   "019a0000-0000-7000-8000-000000000002",
		Seed:        7,
		SampleCount: 100,
		Quantities:  quantities,
		Overrides: []items.ModelInputOverrideDTO{
			{Name: "a", Input: json.RawMessage(`{"shape":"fixed","value":20}`)},
		},
		Outputs: []string{"total"},
	})
	if err != nil {
		t.Fatalf("RunModel error: %v", err)
	}
	var got []struct {
		Name    string `json:"name"`
		Summary *struct {
			Mean float64 `json:"mean"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(out.Quantities, &got); err != nil {
		t.Fatalf("decode quantities: %v", err)
	}
	if len(got) != 1 || got[0].Name != "total" || got[0].Summary == nil || got[0].Summary.Mean != 45 {
		t.Fatalf("expected total mean 45, got %s", string(out.Quantities))
	}
}
