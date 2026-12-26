package items_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/haakco/done-when-app/server/internal/forecast"
	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/internal/modelcalc"
)

// realForecaster wraps forecast.Run for realistic Postgres integration tests.
type realForecaster struct{}

func (realForecaster) RunForecast(ctx context.Context, in items.ForecastInput) (items.ForecastRunDTO, error) {
	obs := make([]forecast.Observation, 0, len(in.Observations))
	for _, o := range in.Observations {
		obs = append(obs, forecast.Observation{ObservedAt: o.ObservedAt, Value: o.Value})
	}
	var priorRuns [][]forecast.Observation
	for _, pr := range in.PriorRuns {
		runObs := make([]forecast.Observation, 0, len(pr))
		for _, o := range pr {
			runObs = append(runObs, forecast.Observation{ObservedAt: o.ObservedAt, Value: o.Value})
		}
		priorRuns = append(priorRuns, runObs)
	}
	dir := in.CompletionDirection
	if dir == "" && in.ProjectKind == forecast.KindRunwayForecast {
		dir = forecast.DirectionDecrease
	}
	method := in.Method
	if method == "" || method == items.ForecastMethodBootstrap {
		method = forecast.MethodBootstrapRate
	}
	sims := in.SampleCount
	if sims <= 0 {
		sims = 500
	}
	res, err := forecast.RunContext(ctx, forecast.ProjectInput{
		Kind:           in.ProjectKind,
		Method:         method,
		ForecastFrom:   in.ForecastFrom,
		DeliveryTarget: in.TargetDate,
		Observations:   obs,
		PriorRuns:      priorRuns,
		Target:         forecast.Target{Value: in.TargetValue, Direction: dir},
		Seed:           in.Seed,
		Simulations:    sims,
	})
	if err != nil {
		return items.ForecastRunDTO{}, err
	}
	pcts := map[string]string{}
	if res.Percentiles.P10 != nil {
		pcts["p10"] = res.Percentiles.P10.UTC().Format(time.RFC3339Nano)
	}
	if res.Percentiles.P50 != nil {
		pcts["p50"] = res.Percentiles.P50.UTC().Format(time.RFC3339Nano)
	}
	if res.Percentiles.P90 != nil {
		pcts["p90"] = res.Percentiles.P90.UTC().Format(time.RFC3339Nano)
	}
	var counterRaw json.RawMessage
	if res.ArrivalHistogram != nil {
		bins := make([]items.ForecastHistogramBinDTO, 0, len(res.ArrivalHistogram.Bins))
		for _, b := range res.ArrivalHistogram.Bins {
			bins = append(bins, items.ForecastHistogramBinDTO{Start: b.Start, End: b.End, Count: b.Count})
		}
		counter := items.ForecastCounterDTO{
			DeadlineProbability: res.ProbabilityOnTime,
			Rate: items.ForecastRateDTO{
				PerDay:    res.RatePerDay,
				PerHour:   res.RatePerDay / 24,
				PerMinute: res.RatePerDay / (24 * 60),
				PerSecond: res.RatePerDay / (24 * 3600),
			},
			PooledRunCount: max(1, in.PooledRuns),
			Detail: items.ForecastDetailDTO{
				ArrivalHistogram: items.ForecastHistogramDTO{
					Bins:       bins,
					NeverCount: res.ArrivalHistogram.NeverCount,
				},
			},
		}
		if res.CompletionInterval != nil {
			counter.CompletionInterval = &items.ForecastIntervalDTO{
				Confidence: forecast.IntervalConfidence,
				Lower:      res.CompletionInterval.Lower,
				Upper:      res.CompletionInterval.Upper,
			}
		}
		counterRaw, _ = json.Marshal(counter)
	}
	return items.ForecastRunDTO{
		ForecastRunUUID: uuid.NewString(),
		ProjectUUID:     in.ProjectUUID,
		Status:          res.Status,
		Method:          in.Method,
		GeneratedAt:     res.GeneratedAt.UTC().Format(time.RFC3339Nano),
		InputCount:      res.InputCount,
		SampleCount:     sims,
		Seed:            in.Seed,
		Percentiles:     pcts,
		Provenance:      map[string]string{"engine": "test-real"},
		Counter:         counterRaw,
	}, nil
}

// realModelCalc wraps modelcalc.RunContext for realistic integration tests.
type realModelCalc struct{}

func (realModelCalc) RunModel(ctx context.Context, in items.ModelCalcInput) (items.ModelCalcOutput, error) {
	var quantities []modelcalc.Quantity
	if err := json.Unmarshal(in.Quantities, &quantities); err != nil {
		return items.ModelCalcOutput{}, err
	}
	boundValues := make(map[string]modelcalc.BoundValue, len(in.BoundValues))
	for _, b := range in.BoundValues {
		if b.Value != nil {
			boundValues[b.Quantity] = modelcalc.BoundValue{Value: *b.Value}
		}
	}
	res, err := modelcalc.RunContext(ctx, modelcalc.RunRequest{
		Quantities:  quantities,
		BoundValues: boundValues,
		Seed:        in.Seed,
		SampleCount: in.SampleCount,
	})
	if err != nil {
		return items.ModelCalcOutput{}, err
	}
	qBytes, err := json.Marshal(res.Quantities)
	if err != nil {
		return items.ModelCalcOutput{}, err
	}
	return items.ModelCalcOutput{
		Quantities:  qBytes,
		BoundInputs: in.BoundValues,
	}, nil
}

type blockingModelCalc struct {
	started chan struct{}
	release chan struct{}
	cancelN atomic.Int32
}

