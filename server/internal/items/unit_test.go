package items

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEstimateStaleRuleEvaluationUnit(t *testing.T) {
	staleDays := 7
	ageBelow := 6
	ageAt := 7
	ageAbove := 12

	if met, ok := evaluateOneRule(AlertRuleEstimateStale, nil, nil, &staleDays, AlertEvent{}); ok || met {
		t.Fatalf("expected unevaluated when EstimateAgeDays is nil, got met=%v ok=%v", met, ok)
	}
	if met, ok := evaluateOneRule(AlertRuleEstimateStale, nil, nil, &staleDays, AlertEvent{EstimateAgeDays: &ageBelow}); !ok || met {
		t.Fatalf("expected not stale at 6d (<7d), got met=%v ok=%v", met, ok)
	}
	if met, ok := evaluateOneRule(AlertRuleEstimateStale, nil, nil, &staleDays, AlertEvent{EstimateAgeDays: &ageAt}); !ok || !met {
		t.Fatalf("expected stale at 7d (==7d), got met=%v ok=%v", met, ok)
	}
	if met, ok := evaluateOneRule(AlertRuleEstimateStale, nil, nil, &staleDays, AlertEvent{EstimateAgeDays: &ageAbove}); !ok || !met {
		t.Fatalf("expected stale at 12d (>7d), got met=%v ok=%v", met, ok)
	}
}

func TestHTTPAlertDispatcherUnit(t *testing.T) {
	var webhookHits atomic.Int32
	var slackText atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/webhook":
			webhookHits.Add(1)
			if !strings.HasPrefix(r.Header.Get("X-DoneWhen-Signature"), "sha256=") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/slack":
			var body struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			slackText.Store(body.Text)
			w.WriteHeader(http.StatusOK)
		case "/fail":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	noEmail := NewHTTPAlertDispatcherForTest(srv.Client(), nil, logger)
	if !noEmail.ChannelEnabled(AlertChannelWebhook) || !noEmail.ChannelEnabled(AlertChannelSlack) {
		t.Fatal("expected webhook and slack channels enabled")
	}
	if noEmail.ChannelEnabled(AlertChannelEmail) {
		t.Fatal("expected email channel disabled when no emailSender configured")
	}

	// Unconfigured email fails closed cleanly.
	emailRes := noEmail.Dispatch(context.Background(), AlertDeliveryJob{
		DeliveryUUID:   "d-1",
		Channel:        AlertChannelEmail,
		RecipientEmail: "a@example.com",
	})
	if emailRes.Err == nil || emailRes.ErrorClass != "channel_unconfigured" {
		t.Fatalf("expected channel_unconfigured error, got %+v", emailRes)
	}

	// Webhook dispatch succeeds with HMAC signature.
	whRes := noEmail.Dispatch(context.Background(), AlertDeliveryJob{
		DeliveryUUID:  "d-2",
		ItemUUID:      "i-1",
		RuleUUID:      "r-1",
		RuleType:      AlertRuleEstimateStale,
		Crossing:      1,
		Channel:       AlertChannelWebhook,
		Endpoint:      srv.URL + "/webhook",
		SigningSecret: "top-secret",
		OccurredAt:    time.Now().UTC(),
	})
	if whRes.Err != nil || whRes.StatusCode != http.StatusOK || webhookHits.Load() != 1 {
		t.Fatalf("expected webhook 200, got %+v hits=%d", whRes, webhookHits.Load())
	}

	// Slack dispatch succeeds.
	slRes := noEmail.Dispatch(context.Background(), AlertDeliveryJob{
		DeliveryUUID: "d-3",
		ItemUUID:     "i-1",
		RuleType:     AlertRuleTargetReached,
		Crossing:     2,
		Channel:      AlertChannelSlack,
		Endpoint:     srv.URL + "/slack",
		OccurredAt:   time.Now().UTC(),
	})
	if slRes.Err != nil || !strings.Contains(slackText.Load().(string), AlertRuleTargetReached) {
		t.Fatalf("expected slack text payload, got %+v text=%v", slRes, slackText.Load())
	}

	// Failed webhook returns non-nil error and status class.
	failRes := noEmail.Dispatch(context.Background(), AlertDeliveryJob{
		DeliveryUUID: "d-4",
		Channel:      AlertChannelWebhook,
		Endpoint:     srv.URL + "/fail",
		OccurredAt:   time.Now().UTC(),
	})
	if failRes.Err == nil || failRes.StatusCode != http.StatusInternalServerError || failRes.ErrorClass != "http_500" {
		t.Fatalf("expected http_500 failure, got %+v", failRes)
	}

	// Configured email sender works when provided.
	var emailSent atomic.Int32
	withEmail := NewHTTPAlertDispatcherForTest(srv.Client(), func(_ context.Context, _ AlertDeliveryJob) error {
		emailSent.Add(1)
		return nil
	}, logger)
	if !withEmail.ChannelEnabled(AlertChannelEmail) {
		t.Fatal("expected email channel enabled when sender provided")
	}
	okEmail := withEmail.Dispatch(context.Background(), AlertDeliveryJob{
		DeliveryUUID:   "d-5",
		Channel:        AlertChannelEmail,
		RecipientEmail: "a@example.com",
	})
	if okEmail.Err != nil || emailSent.Load() != 1 {
		t.Fatalf("expected email dispatch success, got %+v sent=%d", okEmail, emailSent.Load())
	}
}

func TestModelCalcLimiterUnit(t *testing.T) {
	lim := newModelCalcLimiter(3, 2)
	rel1, ok := lim.tryAcquire("link:1")
	if !ok {
		t.Fatal("first acquire should succeed")
	}
	rel2, ok := lim.tryAcquire("link:1")
	if !ok {
		t.Fatal("second acquire on link:1 should succeed (max=2)")
	}
	if _, ok := lim.tryAcquire("link:1"); ok {
		t.Fatal("third acquire on link:1 should fail (per-key max=2)")
	}
	rel3, ok := lim.tryAcquire("link:2")
	if !ok {
		t.Fatal("acquire on link:2 should succeed (global=3/3)")
	}
	if _, ok := lim.tryAcquire("link:3"); ok {
		t.Fatal("acquire on link:3 should fail (global saturated)")
	}
	rel1()
	rel2()
	rel3()
	if rel4, ok := lim.tryAcquire("link:3"); !ok {
		t.Fatal("acquire after release should succeed")
	} else {
		rel4()
	}
}

func TestBoundaryValidatorsUnit(t *testing.T) {
	// Cyclic model quantities rejected with 400.
	_, err := validateModelQuantitiesJSON(json.RawMessage(`[
		{"name":"a","kind":"formula","formula":"b + 1"},
		{"name":"b","kind":"formula","formula":"a + 1"}
	]`))
	var prob *ProblemError
	if !errors.As(err, &prob) || prob.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 ProblemError for cyclic model, got %v", err)
	}

	// Cyclic plan graph rejected with 400.
	u1 := "019a0000-0000-7000-8000-000000000001"
	u2 := "019a0000-0000-7000-8000-000000000002"
	err = validatePlanUpdateGraph([]PlanUpdatePartRequest{
		{ItemUUID: u1, Required: true, Prerequisites: []string{u2}},
		{ItemUUID: u2, Required: true, Prerequisites: []string{u1}},
	})
	if !errors.As(err, &prob) || prob.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 ProblemError for cyclic plan, got %v", err)
	}

	// Invalid measurement cursor rejected with 400.
	if _, _, err := parseMeasurementCursor("not-a-cursor"); !errors.As(err, &prob) || prob.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 ProblemError for invalid cursor, got %v", err)
	}
}
