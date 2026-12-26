package items_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/items"
)

func TestF48_WebhookSSRFDefenseUnit(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	t.Run("default validator rejects non-https and all non-public IPs", func(t *testing.T) {
		blocked := []string{
			"http://example.com/hook",
			"ftp://example.com/hook",
			"https://127.0.0.1/hook",
			"https://127.1.2.3/hook",
			"https://[::1]/hook",
			"https://10.0.0.1/hook",
			"https://172.16.0.1/hook",
			"https://192.168.1.1/hook",
			"https://169.254.169.254/latest/meta-data",
			"https://[fe80::1]/hook",
			"https://100.64.0.1/hook",
			"https://[fc00::1]/hook",
			"https://[fd12::1]/hook",
			"https://0.0.0.0/hook",
			"https://[::]/hook",
			"https://224.0.0.1/hook",
			"https://[ff02::1]/hook",
			"https://[::ffff:127.0.0.1]/hook",
			"https://[::ffff:169.254.169.254]/hook",
			"https://[::ffff:10.0.0.1]/hook",
			"https://user:pass@93.184.216.34/hook",
		}
		for _, raw := range blocked {
			err := items.ValidateWebhookEndpoint(context.Background(), raw)
			if err == nil {
				t.Fatalf("expected endpoint %q to be rejected", raw)
			}
			var prob *items.ProblemError
			if !errors.As(err, &prob) || prob.Status != http.StatusBadRequest {
				t.Fatalf("endpoint %q: expected 400 ProblemError, got %v", raw, err)
			}
		}
	})

	t.Run("default dispatcher rejects http, loopback, DNS rebinding, and redirects", func(t *testing.T) {
		var secretHits atomic.Int32
		internalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			secretHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer internalSrv.Close()

		// Production default dispatcher (no test bypass!).
		d := items.NewHTTPAlertDispatcher(&http.Client{Timeout: 2 * time.Second}, nil, logger)

		// 1. Plain http:// loopback must be refused before any network connection.
		res := d.Dispatch(context.Background(), items.AlertDeliveryJob{
			DeliveryUUID: "d-http",
			Channel:      items.AlertChannelWebhook,
			Endpoint:     internalSrv.URL,
			OccurredAt:   time.Now().UTC(),
		})
		if res.Err == nil || secretHits.Load() != 0 {
			t.Fatalf("expected http loopback blocked, got res=%+v hits=%d", res, secretHits.Load())
		}

		// 2. HTTPS to loopback IP must be refused at connect time by DialContext.
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			secretHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer tlsSrv.Close()

		resTLS := d.Dispatch(context.Background(), items.AlertDeliveryJob{
			DeliveryUUID: "d-https-loopback",
			Channel:      items.AlertChannelWebhook,
			Endpoint:     tlsSrv.URL,
			OccurredAt:   time.Now().UTC(),
		})
		if resTLS.Err == nil || secretHits.Load() != 0 {
			t.Fatalf("expected https loopback blocked by DialContext, got res=%+v hits=%d", resTLS, secretHits.Load())
		}

		// 3. DNS rebinding: save-time check sees public IP, connect-time lookup returns 169.254.169.254.
		rebindDispatcher := items.NewHTTPAlertDispatcherWithResolver(
			&http.Client{Timeout: 2 * time.Second},
			nil,
			logger,
			func(_ context.Context, _ string) ([]net.IP, error) {
				return []net.IP{net.ParseIP("169.254.169.254")}, nil
			},
		)
		resRebind := rebindDispatcher.Dispatch(context.Background(), items.AlertDeliveryJob{
			DeliveryUUID: "d-rebind",
			Channel:      items.AlertChannelWebhook,
			Endpoint:     "https://rebind.example.test/hook",
			OccurredAt:   time.Now().UTC(),
		})
		if resRebind.Err == nil {
			t.Fatalf("expected DNS rebinding to metadata IP to fail closed, got %+v", resRebind)
		}

		// 4. Redirect to internal target must NOT be followed.
		redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, internalSrv.URL, http.StatusFound)
		}))
		defer redirectSrv.Close()

		insecureForRedirectTest := items.NewHTTPAlertDispatcherForTest(redirectSrv.Client(), nil, logger)
		resRedir := insecureForRedirectTest.Dispatch(context.Background(), items.AlertDeliveryJob{
			DeliveryUUID: "d-redir",
			Channel:      items.AlertChannelWebhook,
			Endpoint:     redirectSrv.URL,
			OccurredAt:   time.Now().UTC(),
		})
		if resRedir.Err == nil || secretHits.Load() != 0 {
			t.Fatalf("expected redirect refused and internal target never hit, got res=%+v hits=%d", resRedir, secretHits.Load())
		}
	})
}

func TestF49_ForecastDateBoundsAndConcurrencyLimiter(t *testing.T) {
	env := setupTestEnv(t)
	blockingFc := &blockingForecaster{
		started: make(chan struct{}, 4),
		release: make(chan struct{}),
	}
	svc := items.NewService(env.store, blockingFc, fakeModelCalc{}, env.svc.Now)
	svc.SetModelCalcLimits(1, 1, 5*time.Second)
	h := items.NewHandler(svc, items.HandlerConfig{})

	c := createCounter(t, h, "DoS Guard Counter", 100, 3600, "")
	auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}

	// Year 0001 date MUST be rejected with 400.
	badDate := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservedAt: "0001-01-01T00:00:00Z", Value: 1}},
	}, auth)
	if badDate.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for year 0001 observation, got %d %s", badDate.Code, badDate.Body.String())
	}

	// Add valid observations.
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-18T00:00:00Z", Value: 0},
			{ObservedAt: "2026-12-19T00:00:00Z", Value: 10},
			{ObservedAt: "2026-12-20T00:00:00Z", Value: 20},
		},
	}, auth); r.Code != http.StatusOK {
		t.Fatalf("add valid obs: %d %s", r.Code, r.Body.String())
	}

	// Saturate shared limiter with 1 in-flight forecast; second concurrent forecast returns 429!
	done := make(chan int, 1)
	go func() {
		r := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, auth)
		done <- r.Code
	}()
	<-blockingFc.started

	second := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, auth)
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when forecast concurrency limiter saturated, got %d %s", second.Code, second.Body.String())
	}
	if second.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on forecast 429")
	}

	close(blockingFc.release)
	if code := <-done; code != http.StatusCreated {
		t.Fatalf("first forecast expected 201, got %d", code)
	}
}

type blockingForecaster struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingForecaster) RunForecast(ctx context.Context, in items.ForecastInput) (items.ForecastRunDTO, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return items.ForecastRunDTO{}, ctx.Err()
	case <-b.release:
		return fakeForecaster{}.RunForecast(ctx, in)
	}
}