func (b *blockingModelCalc) RunModel(ctx context.Context, in items.ModelCalcInput) (items.ModelCalcOutput, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		b.cancelN.Add(1)
		return items.ModelCalcOutput{}, ctx.Err()
	case <-b.release:
		return items.ModelCalcOutput{
			Quantities:  json.RawMessage(`[{"name":"total","summary":{"mean":1}}]`),
			BoundInputs: []items.BoundInputDTO{},
		}, nil
	}
}

func TestF15_Logs5xxWithRequestIDAndHook(t *testing.T) {
	env := setupTestEnv(t)
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var hookCalled atomic.Int32
	var hookReqID string

	badModelSvc := items.NewService(env.store, fakeForecaster{}, errModelCalc{}, env.svc.Now)
	h := items.NewHandler(badModelSvc, items.HandlerConfig{
		Logger: logger,
		WriteErrorHook: func(r *http.Request, err error) {
			hookCalled.Add(1)
			hookReqID = items.RequestIDFromContext(r.Context())
		},
	})

	modRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel,
		UncertaintyModel: &items.CreateModelRequest{
			Name:       "Boom",
			Quantities: json.RawMessage(`[{"name":"x","kind":"input","input":{"shape":"fixed","value":1}}]`),
		},
	}, nil)
	if modRec.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", modRec.Code, modRec.Body.String())
	}
	var mod items.ItemCreatedDTO
	_ = json.Unmarshal(modRec.Body.Bytes(), &mod)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/app/models/runs", strings.NewReader(`{"seed":1}`))
	req = req.WithContext(items.WithRequestID(req.Context(), "req-f15-test"))
	req.Header.Set("Authorization", "Bearer "+mod.OwnerToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d %s", rec.Code, rec.Body.String())
	}
	if hookCalled.Load() != 1 || hookReqID != "req-f15-test" {
		t.Fatalf("expected WriteErrorHook with req-f15-test, got count=%d id=%q", hookCalled.Load(), hookReqID)
	}
	if !strings.Contains(logBuf.String(), "req-f15-test") || !strings.Contains(logBuf.String(), "boom-500") {
		t.Fatalf("expected 5xx log with request_id and error chain, got %s", logBuf.String())
	}
}

type errModelCalc struct{}

func (errModelCalc) RunModel(context.Context, items.ModelCalcInput) (items.ModelCalcOutput, error) {
	return items.ModelCalcOutput{}, errors.New("boom-500")
}

func TestF19_ModelCalcConcurrencyLimitAndCancellation(t *testing.T) {
	env := setupTestEnv(t)
	blocker := &blockingModelCalc{
		started: make(chan struct{}, 10),
		release: make(chan struct{}),
	}
	svc := items.NewService(env.store, fakeForecaster{}, blocker, env.svc.Now)
	svc.SetModelCalcLimits(2, 1, 5*time.Second)
	h := items.NewHandler(svc, items.HandlerConfig{})

	createMod := func(name string) items.ItemCreatedDTO {
		rec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
			Kind: items.KindUncertaintyModel,
			UncertaintyModel: &items.CreateModelRequest{
				Name:       name,
				Quantities: json.RawMessage(`[{"name":"total","kind":"input","input":{"shape":"fixed","value":1}}]`),
			},
		}, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create model %s: %d %s", name, rec.Code, rec.Body.String())
		}
		var out items.ItemCreatedDTO
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	m1 := createMod("M1")
	m2 := createMod("M2")
	m3 := createMod("M3")

	// Start 1 in-flight calc on m1's share link.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = doReq(t, h, http.MethodPost, "/api/v1/app/models/calculate", items.ModelCalculateRequest{Outputs: []string{"total"}}, map[string]string{
			"Authorization": "Bearer " + m1.ShareToken,
		})
	}()
	<-blocker.started

	// Second concurrent calc on SAME share link must return 429 with Retry-After immediately (per-link max=1).
	sameLinkRec := doReq(t, h, http.MethodPost, "/api/v1/app/models/calculate", items.ModelCalculateRequest{Outputs: []string{"total"}}, map[string]string{
		"Authorization": "Bearer " + m1.ShareToken,
	})
	if sameLinkRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for per-link flood, got %d %s", sameLinkRec.Code, sameLinkRec.Body.String())
	}
	if sameLinkRec.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429")
	}

	// Start 1 in-flight calc on m2 (now global=2/2 full).
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = doReq(t, h, http.MethodPost, "/api/v1/app/models/calculate", items.ModelCalculateRequest{Outputs: []string{"total"}}, map[string]string{
			"Authorization": "Bearer " + m2.ShareToken,
		})
	}()
	<-blocker.started

	// Concurrent calc on m3 must return 429 (global semaphore saturated without blocking).
	globalRec := doReq(t, h, http.MethodPost, "/api/v1/app/models/calculate", items.ModelCalculateRequest{Outputs: []string{"total"}}, map[string]string{
		"Authorization": "Bearer " + m3.ShareToken,
	})
	if globalRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for global saturation, got %d %s", globalRec.Code, globalRec.Body.String())
	}

	close(blocker.release)
	wg.Wait()

	// Cancellation test: cancelling request context stops in-flight modelcalc immediately.
	blocker2 := &blockingModelCalc{
		started: make(chan struct{}, 2),
		release: make(chan struct{}),
	}
	svc2 := items.NewService(env.store, fakeForecaster{}, blocker2, env.svc.Now)
	h2 := items.NewHandler(svc2, items.HandlerConfig{})
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/app/models/calculate", strings.NewReader(`{"outputs":["total"]}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+m1.ShareToken)
	req.Header.Set("Content-Type", "application/json")
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		done <- rec.Code
	}()
	<-blocker2.started
	cancel()
	select {
	case code := <-done:
		if blocker2.cancelN.Load() != 1 {
			t.Fatalf("expected modelcalc to observe cancellation, got %d", blocker2.cancelN.Load())
		}
		if code >= 500 {
			t.Fatalf("cancelled request should not produce 5xx, got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled calculation did not stop promptly")
	}
}

func TestF20_RealPlanForecastDedupeAndAuth(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{
		VerifyAccount: func(_ context.Context, tok string) (items.AccountIdentity, error) {
			if tok == "acct-a" {
				return items.AccountIdentity{PrincipalID: "user-a", Email: "a@example.com", EmailVerified: true}, nil
			}
			if tok == "acct-b" {
				return items.AccountIdentity{PrincipalID: "user-b", Email: "b@example.com", EmailVerified: true}, nil
			}
			return items.AccountIdentity{}, items.ErrUserRefused
		},
	})

	// Create two sequential counters with real forecasts.
	p1 := createCounter(t, h, "Step 1", 50, 3600, "acct-a")
	p2 := createCounter(t, h, "Step 2", 50, 3600, "acct-a")
	secretPart := createCounter(t, h, "Secret Part", 50, 3600, "acct-b")

	addObsAndForecast := func(tok string) {
		rows := []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-18T12:00:00Z", Value: 0},
			{ObservedAt: "2026-12-19T12:00:00Z", Value: 10},
			{ObservedAt: "2026-12-20T12:00:00Z", Value: 20},
			{ObservedAt: "2026-12-21T12:00:00Z", Value: 30},
		}
		if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{Rows: rows}, map[string]string{
			"Authorization": "Bearer " + tok,
		}); r.Code != http.StatusOK {
			t.Fatalf("add obs: %d %s", r.Code, r.Body.String())
		}
		if r := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(7)}, map[string]string{
			"Authorization": "Bearer " + tok,
		}); r.Code != http.StatusCreated {
			t.Fatalf("run forecast: %d %s", r.Code, r.Body.String())
		}
	}
	addObsAndForecast(p1.OwnerToken)
	addObsAndForecast(p2.OwnerToken)

	// Create plan owned by acct-a.
	planRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindPlan, Name: "Real Launch Plan",
	}, map[string]string{items.UserTokenHeader: "acct-a"})
	if planRec.Code != http.StatusCreated {
		t.Fatalf("create plan: %d %s", planRec.Code, planRec.Body.String())
	}
	var plan items.ItemCreatedDTO
	_ = json.Unmarshal(planRec.Body.Bytes(), &plan)
	planAuth := map[string]string{
		"Authorization":       "Bearer " + plan.OwnerToken,
		items.UserTokenHeader: "acct-a",
	}

	// Refusing unauthorized linked item (acct-b's secretPart without linkToken) with 403.
	unauthRec := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Parts: []items.PlanUpdatePartRequest{
			{ItemUUID: secretPart.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}},
		},
	}, planAuth)
	if unauthRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized plan part, got %d %s", unauthRec.Code, unauthRec.Body.String())
	}

	// Refusing missing linked item with 404.
	missingRec := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Parts: []items.PlanUpdatePartRequest{
			{ItemUUID: uuid.NewString(), Required: true, Prerequisites: []string{}},
		},
	}, planAuth)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing plan part, got %d %s", missingRec.Code, missingRec.Body.String())
	}

	// Wire real sequential plan: p2 depends on p1, deadline = 2026-12-30.
	deadline := "2026-12-30T12:00:00Z"
	updRec := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Deadline:         &deadline,
		Parts: []items.PlanUpdatePartRequest{
			{ItemUUID: p1.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}},
			{ItemUUID: p2.Item.Item.ItemUUID, Required: true, Prerequisites: []string{p1.Item.Item.ItemUUID}},
		},
	}, planAuth)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update plan: %d %s", updRec.Code, updRec.Body.String())
	}

	// Compute real plan forecast.
	fc1 := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth)
	if fc1.Code != http.StatusOK {
		t.Fatalf("plan forecast 1: %d %s", fc1.Code, fc1.Body.String())
	}
	var dto1 items.PlanForecastDTO
	if err := json.Unmarshal(fc1.Body.Bytes(), &dto1); err != nil {
		t.Fatalf("decode plan forecast: %v", err)
	}
	if dto1.Model == "plan_rollup" || dto1.Median == "" || dto1.Lower == "" || dto1.Upper == "" || dto1.DeadlineProbability == nil {
		t.Fatalf("expected real RunPlanForecast output (not stub), got %+v", dto1)
	}
	if len(dto1.ProjectedProgress) == 0 {
		t.Fatalf("expected projectedProgress from real RunPlanForecast")
	}

	// Calling plan forecast again with unchanged inputs MUST NOT store a second row!
	fc2 := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth)
	if fc2.Code != http.StatusOK {
		t.Fatalf("plan forecast 2: %d %s", fc2.Code, fc2.Body.String())
	}
	var runCount int
	if err := env.pool.QueryRow(t.Context(), `
		SELECT COUNT(*) FROM dw_plan_forecast_runs r
		JOIN dw_items i ON i.id = r.item_id
		WHERE i.uuid = $1::uuid
	`, plan.Item.Item.ItemUUID).Scan(&runCount); err != nil {
		t.Fatalf("count plan forecast runs: %v", err)
	}
	if runCount != 1 {
		t.Fatalf("expected 1 stored plan forecast run when inputs unchanged, got %d", runCount)
	}
}