func TestF50_RotateLinkRevokesDashboardAndModelAccess(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{})

	counter := createCounter(t, h, "Secret Counter", 100, 3600, "")
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-18T00:00:00Z", Value: 0},
			{ObservedAt: "2026-12-19T00:00:00Z", Value: 10},
			{ObservedAt: "2026-12-20T00:00:00Z", Value: 20},
		},
	}, map[string]string{"Authorization": "Bearer " + counter.OwnerToken}); r.Code != http.StatusOK {
		t.Fatalf("add obs: %d", r.Code)
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(1)}, map[string]string{
		"Authorization": "Bearer " + counter.OwnerToken,
	}); r.Code != http.StatusCreated {
		t.Fatalf("forecast: %d", r.Code)
	}

	// Add counter share link to a dashboard.
	dashRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindLinkCollection, Name: "Dash",
	}, nil)
	var dash items.ItemCreatedDTO
	_ = json.Unmarshal(dashRec.Body.Bytes(), &dash)
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/entries", items.AddEntryRequest{Token: counter.ShareToken}, map[string]string{
		"Authorization": "Bearer " + dash.OwnerToken,
	}); r.Code != http.StatusCreated {
		t.Fatalf("add dash entry: %d %s", r.Code, r.Body.String())
	}

	// Add counter share link to a bound model.
	modRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel, UncertaintyModel: &items.CreateModelRequest{Name: "Bound"},
	}, nil)
	var mod items.ItemCreatedDTO
	_ = json.Unmarshal(modRec.Body.Bytes(), &mod)
	boundQ := json.RawMessage(fmt.Sprintf(`[
		{"name":"r","kind":"input","input":{"shape":"bound","source":{"kind":"counter_forecast","projectUuid":%q,"field":"rate_per_day"}}}
	]`, counter.Item.MeasurementProject.ProjectUUID))
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/versions", items.ModelVersionCreateRequest{
		Quantities: boundQ, CounterLinks: []string{counter.ShareToken},
	}, map[string]string{"Authorization": "Bearer " + mod.OwnerToken}); r.Code != http.StatusCreated {
		t.Fatalf("add bound version: %d %s", r.Code, r.Body.String())
	}

	// Before rotation: dashboard can read counter, model can run.
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item?item="+counter.Item.Item.ItemUUID, nil, map[string]string{
		"Authorization": "Bearer " + dash.ShareToken,
	}); r.Code != http.StatusOK {
		t.Fatalf("expected dashboard read 200 before rotation, got %d", r.Code)
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, map[string]string{
		"Authorization": "Bearer " + mod.OwnerToken,
	}); r.Code != http.StatusCreated {
		t.Fatalf("expected model run 201 before rotation, got %d %s", r.Code, r.Body.String())
	}

	// Rotate the share link.
	var shareLinkUUID string
	for _, l := range counter.Item.Links {
		if l.Role == items.RoleShare {
			shareLinkUUID = l.LinkUUID
		}
	}
	rotRec := doReq(t, h, http.MethodPost, "/api/v1/app/item/links/"+shareLinkUUID+"/rotate", nil, map[string]string{
		"Authorization": "Bearer " + counter.OwnerToken,
	})
	if rotRec.Code != http.StatusOK {
		t.Fatalf("rotate link: %d %s", rotRec.Code, rotRec.Body.String())
	}
	var rotated items.ItemLinkRotatedDTO
	_ = json.Unmarshal(rotRec.Body.Bytes(), &rotated)

	// After rotation:
	// 1. Dashboard MUST NOT read counter (nor leak the new token!).
	dashReadChild := doReq(t, h, http.MethodGet, "/api/v1/app/item?item="+counter.Item.Item.ItemUUID, nil, map[string]string{
		"Authorization": "Bearer " + dash.ShareToken,
	})
	if dashReadChild.Code != http.StatusNotFound {
		t.Fatalf("expected 404 reading counter via dashboard after link rotation, got %d %s", dashReadChild.Code, dashReadChild.Body.String())
	}
	dashSelf := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + dash.OwnerToken,
	})
	if strings.Contains(dashSelf.Body.String(), rotated.Token) {
		t.Fatal("dashboard response leaked newly rotated token!")
	}
	// 2. Bound model holding old share link MUST lose access (403).
	modRunAfter := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, map[string]string{
		"Authorization": "Bearer " + mod.OwnerToken,
	})
	if modRunAfter.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for model using rotated-away share link, got %d %s", modRunAfter.Code, modRunAfter.Body.String())
	}
	// 3. New share token itself works directly.
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + rotated.Token,
	}); r.Code != http.StatusOK {
		t.Fatalf("expected new share token 200, got %d", r.Code)
	}
}

func TestF55_SecondCounterRunIsolatesHistoryResetsCompletionAndPoolsPace(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{})

	c := createCounter(t, h, "Repeatable Sprint", 100, 3600*24*90, "")
	auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}

	// Run 1: Jan 1..6 goes 0 -> 20 -> 40 -> 60 -> 80 -> 100 (20/day, completes!).
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{
			{ObservedAt: "2026-01-01T00:00:00Z", Value: 0},
			{ObservedAt: "2026-01-02T00:00:00Z", Value: 20},
			{ObservedAt: "2026-01-03T00:00:00Z", Value: 40},
			{ObservedAt: "2026-01-04T00:00:00Z", Value: 60},
			{ObservedAt: "2026-01-05T00:00:00Z", Value: 80},
			{ObservedAt: "2026-01-06T00:00:00Z", Value: 100},
		},
	}, auth); r.Code != http.StatusOK {
		t.Fatalf("run 1 measurements: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(1)}, auth); r.Code != http.StatusCreated {
		t.Fatalf("run 1 forecast: %d %s", r.Code, r.Body.String())
	}

	// Start Run 2! Must reset completion state so counter is active again.
	run2Rec := doReq(t, h, http.MethodPost, "/api/v1/app/item/runs", items.CreateRunRequest{
		ProjectCode: "run-2",
		Name:        "Run 2",
	}, auth)
	if run2Rec.Code != http.StatusCreated {
		t.Fatalf("create run 2: %d %s", run2Rec.Code, run2Rec.Body.String())
	}
	var readAfterRun2 items.ItemReadDTO
	_ = json.Unmarshal(run2Rec.Body.Bytes(), &readAfterRun2)
	if readAfterRun2.MeasurementProject.Status != "active" {
		t.Fatalf("expected project status reset to active on run 2, got %q", readAfterRun2.MeasurementProject.Status)
	}
	if readAfterRun2.MeasurementProject.Target.State != "active" {
		t.Fatalf("expected target state reset to active on run 2, got %q", readAfterRun2.MeasurementProject.Target.State)
	}
	// Latest forecast for brand-new Run 2 must NOT return stale Run 1 completed forecast!
	if latest := doReq(t, h, http.MethodGet, "/api/v1/app/forecast/latest", nil, auth); latest.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for latest forecast on empty run 2, got %d %s", latest.Code, latest.Body.String())
	}

	// Add Run 2 measurements after 55-day gap: Mar 1..3 -> 0, 5, 10 (5/day).
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{
			{ObservedAt: "2026-03-01T00:00:00Z", Value: 0},
			{ObservedAt: "2026-03-02T00:00:00Z", Value: 5},
			{ObservedAt: "2026-03-03T00:00:00Z", Value: 10},
		},
	}, auth); r.Code != http.StatusOK {
		t.Fatalf("run 2 measurements: %d %s", r.Code, r.Body.String())
	}

	// Forecast Run 2 with runSimilar=false: MUST use ONLY Run 2's 3 observations (~5/day, NOT mixed with Run 1!).
	fcRun2 := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(42)}, auth)
	if fcRun2.Code != http.StatusCreated {
		t.Fatalf("run 2 forecast: %d %s", fcRun2.Code, fcRun2.Body.String())
	}
	var run2DTO items.ForecastRunDTO
	_ = json.Unmarshal(fcRun2.Body.Bytes(), &run2DTO)
	if run2DTO.InputCount != 3 {
		t.Fatalf("expected Run 2 forecast inputCount=3 (isolated from Run 1), got %d", run2DTO.InputCount)
	}
	var run2Counter items.ForecastCounterDTO
	_ = json.Unmarshal(run2DTO.Counter, &run2Counter)
	if math.Abs(run2Counter.Rate.PerDay-5.0) > 1.0 {
		t.Fatalf("expected Run 2 isolated rate ~5/day, got %v", run2Counter.Rate.PerDay)
	}
	if run2Counter.PooledRunCount != 1 {
		t.Fatalf("expected pooledRunCount=1 when runSimilar=false, got %d", run2Counter.PooledRunCount)
	}

	// Enable runSimilar=true -> pools Run 1 (20/day) + Run 2 (5/day) without spanning the idle gap!
	simTrue := true
	if r := doReq(t, h, http.MethodPatch, "/api/v1/app/item", items.UpdateSettingsRequest{
		Project: &items.UpdateProjectRequest{RunSimilar: &simTrue},
	}, auth); r.Code != http.StatusOK {
		t.Fatalf("enable runSimilar: %d %s", r.Code, r.Body.String())
	}
	fcPooled := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(42)}, auth)
	if fcPooled.Code != http.StatusCreated {
		t.Fatalf("pooled forecast: %d %s", fcPooled.Code, fcPooled.Body.String())
	}
	var pooledDTO items.ForecastRunDTO
	_ = json.Unmarshal(fcPooled.Body.Bytes(), &pooledDTO)
	var pooledCounter items.ForecastCounterDTO
	_ = json.Unmarshal(pooledDTO.Counter, &pooledCounter)
	if pooledCounter.PooledRunCount != 2 {
		t.Fatalf("expected pooledRunCount=2 when runSimilar=true, got %d", pooledCounter.PooledRunCount)
	}
	if pooledCounter.Rate.PerDay <= 6.0 || pooledCounter.Rate.PerDay > 22.0 {
		t.Fatalf("expected pooled rate between Run 2 (5/day) and Run 1 (20/day), got %v", pooledCounter.Rate.PerDay)
	}
}

func TestF56_PlanForecastOverdueUnfinishedAndNeverFraction(t *testing.T) {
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

	// Part 1: Overdue unfinished estimate project (low=Dec 1, high=Dec 5, now=Dec 21, STILL active!).
	overdue := createCounter(t, h, "Overdue Part", 100, 3600*24*30, "acct-a")
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/estimates", items.CreateEstimateRequest{
		EstimatedAt: "2026-11-25T00:00:00Z",
		LowDate:     "2026-12-01T00:00:00Z",
		HighDate:    "2026-12-05T00:00:00Z",
		Note:        "way overdue",
	}, map[string]string{"Authorization": "Bearer " + overdue.OwnerToken}); r.Code != http.StatusCreated {
		t.Fatalf("create overdue estimate: %d %s", r.Code, r.Body.String())
	}

	planRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindPlan, Name: "Overdue Plan",
	}, map[string]string{items.UserTokenHeader: "acct-a"})
	var plan items.ItemCreatedDTO
	_ = json.Unmarshal(planRec.Body.Bytes(), &plan)
	planAuth := map[string]string{"Authorization": "Bearer " + plan.OwnerToken, items.UserTokenHeader: "acct-a"}

	// Plan deadline is RIGHT NOW (2026-12-21T12:00:00Z).
	deadlineNow := env.svc.Now().Format(time.RFC3339)
	if r := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Deadline:         &deadlineNow,
		Parts: []items.PlanUpdatePartRequest{
			{ItemUUID: overdue.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}},
		},
	}, planAuth); r.Code != http.StatusOK {
		t.Fatalf("update overdue plan: %d %s", r.Code, r.Body.String())
	}
	fcRec := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth)
	if fcRec.Code != http.StatusOK {
		t.Fatalf("overdue plan forecast: %d %s", fcRec.Code, fcRec.Body.String())
	}
	var overduePlanDTO items.PlanForecastDTO
	_ = json.Unmarshal(fcRec.Body.Bytes(), &overduePlanDTO)
	if overduePlanDTO.CompletedParts != 0 {
		t.Fatalf("expected 0 completed parts, got %d", overduePlanDTO.CompletedParts)
	}
	if overduePlanDTO.DeadlineProbability != nil && *overduePlanDTO.DeadlineProbability > 0.1 {
		t.Fatalf("overdue unfinished part MUST NOT have high probability of finishing at now; got %v", *overduePlanDTO.DeadlineProbability)
	}
	medianAt, err := time.Parse(time.RFC3339Nano, overduePlanDTO.Median)
	if err != nil || !medianAt.After(env.svc.Now()) {
		t.Fatalf("expected overdue unfinished part median strictly after now (%s), got %q", env.svc.Now(), overduePlanDTO.Median)
	}

	// Part 2: Stalled counter (negative trend -> neverCount > 0) inside a plan MUST reduce deadlineProbability!
	stalled := createCounter(t, h, "Stalled Part", 100, 3600*24*30, "acct-a")
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-18T00:00:00Z", Value: 50},
			{ObservedAt: "2026-12-19T00:00:00Z", Value: 45},
			{ObservedAt: "2026-12-20T00:00:00Z", Value: 40},
			{ObservedAt: "2026-12-21T00:00:00Z", Value: 35},
		},
	}, map[string]string{"Authorization": "Bearer " + stalled.OwnerToken}); r.Code != http.StatusOK {
		t.Fatalf("stalled obs: %d", r.Code)
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{
		Method: items.ForecastMethodBootstrap, Seed: ptrInt64(7),
	}, map[string]string{"Authorization": "Bearer " + stalled.OwnerToken}); r.Code != http.StatusCreated {
		t.Fatalf("stalled forecast: %d %s", r.Code, r.Body.String())
	}

	plan2Rec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindPlan, Name: "Stalled Plan",
	}, map[string]string{items.UserTokenHeader: "acct-a"})
	var plan2 items.ItemCreatedDTO
	_ = json.Unmarshal(plan2Rec.Body.Bytes(), &plan2)
	plan2Auth := map[string]string{"Authorization": "Bearer " + plan2.OwnerToken, items.UserTokenHeader: "acct-a"}

	farDeadline := "2027-06-01T00:00:00Z"
	if r := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Deadline:         &farDeadline,
		Parts: []items.PlanUpdatePartRequest{
			{ItemUUID: stalled.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}},
		},
	}, plan2Auth); r.Code != http.StatusOK {
		t.Fatalf("update stalled plan: %d %s", r.Code, r.Body.String())
	}
	fc2Rec := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, plan2Auth)
	if fc2Rec.Code != http.StatusOK {
		t.Fatalf("stalled plan forecast: %d %s", fc2Rec.Code, fc2Rec.Body.String())
	}
	var stalledPlanDTO items.PlanForecastDTO
	_ = json.Unmarshal(fc2Rec.Body.Bytes(), &stalledPlanDTO)
	if stalledPlanDTO.HorizonMissFraction == nil || *stalledPlanDTO.HorizonMissFraction < 0.9 {
		t.Fatalf("expected stalled plan horizonMissFraction ~1.0, got %+v", stalledPlanDTO.HorizonMissFraction)
	}
	if stalledPlanDTO.DeadlineProbability == nil || *stalledPlanDTO.DeadlineProbability > 0.1 {
		t.Fatalf("expected stalled plan deadlineProbability ~0, got %+v", stalledPlanDTO.DeadlineProbability)
	}
}