func TestF21_LiveBoundModelInputsResolveAndRefuseBadLinks(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{
		VerifyAccount: func(_ context.Context, tok string) (items.AccountIdentity, error) {
			if tok == "acct-a" {
				return items.AccountIdentity{PrincipalID: "user-a", Email: "a@example.com", EmailVerified: true}, nil
			}
			if tok == "acct-b" {
				return items.AccountIdentity{PrincipalID: "user-b", Email: "b@example.com", EmailVerified: true}, nil
			}
			return items.AccountIdentity{}, items.ErrUserRefused
		},
	})

	// Create counter with 10/day rate and run forecast.
	counter := createCounter(t, h, "Rate Source", 100, 3600, "acct-a")
	rows := []items.MeasurementRowRequest{
		{ObservedAt: "2026-12-18T12:00:00Z", Value: 0},
		{ObservedAt: "2026-12-19T12:00:00Z", Value: 10},
		{ObservedAt: "2026-12-20T12:00:00Z", Value: 20},
		{ObservedAt: "2026-12-21T12:00:00Z", Value: 30},
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{Rows: rows}, map[string]string{
		"Authorization": "Bearer " + counter.OwnerToken,
	}); r.Code != http.StatusOK {
		t.Fatalf("add obs: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(42)}, map[string]string{
		"Authorization": "Bearer " + counter.OwnerToken,
	}); r.Code != http.StatusCreated {
		t.Fatalf("run forecast: %d %s", r.Code, r.Body.String())
	}

	// Create model bound to counter's rate_per_day via counterLinks share token.
	modRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel,
		UncertaintyModel: &items.CreateModelRequest{
			Name: "Bound Model",
		},
	}, nil)
	if modRec.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", modRec.Code, modRec.Body.String())
	}
	var mod items.ItemCreatedDTO
	_ = json.Unmarshal(modRec.Body.Bytes(), &mod)
	modAuth := map[string]string{"Authorization": "Bearer " + mod.OwnerToken}

	projUUID := counter.Item.MeasurementProject.ProjectUUID
	boundQuantities := json.RawMessage(fmt.Sprintf(`[
		{"name":"rate","kind":"input","input":{"shape":"bound","source":{"kind":"counter_forecast","projectUuid":%q,"field":"rate_per_day"}}},
		{"name":"weekly","kind":"formula","formula":"rate * 7"}
	]`, projUUID))

	verRec := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/versions", items.ModelVersionCreateRequest{
		Quantities:   boundQuantities,
		CounterLinks: []string{counter.ShareToken},
	}, modAuth)
	if verRec.Code != http.StatusCreated {
		t.Fatalf("add bound version: %d %s", verRec.Code, verRec.Body.String())
	}

	runRec := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 42, SampleCount: 100}, modAuth)
	if runRec.Code != http.StatusCreated {
		t.Fatalf("run bound model: %d %s", runRec.Code, runRec.Body.String())
	}
	var run items.ModelRunDTO
	_ = json.Unmarshal(runRec.Body.Bytes(), &run)
	if len(run.BoundInputs) != 1 || run.BoundInputs[0].State != "resolved" || run.BoundInputs[0].Value == nil {
		t.Fatalf("expected resolved bound input, got %+v", run.BoundInputs)
	}
	if math.Abs(*run.BoundInputs[0].Value-10) > 1.0 {
		t.Fatalf("expected bound rate ~10, got %v", *run.BoundInputs[0].Value)
	}

	// Links removed with an explicitly empty list (the model is unowned while counter is owned by acct-a) -> 403!
	unauthVer := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/versions", map[string]any{
		"quantities": boundQuantities, "counterLinks": []string{},
	}, modAuth)
	if unauthVer.Code != http.StatusCreated {
		t.Fatalf("add version without link: %d %s", unauthVer.Code, unauthVer.Body.String())
	}
	unauthRun := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 42, SampleCount: 100}, modAuth)
	if unauthRun.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized bound input, got %d %s", unauthRun.Code, unauthRun.Body.String())
	}

	// Missing linked counter -> 404!
	missingQuantities := json.RawMessage(fmt.Sprintf(`[
		{"name":"rate","kind":"input","input":{"shape":"bound","source":{"kind":"counter_forecast","projectUuid":%q,"field":"rate_per_day"}}}
	]`, uuid.NewString()))
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/versions", items.ModelVersionCreateRequest{Quantities: missingQuantities}, modAuth); r.Code != http.StatusCreated {
		t.Fatalf("add missing-ref version: %d %s", r.Code, r.Body.String())
	}
	missingRun := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 42, SampleCount: 100}, modAuth)
	if missingRun.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing bound source, got %d %s", missingRun.Code, missingRun.Body.String())
	}

	// Self-cyclic linked model -> 400!
	selfQuantities := json.RawMessage(fmt.Sprintf(`[
		{"name":"loop","kind":"input","input":{"shape":"bound","source":{"kind":"model_output","projectUuid":%q,"field":"loop"}}}
	]`, mod.Item.Item.ItemUUID))
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/versions", items.ModelVersionCreateRequest{
		Quantities:   selfQuantities,
		CounterLinks: []string{mod.ShareToken},
	}, modAuth); r.Code != http.StatusCreated {
		t.Fatalf("add self-cycle version: %d %s", r.Code, r.Body.String())
	}
	selfRun := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 42, SampleCount: 100}, modAuth)
	if selfRun.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for cyclic linked model input, got %d %s", selfRun.Code, selfRun.Body.String())
	}
}