func TestF57_StartValueAndCanonicalProgressPercent(t *testing.T) {
	env := setupTestEnv(t)
	h := env.handler

	// Increasing counter: startValue=50, targetValue=100, current=75 -> 50% (NOT 75%!).
	startVal := 50.0
	expiry := 3600
	rec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind:              items.KindMeasurementProject,
		IdleExpirySeconds: &expiry,
		MeasurementProject: &items.CreateMeasurementRequest{
			Kind:       "deadline_forecast",
			Name:       "Offset Counter",
			StartValue: &startVal,
			StartedAt:  "2026-12-01T00:00:00Z",
			Series: []items.CreateSeriesRequest{{
				SeriesCode: "value", Name: "pages", UnitSlug: "unitless", CompletionDirection: "increase", Source: "manual",
			}},
			Target: items.CreateTargetRequest{
				TargetCode: "done", Name: "Target", TargetValue: 100, State: "active",
			},
		},
	}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create offset counter: %d %s", rec.Code, rec.Body.String())
	}
	var created items.ItemCreatedDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	auth := map[string]string{"Authorization": "Bearer " + created.OwnerToken}

	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-10T00:00:00Z", Value: 75}},
	}, auth); r.Code != http.StatusOK {
		t.Fatalf("add measurement: %d %s", r.Code, r.Body.String())
	}

	readRec := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, auth)
	var read items.ItemReadDTO
	_ = json.Unmarshal(readRec.Body.Bytes(), &read)
	if read.MeasurementProject.StartValue == nil || *read.MeasurementProject.StartValue != 50 {
		t.Fatalf("expected startValue=50, got %+v", read.MeasurementProject.StartValue)
	}
	if read.CounterProgress == nil || read.CounterProgress.Percent == nil || math.Abs(*read.CounterProgress.Percent-50.0) > 1e-6 {
		t.Fatalf("expected canonical progressPercent=50, got %+v", read.CounterProgress)
	}
	if read.CounterProgress.ProgressPercent == nil || math.Abs(*read.CounterProgress.ProgressPercent-50.0) > 1e-6 {
		t.Fatalf("expected counterProgress.progressPercent=50, got %+v", read.CounterProgress)
	}
	if read.MeasurementProject.ProgressPercent == nil || math.Abs(*read.MeasurementProject.ProgressPercent-50.0) > 1e-6 {
		t.Fatalf("expected measurementProject.progressPercent=50, got %+v", read.MeasurementProject.ProgressPercent)
	}

	// Countdown counter: startValue=100, targetValue=0, current=25 -> 75%!
	cdStart := 100.0
	cdRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind:              items.KindMeasurementProject,
		IdleExpirySeconds: &expiry,
		MeasurementProject: &items.CreateMeasurementRequest{
			Kind:       "deadline_forecast",
			Name:       "Burn-down",
			StartValue: &cdStart,
			Series: []items.CreateSeriesRequest{{
				SeriesCode: "bugs", Name: "bugs", UnitSlug: "unitless", CompletionDirection: "decrease", Source: "manual",
			}},
			Target: items.CreateTargetRequest{
				TargetCode: "done", Name: "Zero", TargetValue: 0, State: "active",
			},
		},
	}, nil)
	var cd items.ItemCreatedDTO
	_ = json.Unmarshal(cdRec.Body.Bytes(), &cd)
	cdAuth := map[string]string{"Authorization": "Bearer " + cd.OwnerToken}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-10T00:00:00Z", Value: 25}},
	}, cdAuth); r.Code != http.StatusOK {
		t.Fatalf("add countdown obs: %d", r.Code)
	}
	cdReadRec := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, cdAuth)
	var cdRead items.ItemReadDTO
	_ = json.Unmarshal(cdReadRec.Body.Bytes(), &cdRead)
	if cdRead.CounterProgress == nil || cdRead.CounterProgress.ProgressPercent == nil || math.Abs(*cdRead.CounterProgress.ProgressPercent-75.0) > 1e-6 {
		t.Fatalf("expected countdown progressPercent=75, got %+v", cdRead.CounterProgress)
	}
}

func TestF58_PerProjectObservationUUIDBatchValidationAndCSV(t *testing.T) {
	env := setupTestEnv(t)
	h := env.handler

	cA := createCounter(t, h, "Counter A", 100, 3600, "")
	cB := createCounter(t, h, "Counter B", 100, 3600, "")
	authA := map[string]string{"Authorization": "Bearer " + cA.OwnerToken}
	authB := map[string]string{"Authorization": "Bearer " + cB.OwnerToken}

	sharedUUID := uuid.NewString()
	// Insert into Counter A.
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservationUUID: sharedUUID, ObservedAt: "2026-12-20T00:00:00Z", Value: 10}},
	}, authA); r.Code != http.StatusOK {
		t.Fatalf("insert into A: %d %s", r.Code, r.Body.String())
	}
	// Insert SAME observationUuid into Counter B -> MUST actually store in B!
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservationUUID: sharedUUID, ObservedAt: "2026-12-20T00:00:00Z", Value: 25}},
	}, authB); r.Code != http.StatusOK {
		t.Fatalf("insert into B: %d %s", r.Code, r.Body.String())
	}
	listB := doReq(t, h, http.MethodGet, "/api/v1/app/item/measurements", nil, authB)
	var pageB items.ItemMeasurementPageDTO
	_ = json.Unmarshal(listB.Body.Bytes(), &pageB)
	if len(pageB.Rows) != 1 || pageB.Rows[0].Value != 25 {
		t.Fatalf("expected observation stored in Counter B (not silently dropped!), got %+v", pageB.Rows)
	}

	// Batch with 1 valid row and 1 bad row -> 400 (never 500!), and valid row NOT partially committed.
	badBatch := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-21T00:00:00Z", Value: 30},
			{ObservedAt: "not-a-date", Value: 40},
		},
	}, authB)
	if badBatch.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for batch with bad row, got %d %s", badBatch.Code, badBatch.Body.String())
	}
	listBAfter := doReq(t, h, http.MethodGet, "/api/v1/app/item/measurements", nil, authB)
	var pageBAfter items.ItemMeasurementPageDTO
	_ = json.Unmarshal(listBAfter.Body.Bytes(), &pageBAfter)
	if len(pageBAfter.Rows) != 1 {
		t.Fatalf("expected 0 rows persisted from rejected batch, got %d", len(pageBAfter.Rows))
	}

	// CSV import: parses formatted numbers ("1,200") AND reports rejected rows explicitly (never silently skips!).
	cCSV := createCounter(t, h, "CSV Counter", 5000, 3600, "")
	authCSV := map[string]string{"Authorization": "Bearer " + cCSV.OwnerToken}
	csvPayload := "observedAt,value\n2026-12-20T00:00:00Z,\"1,200\"\n2026-12-21T00:00:00Z,not-a-number\n2026-12-22T00:00:00Z,1500\n"
	csvRec := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements/csv", items.MeasurementCSVRequest{CSV: csvPayload}, authCSV)
	if csvRec.Code != http.StatusOK {
		t.Fatalf("csv import: %d %s", csvRec.Code, csvRec.Body.String())
	}
	var csvResp items.MeasurementBulkResponseDTO
	_ = json.Unmarshal(csvRec.Body.Bytes(), &csvResp)
	if csvResp.Accepted != 2 || csvResp.Rejected != 1 {
		t.Fatalf("expected accepted=2 (including '1,200') and rejected=1 (bad row reported!), got %+v", csvResp)
	}
	listCSV := doReq(t, h, http.MethodGet, "/api/v1/app/item/measurements", nil, authCSV)
	var pageCSV items.ItemMeasurementPageDTO
	_ = json.Unmarshal(listCSV.Body.Bytes(), &pageCSV)
	if len(pageCSV.Rows) != 2 || pageCSV.Rows[0].Value != 1200 || pageCSV.Rows[1].Value != 1500 {
		t.Fatalf("expected stored values [1200, 1500], got %+v", pageCSV.Rows)
	}
}

func TestF59_DiamondDAGModelAndCopyWithLinks(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{})

	// Leaf model C with two outputs: x=10, y=20.
	cRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel,
		UncertaintyModel: &items.CreateModelRequest{
			Name: "Leaf C",
			Quantities: json.RawMessage(`[
				{"name":"x","kind":"input","input":{"shape":"fixed","value":10}},
				{"name":"y","kind":"input","input":{"shape":"fixed","value":20}}
			]`),
		},
	}, nil)
	var modC items.ItemCreatedDTO
	_ = json.Unmarshal(cRec.Body.Bytes(), &modC)
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, map[string]string{
		"Authorization": "Bearer " + modC.OwnerToken,
	}); r.Code != http.StatusCreated {
		t.Fatalf("run leaf C: %d %s", r.Code, r.Body.String())
	}

	// Model A depends on C.x; Model B depends on C.y; Parent depends on A.out and B.out (diamond DAG!).
	makeChild := func(name, field string) items.ItemCreatedDTO {
		r := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
			Kind: items.KindUncertaintyModel, UncertaintyModel: &items.CreateModelRequest{Name: name},
		}, nil)
		var m items.ItemCreatedDTO
		_ = json.Unmarshal(r.Body.Bytes(), &m)
		q := json.RawMessage(fmt.Sprintf(`[
			{"name":"in","kind":"input","input":{"shape":"bound","source":{"kind":"model_output","projectUuid":%q,"field":%q}}},
			{"name":"out","kind":"formula","formula":"in * 2"}
		]`, modC.Item.Item.ItemUUID, field))
		if vr := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/versions", items.ModelVersionCreateRequest{
			Quantities: q, CounterLinks: []string{modC.ShareToken},
		}, map[string]string{"Authorization": "Bearer " + m.OwnerToken}); vr.Code != http.StatusCreated {
			t.Fatalf("version %s: %d %s", name, vr.Code, vr.Body.String())
		}
		if rr := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, map[string]string{
			"Authorization": "Bearer " + m.OwnerToken,
		}); rr.Code != http.StatusCreated {
			t.Fatalf("run %s: %d %s", name, rr.Code, rr.Body.String())
		}
		return m
	}
	modA := makeChild("Mid A", "x")
	modB := makeChild("Mid B", "y")

	parentRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel, UncertaintyModel: &items.CreateModelRequest{Name: "Diamond Parent"},
	}, nil)
	var parent items.ItemCreatedDTO
	_ = json.Unmarshal(parentRec.Body.Bytes(), &parent)
	parentQ := json.RawMessage(fmt.Sprintf(`[
		{"name":"a_val","kind":"input","input":{"shape":"bound","source":{"kind":"model_output","projectUuid":%q,"field":"out"}}},
		{"name":"b_val","kind":"input","input":{"shape":"bound","source":{"kind":"model_output","projectUuid":%q,"field":"out"}}},
		{"name":"sum","kind":"formula","formula":"a_val + b_val"}
	]`, modA.Item.Item.ItemUUID, modB.Item.Item.ItemUUID))
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/versions", items.ModelVersionCreateRequest{
		Quantities:   parentQ,
		CounterLinks: []string{modA.ShareToken, modB.ShareToken},
	}, map[string]string{"Authorization": "Bearer " + parent.OwnerToken}); r.Code != http.StatusCreated {
		t.Fatalf("parent version: %d %s", r.Code, r.Body.String())
	}

	// Diamond DAG MUST succeed (NOT 400 Cyclic linked model!).
	runParent := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, map[string]string{
		"Authorization": "Bearer " + parent.OwnerToken,
	})
	if runParent.Code != http.StatusCreated {
		t.Fatalf("diamond DAG model run failed (false cycle?): %d %s", runParent.Code, runParent.Body.String())
	}

	// Copy model with linked inputs -> copied model preserves link access and runs with 201 (NOT 403!).
	copyRec := doReq(t, h, http.MethodPost, "/api/v1/app/item/model/copy", items.ModelCopyRequest{Name: "Copied Parent"}, map[string]string{
		"Authorization": "Bearer " + parent.ShareToken,
	})
	if copyRec.Code != http.StatusCreated {
		t.Fatalf("copy model: %d %s", copyRec.Code, copyRec.Body.String())
	}
	var copied items.ItemCreatedDTO
	_ = json.Unmarshal(copyRec.Body.Bytes(), &copied)

	runCopied := doReq(t, h, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, map[string]string{
		"Authorization": "Bearer " + copied.OwnerToken,
	})
	if runCopied.Code != http.StatusCreated {
		t.Fatalf("copied linked model run failed (403?): %d %s", runCopied.Code, runCopied.Body.String())
	}
}