func TestF22_CounterFixes(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{})

	t.Run("a_delivery_date_change_recomputes_deadline_probability", func(t *testing.T) {
		c := createCounter(t, h, "Delivery Date Counter", 100, 3600, "")
		auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}
		// 0, 10, 20, 30 on Dec 18..21 -> expected finish Dec 28 (day 10).
		rows := []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-18T00:00:00Z", Value: 0},
			{ObservedAt: "2026-12-19T00:00:00Z", Value: 10},
			{ObservedAt: "2026-12-20T00:00:00Z", Value: 20},
			{ObservedAt: "2026-12-21T00:00:00Z", Value: 30},
		}
		if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{Rows: rows}, auth); r.Code != http.StatusOK {
			t.Fatalf("add obs: %d %s", r.Code, r.Body.String())
		}
		// Initial targetDate is 2026-12-30 -> high probability (~1.0).
		fc1 := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(1)}, auth)
		if fc1.Code != http.StatusCreated {
			t.Fatalf("initial forecast: %d %s", fc1.Code, fc1.Body.String())
		}
		prob1 := extractDeadlineProb(t, fc1.Body.Bytes())
		if prob1 < 0.8 {
			t.Fatalf("expected high initial deadlineProbability for Dec 30, got %v", prob1)
		}

		// Move delivery target date earlier to 2026-12-23 -> must recompute and drop deadlineProbability near 0!
		early := "2026-12-23T00:00:00Z"
		upd := doReq(t, h, http.MethodPatch, "/api/v1/app/item", items.UpdateSettingsRequest{
			Project: &items.UpdateProjectRequest{DeliveryTargetDate: &early},
		}, auth)
		if upd.Code != http.StatusOK {
			t.Fatalf("update deliveryTargetDate: %d %s", upd.Code, upd.Body.String())
		}
		latest := doReq(t, h, http.MethodGet, "/api/v1/app/forecast/latest", nil, auth)
		if latest.Code != http.StatusOK {
			t.Fatalf("get latest forecast: %d %s", latest.Code, latest.Body.String())
		}
		prob2 := extractDeadlineProb(t, latest.Body.Bytes())
		if prob2 > 0.2 {
			t.Fatalf("expected recomputed low deadlineProbability for Dec 23, got %v (was %v)", prob2, prob1)
		}
	})

	t.Run("b_countdown_counter_does_not_complete_on_first_reading", func(t *testing.T) {
		expiry := 3600
		rec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
			Kind:              items.KindMeasurementProject,
			IdleExpirySeconds: &expiry,
			MeasurementProject: &items.CreateMeasurementRequest{
				Kind: "deadline_forecast",
				Name: "Bug Burn-down",
				Series: []items.CreateSeriesRequest{{
					SeriesCode: "bugs", Name: "Open bugs", UnitSlug: "unitless", CompletionDirection: "decrease", Source: "manual",
				}},
				Target: items.CreateTargetRequest{
					TargetCode: "done", Name: "Zero bugs", TargetValue: 0, State: "active",
				},
			},
		}, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create countdown: %d %s", rec.Code, rec.Body.String())
		}
		var cd items.ItemCreatedDTO
		_ = json.Unmarshal(rec.Body.Bytes(), &cd)
		auth := map[string]string{"Authorization": "Bearer " + cd.OwnerToken}

		// First reading: 50 bugs remaining (target is 0). MUST NOT complete!
		m1 := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
			Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-20T00:00:00Z", Value: 50}},
		}, auth)
		if m1.Code != http.StatusOK {
			t.Fatalf("first reading: %d %s", m1.Code, m1.Body.String())
		}
		var bulk1 items.MeasurementBulkResponseDTO
		_ = json.Unmarshal(m1.Body.Bytes(), &bulk1)
		if bulk1.CompletedTargetUUID != "" {
			t.Fatalf("countdown counter completed prematurely on first reading (50 > 0): %+v", bulk1)
		}

		// Reading reaches 0 -> NOW completes!
		m2 := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
			Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-21T00:00:00Z", Value: 0}},
		}, auth)
		var bulk2 items.MeasurementBulkResponseDTO
		_ = json.Unmarshal(m2.Body.Bytes(), &bulk2)
		if bulk2.CompletedTargetUUID == "" {
			t.Fatalf("countdown counter did not complete when reaching target 0")
		}

		// Also verify implicit countdown (direction omitted/increase, target < start).
		c2 := createCounter(t, h, "Implicit Countdown", 10, 3600, "")
		m3 := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
			Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-20T00:00:00Z", Value: 100}},
		}, map[string]string{"Authorization": "Bearer " + c2.OwnerToken})
		var bulk3 items.MeasurementBulkResponseDTO
		_ = json.Unmarshal(m3.Body.Bytes(), &bulk3)
		if bulk3.CompletedTargetUUID != "" {
			t.Fatalf("implicit countdown (target 10 < start 100) completed prematurely on first reading")
		}
	})

	t.Run("c_paging_observations_does_not_drop_backdated_rows", func(t *testing.T) {
		c := createCounter(t, h, "Backdated Paging", 100, 3600, "")
		auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}

		// Insert later dates FIRST, then a backdated row LAST!
		for _, row := range []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-10T00:00:00Z", Value: 20},
			{ObservedAt: "2026-12-15T00:00:00Z", Value: 30},
			{ObservedAt: "2026-12-05T00:00:00Z", Value: 10}, // backdated (highest DB id, earliest observed_at!)
		} {
			if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
				Rows: []items.MeasurementRowRequest{row},
			}, auth); r.Code != http.StatusOK {
				t.Fatalf("add row: %d %s", r.Code, r.Body.String())
			}
		}

		var gotValues []float64
		cursor := ""
		for range 5 {
			path := "/api/v1/app/item/measurements?limit=1"
			if cursor != "" {
				path += "&after=" + cursor
			}
			r := doReq(t, h, http.MethodGet, path, nil, auth)
			if r.Code != http.StatusOK {
				t.Fatalf("list measurements: %d %s", r.Code, r.Body.String())
			}
			var page items.ItemMeasurementPageDTO
			_ = json.Unmarshal(r.Body.Bytes(), &page)
			for _, row := range page.Rows {
				gotValues = append(gotValues, row.Value)
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		if len(gotValues) != 3 || gotValues[0] != 10 || gotValues[1] != 20 || gotValues[2] != 30 {
			t.Fatalf("expected all 3 rows [10, 20, 30] without dropping backdated rows, got %v", gotValues)
		}
	})

	t.Run("d_idempotent_observation_returns_stored_uuid", func(t *testing.T) {
		c := createCounter(t, h, "Idempotent Counter", 100, 3600, "")
		auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}

		reqBody := items.MeasurementBulkRequest{
			Rows: []items.MeasurementRowRequest{
				{ObservedAt: "2026-12-20T00:00:00Z", Value: 15, IdempotencyKey: "k-1"},
			},
		}
		r1 := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", reqBody, auth)
		r2 := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", reqBody, auth)
		if r1.Code != http.StatusOK || r2.Code != http.StatusOK {
			t.Fatalf("expected 200 on both writes, got %d and %d", r1.Code, r2.Code)
		}
		var b1, b2 items.MeasurementBulkResponseDTO
		_ = json.Unmarshal(r1.Body.Bytes(), &b1)
		_ = json.Unmarshal(r2.Body.Bytes(), &b2)
		if len(b1.Results) != 1 || len(b2.Results) != 1 || !b1.Results[0].Success || !b2.Results[0].Success {
			t.Fatalf("unexpected results: %+v vs %+v", b1, b2)
		}
		if b1.Results[0].ObservationUUID == "" || b1.Results[0].ObservationUUID != b2.Results[0].ObservationUUID {
			t.Fatalf("repeat write returned different UUID: first=%q second=%q", b1.Results[0].ObservationUUID, b2.Results[0].ObservationUUID)
		}
		// Verify only 1 row exists in DB.
		listRec := doReq(t, h, http.MethodGet, "/api/v1/app/item/measurements", nil, auth)
		var page items.ItemMeasurementPageDTO
		_ = json.Unmarshal(listRec.Body.Bytes(), &page)
		if len(page.Rows) != 1 || page.Rows[0].ObservationUUID != b1.Results[0].ObservationUUID {
			t.Fatalf("expected 1 stored row matching %q, got %+v", b1.Results[0].ObservationUUID, page.Rows)
		}
	})
}