func TestF60_ExpiredPlanPartReportedMissingAndCacheClockInvariant(t *testing.T) {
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

	// Create 2 parts: one long-lived, one short-lived (600s).
	pLong := createCounter(t, h, "Long Part", 50, 3600*24*30, "acct-a")
	pShort := createCounter(t, h, "Short Part", 50, 600, "acct-a")
	for _, tok := range []string{pLong.OwnerToken, pShort.OwnerToken} {
		if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
			Rows: []items.MeasurementRowRequest{
				{ObservedAt: "2026-12-18T12:00:00Z", Value: 0},
				{ObservedAt: "2026-12-19T12:00:00Z", Value: 10},
				{ObservedAt: "2026-12-20T12:00:00Z", Value: 20},
				{ObservedAt: "2026-12-21T12:00:00Z", Value: 30},
			},
		}, map[string]string{"Authorization": "Bearer " + tok}); r.Code != http.StatusOK {
			t.Fatalf("obs: %d", r.Code)
		}
		if r := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(1)}, map[string]string{
			"Authorization": "Bearer " + tok,
		}); r.Code != http.StatusCreated {
			t.Fatalf("fc: %d", r.Code)
		}
	}

	planRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindPlan, Name: "Cache & Expiry Plan",
	}, map[string]string{items.UserTokenHeader: "acct-a"})
	var plan items.ItemCreatedDTO
	_ = json.Unmarshal(planRec.Body.Bytes(), &plan)
	planAuth := map[string]string{"Authorization": "Bearer " + plan.OwnerToken, items.UserTokenHeader: "acct-a"}

	if r := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Parts: []items.PlanUpdatePartRequest{
			{ItemUUID: pLong.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}},
			{ItemUUID: pShort.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}},
		},
	}, planAuth); r.Code != http.StatusOK {
		t.Fatalf("update plan: %d %s", r.Code, r.Body.String())
	}

	// 1. Forecast at T0, advance clock +30s and +5m -> MUST NOT create duplicate rows!
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth); r.Code != http.StatusOK {
		t.Fatalf("fc T0: %d %s", r.Code, r.Body.String())
	}
	env.nowNano.Store(env.svc.Now().Add(30 * time.Second).UnixNano())
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth); r.Code != http.StatusOK {
		t.Fatalf("fc +30s: %d", r.Code)
	}
	env.nowNano.Store(env.svc.Now().Add(4 * time.Minute).UnixNano())
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth); r.Code != http.StatusOK {
		t.Fatalf("fc +4m30s: %d", r.Code)
	}
	var count int
	if err := env.pool.QueryRow(t.Context(), `
		SELECT COUNT(*) FROM dw_plan_forecast_runs r JOIN dw_items i ON i.id = r.item_id WHERE i.uuid = $1::uuid
	`, plan.Item.Item.ItemUUID).Scan(&count); err != nil {
		t.Fatalf("count plan runs: %v", err)
	}
	if count != 1 {
		t.Fatalf("clock-dependent cache churn! expected 1 stored plan forecast run across 5m refreshes, got %d", count)
	}

	// 2. Advance clock past pShort's 600s expiry -> plan forecast MUST return 200 with pShort in MissingParts (NOT 404!).
	env.nowNano.Store(env.svc.Now().Add(15 * time.Minute).UnixNano())
	expiredFc := doReq(t, h, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth)
	if expiredFc.Code != http.StatusOK {
		t.Fatalf("expected 200 with missingParts when a plan part expires, got %d %s", expiredFc.Code, expiredFc.Body.String())
	}
	var dto items.PlanForecastDTO
	_ = json.Unmarshal(expiredFc.Body.Bytes(), &dto)
	if len(dto.MissingParts) != 1 || dto.MissingParts[0] != pShort.Item.Item.ItemUUID {
		t.Fatalf("expected MissingParts=[%s], got %+v", pShort.Item.Item.ItemUUID, dto.MissingParts)
	}
}

func TestF61_LatestForecastOrderExtremeValuesAndDeleteMeasurement(t *testing.T) {
	env := setupTestEnv(t)
	svc := items.NewService(env.store, realForecaster{}, realModelCalc{}, env.svc.Now)
	h := items.NewHandler(svc, items.HandlerConfig{})

	c := createCounter(t, h, "Backdated & Delete Counter", 100, 3600*24*30, "")
	authOwner := map[string]string{"Authorization": "Bearer " + c.OwnerToken}
	authShare := map[string]string{"Authorization": "Bearer " + c.ShareToken}

	// 1. Forecast empty counter at now (2026-12-21) -> insufficient_data.
	emptyFc := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(1)}, authOwner)
	if emptyFc.Code != http.StatusCreated {
		t.Fatalf("empty forecast: %d %s", emptyFc.Code, emptyFc.Body.String())
	}

	// 2. Advance clock by 1s, add 4 BACKDATED measurements (Dec 1..4) and run forecast.
	env.nowNano.Store(env.svc.Now().Add(time.Second).UnixNano())
	badObsUUID := uuid.NewString()
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{
			{ObservedAt: "2026-12-01T00:00:00Z", Value: 0},
			{ObservedAt: "2026-12-02T00:00:00Z", Value: 10},
			{ObservedAt: "2026-12-03T00:00:00Z", Value: 20},
			{ObservationUUID: badObsUUID, ObservedAt: "2026-12-04T00:00:00Z", Value: 30},
		},
	}, authOwner); r.Code != http.StatusOK {
		t.Fatalf("add backdated obs: %d %s", r.Code, r.Body.String())
	}
	backdatedFc := doReq(t, h, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{Seed: ptrInt64(1)}, authOwner)
	if backdatedFc.Code != http.StatusCreated {
		t.Fatalf("backdated forecast: %d %s", backdatedFc.Code, backdatedFc.Body.String())
	}

	// Latest forecast MUST return the newer real forecast (status="ok", inputCount=4), NOT the old empty one!
	latestRec := doReq(t, h, http.MethodGet, "/api/v1/app/forecast/latest", nil, authOwner)
	var latest items.ForecastRunDTO
	_ = json.Unmarshal(latestRec.Body.Bytes(), &latest)
	if latest.Status != "ok" || latest.InputCount != 4 {
		t.Fatalf("latest forecast stuck on old run! got status=%q inputCount=%d", latest.Status, latest.InputCount)
	}

	// 3. Extreme measurement value returns 400 (never 500!).
	extRec := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-05T00:00:00Z", Value: 1e15}},
	}, authOwner)
	if extRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for extreme value 1e15, got %d %s", extRec.Code, extRec.Body.String())
	}

	// 4. Delete measurement: share link gets 403, owner gets 204 and latest forecast refreshes!
	if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item/measurements/"+badObsUUID, nil, authShare); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting measurement with share link, got %d", r.Code)
	}
	env.nowNano.Store(env.svc.Now().Add(time.Second).UnixNano())
	if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item/measurements/"+badObsUUID, nil, authOwner); r.Code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting measurement with owner link, got %d %s", r.Code, r.Body.String())
	}
	latestAfterDel := doReq(t, h, http.MethodGet, "/api/v1/app/forecast/latest", nil, authOwner)
	var latest2 items.ForecastRunDTO
	_ = json.Unmarshal(latestAfterDel.Body.Bytes(), &latest2)
	if latest2.InputCount != 3 {
		t.Fatalf("expected latest forecast refreshed to inputCount=3 after delete, got %d", latest2.InputCount)
	}
}