func TestF23_InvalidInputsReturn400Never500(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{
		VerifyAccount: func(_ context.Context, tok string) (items.AccountIdentity, error) {
			if tok == "acct-a" {
				return items.AccountIdentity{PrincipalID: "user-a", Email: "a@example.com", EmailVerified: true}, nil
			}
			return items.AccountIdentity{}, items.ErrUserRefused
		},
	})

	// Cyclic uncertainty model rejected on create with 400 (never saved, never 500).
	cyclicRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel,
		UncertaintyModel: &items.CreateModelRequest{
			Name: "Cyclic",
			Quantities: json.RawMessage(`[
				{"name":"a","kind":"formula","formula":"b + 1"},
				{"name":"b","kind":"formula","formula":"a + 1"}
			]`),
		},
	}, nil)
	if cyclicRec.Code != http.StatusBadRequest {
		t.Fatalf("cyclic model create: got %d, want 400; body=%s", cyclicRec.Code, cyclicRec.Body.String())
	}

	// Invalid range bounds (low >= high) rejected on create with 400.
	badBounds := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel,
		UncertaintyModel: &items.CreateModelRequest{
			Name:       "BadBounds",
			Quantities: json.RawMessage(`[{"name":"x","kind":"input","input":{"shape":"range","low":10,"high":5,"distribution":"uniform"}}]`),
		},
	}, nil)
	if badBounds.Code != http.StatusBadRequest {
		t.Fatalf("bad bounds create: got %d, want 400; body=%s", badBounds.Code, badBounds.Body.String())
	}

	// Malformed UUIDs in query/path return 400, never 500.
	c := createCounter(t, h, "Counter", 10, 3600, "acct-a")
	auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}
	badRequests := []struct {
		name    string
		method  string
		path    string
		body    string
		headers map[string]string
	}{
		{"bad item query uuid", http.MethodGet, "/api/v1/app/item?item=not-a-uuid", "", map[string]string{items.UserTokenHeader: "acct-a"}},
		{"bad link uuid rotate", http.MethodPost, "/api/v1/app/item/links/not-a-uuid/rotate", "", auth},
		{"bad link uuid delete", http.MethodDelete, "/api/v1/app/item/links/not-a-uuid", "", auth},
		{"bad run filter uuid", http.MethodGet, "/api/v1/app/item/measurements?run=not-a-uuid", "", auth},
		{"bad forecast run uuid", http.MethodGet, "/api/v1/app/forecast/runs/not-a-uuid", "", auth},
		{"bad alert rule uuid", http.MethodDelete, "/api/v1/app/item/alerts/rules/not-a-uuid", "", auth},
		{"bad alert webhook uuid", http.MethodDelete, "/api/v1/app/item/alerts/webhooks/not-a-uuid", "", auth},
		{"invalid JSON", http.MethodPost, "/api/v1/app/items", "{not-json", nil},
		{"invalid forecast method", http.MethodPost, "/api/v1/app/forecast/runs", `{"method":"bogus_method"}`, auth},
		{"negative sampleCount", http.MethodPost, "/api/v1/app/forecast/runs", `{"sampleCount":-5}`, auth},
		{"invalid project status", http.MethodPatch, "/api/v1/app/item", `{"project":{"status":"exploded"}}`, auth},
		{"invalid webhook url", http.MethodPost, "/api/v1/app/item/alerts/webhooks", `{"endpoint":"not-a-url"}`, auth},
	}
	for _, tc := range badRequests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: got %d, want 400; body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestF24_EstimateStaleEvaluationAndAlertDispatch(t *testing.T) {
	env := setupTestEnv(t)
	var received atomic.Int32
	var gotSig atomic.Value
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		gotSig.Store(r.Header.Get("X-DoneWhen-Signature"))
		w.WriteHeader(http.StatusOK)
	}))
	defer webhookSrv.Close()

	env.store.AllowInsecureWebhooksForTest(true)
	dispatcher := items.NewHTTPAlertDispatcherForTest(webhookSrv.Client(), nil, slog.Default())
	svc := items.NewService(env.store, fakeForecaster{}, fakeModelCalc{}, env.svc.Now)
	svc.SetAlertDispatcher(dispatcher)
	h := items.NewHandler(svc, items.HandlerConfig{
		VerifyAccount: func(_ context.Context, tok string) (items.AccountIdentity, error) {
			if tok == "acct-a" {
				return items.AccountIdentity{PrincipalID: "user-a", Email: "a@example.com", EmailVerified: true}, nil
			}
			return items.AccountIdentity{}, items.ErrUserRefused
		},
	})

	c := createCounter(t, h, "Estimate Project", 10, 3600*24*30, "acct-a")
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM dw_items WHERE uuid = $1::uuid`, c.Item.Item.ItemUUID)
	})
	auth := map[string]string{
		"Authorization":       "Bearer " + c.OwnerToken,
		items.UserTokenHeader: "acct-a",
	}

	// Email subscription MUST be refused with 503 when email transport is not configured!
	subRec := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/subscription", nil, auth)
	if subRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when email alert channel unconfigured, got %d %s", subRec.Code, subRec.Body.String())
	}

	// Add webhook & estimate_stale rule (staleDays = 7).
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/webhooks", items.CreateWebhookRequest{
		Endpoint: webhookSrv.URL,
	}, auth); r.Code != http.StatusCreated {
		t.Fatalf("add webhook: %d %s", r.Code, r.Body.String())
	}
	staleDays := 7
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/rules", items.AlertRuleSpecDTO{
		Type: items.AlertRuleEstimateStale, StaleDays: &staleDays,
	}, auth); r.Code != http.StatusCreated {
		t.Fatalf("add estimate_stale rule: %d %s", r.Code, r.Body.String())
	}

	// Record an estimate at day 0.
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/estimates", items.CreateEstimateRequest{
		LowDate:  "2026-12-28T00:00:00Z",
		HighDate: "2027-01-05T00:00:00Z",
		Note:     "initial",
	}, auth); r.Code != http.StatusCreated {
		t.Fatalf("create estimate: %d %s", r.Code, r.Body.String())
	}

	// Evaluate at +3 days -> NOT stale yet.
	triggered, err := svc.EvaluateStaleEstimateAlerts(t.Context(), svc.Now().Add(3*24*time.Hour))
	if err != nil {
		t.Fatalf("eval +3d: %v", err)
	}
	if triggered != 0 || received.Load() != 0 {
		t.Fatalf("expected 0 triggers at +3d, got triggered=%d received=%d", triggered, received.Load())
	}

	// Evaluate at +8 days -> STALE! Triggers webhook delivery and marks outcome=sent.
	triggered, err = svc.EvaluateStaleEstimateAlerts(t.Context(), svc.Now().Add(8*24*time.Hour))
	if err != nil {
		t.Fatalf("eval +8d: %v", err)
	}
	if triggered < 1 || received.Load() != 1 {
		t.Fatalf("expected >=1 trigger and 1 webhook call at +8d, got triggered=%d received=%d", triggered, received.Load())
	}
	if sig, _ := gotSig.Load().(string); !strings.HasPrefix(sig, "sha256=") {
		t.Fatalf("expected HMAC signature header, got %q", sig)
	}

	delivRec := doReq(t, h, http.MethodGet, "/api/v1/app/item/alerts/deliveries", nil, auth)
	var delivs items.AlertDeliveryListDTO
	_ = json.Unmarshal(delivRec.Body.Bytes(), &delivs)
	if len(delivs.Deliveries) != 1 || delivs.Deliveries[0].Outcome != items.AlertOutcomeSent || delivs.Deliveries[0].RuleType != items.AlertRuleEstimateStale {
		t.Fatalf("expected 1 sent estimate_stale delivery, got %+v", delivs.Deliveries)
	}
}

func TestF25_PruneOldRunsKeepsNewestAndRespectsLimits(t *testing.T) {
	env := setupTestEnv(t)
	c := createCounter(t, env.handler, "Pruning Counter", 100, 3600*24*365, "")
	var itemID, projID int64
	if err := env.pool.QueryRow(t.Context(), `
		SELECT i.id, mp.id FROM dw_items i JOIN dw_measurement_projects mp ON mp.item_id = i.id
		WHERE i.uuid = $1::uuid
	`, c.Item.Item.ItemUUID).Scan(&itemID, &projID); err != nil {
		t.Fatalf("lookup project: %v", err)
	}

	baseNow := env.svc.Now()
	// Insert 5 old runs (>100 days old) + 3 recent runs -> pruning with keep=2, maxAge=90d must keep 2 newest.
	for i := range 5 {
		oldTime := baseNow.Add(-time.Duration(120-i) * 24 * time.Hour)
		if _, err := env.store.SaveForecastRun(t.Context(), itemID, projID, items.ForecastRunDTO{
			ProjectUUID: c.Item.MeasurementProject.ProjectUUID,
			Status:      "ok",
			Method:      items.ForecastMethodBayesian,
			GeneratedAt: oldTime.Format(time.RFC3339Nano),
		}, nil, oldTime); err != nil {
			t.Fatalf("save old run %d: %v", i, err)
		}
	}
	for i := range 3 {
		recentTime := baseNow.Add(-time.Duration(3-i) * time.Hour)
		if _, err := env.store.SaveForecastRun(t.Context(), itemID, projID, items.ForecastRunDTO{
			ProjectUUID: c.Item.MeasurementProject.ProjectUUID,
			Status:      "ok",
			Method:      items.ForecastMethodBayesian,
			GeneratedAt: recentTime.Format(time.RFC3339Nano),
		}, nil, recentTime); err != nil {
			t.Fatalf("save recent run %d: %v", i, err)
		}
	}

	res, err := env.store.PruneOldRuns(t.Context(), baseNow, 2, 90*24*time.Hour)
	if err != nil {
		t.Fatalf("PruneOldRuns: %v", err)
	}
	if res.ForecastRunsDeleted < 6 {
		t.Fatalf("expected at least 6 forecast runs pruned (8 -> 2), got %+v", res)
	}
	var remaining int
	if err := env.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM dw_measurement_forecast_runs WHERE item_id = $1`, itemID).Scan(&remaining); err != nil {
		t.Fatalf("count remaining: %v", err)
	}
	if remaining != 2 {
		t.Fatalf("expected 2 remaining runs, got %d", remaining)
	}

	// Even when ALL runs are >90 days old, the newest 1 run MUST ALWAYS be kept!
	res2, err := env.store.PruneOldRuns(t.Context(), baseNow.Add(180*24*time.Hour), 50, 90*24*time.Hour)
	if err != nil {
		t.Fatalf("PruneOldRuns old-all: %v", err)
	}
	if res2.ForecastRunsDeleted < 1 {
		t.Fatalf("expected at least 1 run pruned leaving newest 1, got %+v", res2)
	}
	if err := env.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM dw_measurement_forecast_runs WHERE item_id = $1`, itemID).Scan(&remaining); err != nil {
		t.Fatalf("count remaining after age prune: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("expected newest 1 run preserved even when older than 90d, got %d", remaining)
	}

	// Also verify model run retention pruning keeps newest 1 run.
	modRec := doReq(t, env.handler, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel,
		UncertaintyModel: &items.CreateModelRequest{
			Name:       "Prune Model",
			Quantities: json.RawMessage(`[{"name":"x","kind":"input","input":{"shape":"fixed","value":1}}]`),
		},
	}, nil)
	var mod items.ItemCreatedDTO
	_ = json.Unmarshal(modRec.Body.Bytes(), &mod)
	var modItemID, modelID int64
	if err := env.pool.QueryRow(t.Context(), `
		SELECT i.id, um.id FROM dw_items i JOIN dw_uncertainty_models um ON um.item_id = i.id
		WHERE i.uuid = $1::uuid
	`, mod.Item.Item.ItemUUID).Scan(&modItemID, &modelID); err != nil {
		t.Fatalf("lookup model: %v", err)
	}
	for i := range 4 {
		ts := baseNow.Add(-time.Duration(4-i) * time.Hour)
		if _, err := env.store.SaveModelRun(t.Context(), modItemID, modelID, items.ModelRunDTO{
			ModelUUID:     mod.Item.UncertaintyModel.ModelUUID,
			VersionNumber: 1,
			Quantities:    json.RawMessage(`[]`),
		}, ts); err != nil {
			t.Fatalf("save model run %d: %v", i, err)
		}
	}
	res3, err := env.store.PruneOldRuns(t.Context(), baseNow, 2, 90*24*time.Hour)
	if err != nil {
		t.Fatalf("PruneOldRuns model: %v", err)
	}
	if res3.ModelRunsDeleted < 2 {
		t.Fatalf("expected at least 2 model runs pruned, got %+v", res3)
	}
	var modRemaining int
	if err := env.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM dw_uncertainty_model_runs WHERE item_id = $1`, modItemID).Scan(&modRemaining); err != nil {
		t.Fatalf("count model remaining: %v", err)
	}
	if modRemaining != 2 {
		t.Fatalf("expected 2 remaining model runs, got %d", modRemaining)
	}
}

func ptrInt64(v int64) *int64 { return &v }

func extractDeadlineProb(t *testing.T, raw []byte) float64 {
	t.Helper()
	var run items.ForecastRunDTO
	if err := json.Unmarshal(raw, &run); err != nil {
		t.Fatalf("decode forecast run: %v", err)
	}
	var counter items.ForecastCounterDTO
	if err := json.Unmarshal(run.Counter, &counter); err != nil {
		t.Fatalf("decode counter: %v (%s)", err, string(run.Counter))
	}
	if counter.DeadlineProbability == nil {
		t.Fatalf("missing deadlineProbability in %s", string(run.Counter))
	}
	return *counter.DeadlineProbability
}