func TestF62_AsyncAlertWorkerAndTargetReachedReopenComplete(t *testing.T) {
	env := setupTestEnv(t)
	var hits atomic.Int32
	slowWebhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(350 * time.Millisecond)
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowWebhook.Close()

	env.store.AllowInsecureWebhooksForTest(true)
	dispatcher := items.NewHTTPAlertDispatcherForTest(slowWebhook.Client(), nil, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	svc := items.NewService(env.store, fakeForecaster{}, fakeModelCalc{}, env.svc.Now)
	svc.SetAlertDispatcher(dispatcher)
	t.Cleanup(func() {
		_ = svc.DrainAlerts(context.Background())
	})
	h := items.NewHandler(svc, items.HandlerConfig{})

	c := createCounter(t, h, "Async Alerts Counter", 10, 3600*24*30, "")
	auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/webhooks", items.CreateWebhookRequest{Endpoint: slowWebhook.URL}, auth); r.Code != http.StatusCreated {
		t.Fatalf("add webhook: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/rules", items.AlertRuleSpecDTO{Type: items.AlertRuleTargetReached}, auth); r.Code != http.StatusCreated {
		t.Fatalf("add rule: %d %s", r.Code, r.Body.String())
	}

	// Saving measurement reaching target MUST return quickly (async worker, not blocked 350ms!).
	start := time.Now()
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-20T00:00:00Z", Value: 10}},
	}, auth); r.Code != http.StatusOK {
		t.Fatalf("reach target: %d %s", r.Code, r.Body.String())
	}
	elapsed := time.Since(start)
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("HTTP save blocked on webhook delivery (%v >= 250ms)", elapsed)
	}

	if err := svc.DrainAlerts(t.Context()); err != nil {
		t.Fatalf("drain alerts 1: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 webhook hit after drain, got %d", hits.Load())
	}

	// Reopen MUST reset target_reached condition_met, and POST /complete MUST fire target_reached again!
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/reopen", nil, auth); r.Code != http.StatusOK {
		t.Fatalf("reopen: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/complete", items.CompleteProjectRequest{
		CompletedAt: "2026-12-21T12:00:00Z",
	}, auth); r.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", r.Code, r.Body.String())
	}
	if err := svc.DrainAlerts(t.Context()); err != nil {
		t.Fatalf("drain alerts 2: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2nd webhook hit after reopen+complete, got %d", hits.Load())
	}
	delivRec := doReq(t, h, http.MethodGet, "/api/v1/app/item/alerts/deliveries", nil, auth)
	var delivs items.AlertDeliveryListDTO
	_ = json.Unmarshal(delivRec.Body.Bytes(), &delivs)
	if len(delivs.Deliveries) != 2 || delivs.Deliveries[0].Crossing != 2 || delivs.Deliveries[0].Outcome != items.AlertOutcomeSent {
		t.Fatalf("expected 2 sent deliveries with crossing #2, got %+v", delivs.Deliveries)
	}
}

func TestF63_VerifiedEmailExtractedFromRealSignedJWT(t *testing.T) {
	env := setupTestEnv(t)

	// Generate a real RSA keypair and serve its JWKS from httptest.NewServer.
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	kid := "test-key-1"
	jwksBody, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"alg": "RS256",
			"use": "sig",
			"kid": kid,
			"n":   base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privKey.PublicKey.E)).Bytes()),
		}},
	})
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksBody)
	}))
	defer jwksSrv.Close()

	issuer := "https://auth.test.local"
	verifier, err := auth.NewMultiAudienceVerifier(auth.VerifierConfig{
		Issuer:        issuer,
		EnvironmentID: "env-1",
		Audiences:     []string{"app"},
		JWKSURL:       jwksSrv.URL,
		HTTPClient:    jwksSrv.Client(),
	})
	if err != nil {
		t.Fatalf("build verifier: %v", err)
	}

	// Wire VerifyAccount IDENTICALLY to cmd/server/items_adapters.go (only PrincipalID returned!).
	var emailSent atomic.Int32
	svc := items.NewService(env.store, fakeForecaster{}, fakeModelCalc{}, env.svc.Now)
	svc.SetAlertDispatcher(items.NewHTTPAlertDispatcher(nil, func(_ context.Context, _ items.AlertDeliveryJob) error {
		emailSent.Add(1)
		return nil
	}, slog.New(slog.NewJSONHandler(io.Discard, nil))))

	h := items.NewHandler(svc, items.HandlerConfig{
		VerifyAccount: func(ctx context.Context, token string) (items.AccountIdentity, error) {
			owner, _, err := verifier.Verify(ctx, token)
			if err != nil {
				return items.AccountIdentity{}, items.ErrUserRefused
			}
			return items.AccountIdentity{PrincipalID: owner.ID}, nil
		},
	})

	signJWT := func(claims map[string]any) string {
		hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
		pl, _ := json.Marshal(claims)
		signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pl)
		sum := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, 0x05 /* crypto.SHA256 */, sum[:])
		if err != nil {
			t.Fatalf("sign jwt: %v", err)
		}
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	nowSec := time.Now().UTC().Unix()
	makeCustdClaims := func(sub string, topEmail string, topVerified bool, extEmail string, extVerified bool) map[string]any {
		ext := map[string]any{
			"environment_id":           "env-1",
			"organisation_id":          "org-1",
			"principal_kind":           "application",
			"application_principal_id": sub,
			"token_purpose":            "application_access",
			"groups":                   []string{"custd-group-env-1-app"},
		}
		if extEmail != "" {
			ext["email"] = extEmail
			ext["email_verified"] = extVerified
		}
		claims := map[string]any{
			"iss": issuer,
			"sub": sub,
			"aud": "app",
			"iat": nowSec - 10,
			"exp": nowSec + 300,
			"ext": ext,
		}
		if topEmail != "" {
			claims["email"] = topEmail
			claims["email_verified"] = topVerified
		}
		return claims
	}

	verifiedTopTok := signJWT(makeCustdClaims("user-verified-top", "alice@example.com", true, "", false))
	verifiedExtTok := signJWT(makeCustdClaims("user-verified-ext", "", false, "carol@example.com", true))
	unverifiedTok := signJWT(makeCustdClaims("user-unverified", "bob@example.com", false, "", false))

	c := createCounter(t, h, "Email Alert Counter", 10, 3600, "")

	// Verified email in top-level JWT claims -> 201 Created!
	subOK := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/subscription", nil, map[string]string{
		"Authorization":       "Bearer " + c.OwnerToken,
		items.UserTokenHeader: verifiedTopTok,
	})
	if subOK.Code != http.StatusCreated {
		t.Fatalf("expected 201 subscribing with verified top-level JWT email, got %d %s", subOK.Code, subOK.Body.String())
	}

	// Verified email in Custd Hydra nested ext claims -> 201 Created!
	subExtOK := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/subscription", nil, map[string]string{
		"Authorization":       "Bearer " + c.OwnerToken,
		items.UserTokenHeader: verifiedExtTok,
	})
	if subExtOK.Code != http.StatusCreated {
		t.Fatalf("expected 201 subscribing with verified ext JWT email, got %d %s", subExtOK.Code, subExtOK.Body.String())
	}

	// Unverified email JWT -> 422 app_alert_no_verified_email!
	subUnverified := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/subscription", nil, map[string]string{
		"Authorization":       "Bearer " + c.OwnerToken,
		items.UserTokenHeader: unverifiedTok,
	})
	if subUnverified.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for unverified email JWT, got %d %s", subUnverified.Code, subUnverified.Body.String())
	}

	// Tampered signature JWT -> 401!
	tampered := verifiedTopTok[:len(verifiedTopTok)-4] + "AAAA"
	subTampered := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/subscription", nil, map[string]string{
		"Authorization":       "Bearer " + c.OwnerToken,
		items.UserTokenHeader: tampered,
	})
	if subTampered.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tampered JWT, got %d %s", subTampered.Code, subTampered.Body.String())
	}
}

func TestF64_EstimateStaleRuleVsIdleExpiry(t *testing.T) {
	env := setupTestEnv(t)
	h := env.handler

	// Create counter with default 7-day idle expiry.
	sevenDays := 7 * 24 * 60 * 60
	c := createCounter(t, h, "Stale Window Counter", 10, sevenDays, "")
	auth := map[string]string{"Authorization": "Bearer " + c.OwnerToken}

	// Adding 14-day estimate_stale rule MUST extend idleExpirySeconds past 14 days!
	staleDays := 14
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/alerts/rules", items.AlertRuleSpecDTO{
		Type: items.AlertRuleEstimateStale, StaleDays: &staleDays,
	}, auth); r.Code != http.StatusCreated {
		t.Fatalf("add 14d estimate_stale rule: %d %s", r.Code, r.Body.String())
	}
	readRec := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, auth)
	var read items.ItemReadDTO
	_ = json.Unmarshal(readRec.Body.Bytes(), &read)
	if read.Item.IdleExpirySeconds <= staleDays*86400 {
		t.Fatalf("expected idleExpirySeconds extended past %d seconds, got %d", staleDays*86400, read.Item.IdleExpirySeconds)
	}

	// Attempting to lower idleExpirySeconds to 7 days MUST return 400!
	tooShort := sevenDays
	lowerRec := doReq(t, h, http.MethodPatch, "/api/v1/app/item", items.UpdateSettingsRequest{
		IdleExpirySeconds: &tooShort,
	}, auth)
	if lowerRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when lowering idleExpirySeconds below estimate_stale window, got %d %s", lowerRec.Code, lowerRec.Body.String())
	}
}

func TestF69_DeleteItemAllKindsAndAuth(t *testing.T) {
	env := setupTestEnv(t)
	h := env.handler

	// Create one item of every kind.
	counter := createCounter(t, h, "Delete Counter", 10, 3600, "acct-a")
	dashRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{Kind: items.KindLinkCollection, Name: "Del Dash"}, nil)
	var dash items.ItemCreatedDTO
	_ = json.Unmarshal(dashRec.Body.Bytes(), &dash)
	planRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{Kind: items.KindPlan, Name: "Del Plan"}, nil)
	var plan items.ItemCreatedDTO
	_ = json.Unmarshal(planRec.Body.Bytes(), &plan)
	modRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel, UncertaintyModel: &items.CreateModelRequest{Name: "Del Model"},
	}, nil)
	var mod items.ItemCreatedDTO
	_ = json.Unmarshal(modRec.Body.Bytes(), &mod)

	// Share link MUST be refused with 403.
	if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + counter.ShareToken,
	}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting via share link, got %d %s", r.Code, r.Body.String())
	}
	// Another signed-in account MUST be refused with 403.
	if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item?item="+counter.Item.Item.ItemUUID, nil, map[string]string{
		items.UserTokenHeader: "acct-b",
	}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting another user's item, got %d %s", r.Code, r.Body.String())
	}

	// Owning signed-in account deletes counter -> 204, then GET -> 404!
	if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item?item="+counter.Item.Item.ItemUUID, nil, map[string]string{
		items.UserTokenHeader: "acct-a",
	}); r.Code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting owned counter, got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + counter.OwnerToken,
	}); r.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after deleting counter, got %d", r.Code)
	}

	// Owner link deletes link_collection, plan, and uncertainty_model -> 204, then GET -> 404!
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"link_collection", dash.OwnerToken},
		{"plan", plan.OwnerToken},
		{"uncertainty_model", mod.OwnerToken},
	} {
		if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item", nil, map[string]string{
			"Authorization": "Bearer " + tc.token,
		}); r.Code != http.StatusNoContent {
			t.Fatalf("delete %s: expected 204, got %d %s", tc.name, r.Code, r.Body.String())
		}
		if r := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
			"Authorization": "Bearer " + tc.token,
		}); r.Code != http.StatusNotFound {
			t.Fatalf("read deleted %s: expected 404, got %d", tc.name, r.Code)
		}
	}
}
