package main

import (
	"bytes"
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

	"github.com/haakco/done-when-app/server/internal/config"
	"github.com/haakco/done-when-app/server/internal/items"
)

func TestUnifiedMiddlewareRequestIDLoggingAndPanicRecovery(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var reported atomic.Int32
	var reportedMode atomic.Value

	reporter := errorReportFunc(func(_ context.Context, err any, unhandled bool) {
		reported.Add(1)
		reportedMode.Store(unhandled)
	})

	appMux := http.NewServeMux()
	appMux.HandleFunc("GET /api/v1/app/ok", func(w http.ResponseWriter, r *http.Request) {
		id := items.RequestIDFromContext(r.Context())
		_, _ = w.Write([]byte("app:" + id))
	})
	appMux.HandleFunc("GET /api/v1/app/panic", func(http.ResponseWriter, *http.Request) {
		panic("unexpected-app-panic")
	})
	hudMux := http.NewServeMux()
	hudMux.HandleFunc("GET /api/v1/hud", func(w http.ResponseWriter, r *http.Request) {
		id := items.RequestIDFromContext(r.Context())
		_, _ = w.Write([]byte("hud:" + id))
	})

	handler := buildRootHandler(appMux, hudMux, logger, reporter)

	// 1. Propagates incoming X-Request-Id and echoes it on response for /api/v1/app/*.
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/app/ok", nil)
	req1.Header.Set("X-Request-Id", "req-custom-123")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Request-Id") != "req-custom-123" || rec1.Body.String() != "app:req-custom-123" {
		t.Fatalf("unexpected /api/v1/app/ok response: code=%d hdr=%q body=%q", rec1.Code, rec1.Header().Get("X-Request-Id"), rec1.Body.String())
	}

	// 2. Generates X-Request-Id when absent and wraps /api/v1/* routes too.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/hud", nil)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	genID := rec2.Header().Get("X-Request-Id")
	if rec2.Code != http.StatusOK || genID == "" || rec2.Body.String() != "hud:"+genID {
		t.Fatalf("unexpected /api/v1/hud response: code=%d hdr=%q body=%q", rec2.Code, genID, rec2.Body.String())
	}

	// 3. Recovers panic, returns JSON 500 with X-Request-Id, logs panic, and reports unhandled error.
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/app/panic", nil)
	req3.Header.Set("X-Request-Id", "req-panic-99")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic, got %d %s", rec3.Code, rec3.Body.String())
	}
	if rec3.Header().Get("X-Request-Id") != "req-panic-99" {
		t.Fatalf("expected X-Request-Id echoed on panic 500, got %q", rec3.Header().Get("X-Request-Id"))
	}
	if reported.Load() != 1 || reportedMode.Load() != true {
		t.Fatalf("expected unhandled panic reported once, got count=%d mode=%v", reported.Load(), reportedMode.Load())
	}

	logs := logBuf.String()
	for _, want := range []string{"req-custom-123", genID, "req-panic-99", "http_request", "http_panic"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("expected %q in logs, got:\n%s", want, logs)
		}
	}
}

func TestUnifiedMiddlewareNeverLogsShareTokens(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	appMux := http.NewServeMux()
	hudMux := http.NewServeMux()
	hudMux.HandleFunc("GET /api/v1/share/{token}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hudMux.HandleFunc("POST /api/v1/share/{token}/realtime-grant", func(w http.ResponseWriter, _ *http.Request) {
		panic("boom-on-share-grant")
	})

	ssrUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<!doctype html><html><body>ok</body></html>")
	}))
	t.Cleanup(ssrUpstream.Close)

	ssrProxy, err := buildSSRProxyHandler(ssrUpstream.URL, logger)
	if err != nil {
		t.Fatalf("buildSSRProxyHandler: %v", err)
	}
	handler := buildRootHandlerWithSSR(appMux, hudMux, ssrProxy, logger, noopErrorReporter{})

	secrets := []struct {
		method string
		path   string
		secret string
	}{
		{http.MethodGet, "/api/v1/share/secret-share-tok-111111111111", "secret-share-tok-111111111111"},
		{http.MethodGet, "/api/v1/share/secret-unmatched-222222222222/unknown", "secret-unmatched-222222222222"},
		{http.MethodPost, "/api/v1/share/secret-panic-tok-333333333333/realtime-grant", "secret-panic-tok-333333333333"},
		{http.MethodGet, "/meet/share/secret-meet-tok-444444444444", "secret-meet-tok-444444444444"},
		{http.MethodGet, "/c/secret-counter-tok-555555555555", "secret-counter-tok-555555555555"},
		{http.MethodGet, "/edit/secret-edit-tok-666666666666", "secret-edit-tok-666666666666"},
		{http.MethodGet, "/API/v1/share/secret-case-tok-888888888888", "secret-case-tok-888888888888"},
		{http.MethodGet, "/C/secret-case-tok-999999999999", "secret-case-tok-999999999999"},
	}
	for _, tc := range secrets {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	}

	// Also verify SSR upstream error path does not leak the share token.
	ssrUpstream.Close()
	req := httptest.NewRequest(http.MethodGet, "/meet/share/secret-down-tok-777777777777", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	logs := logBuf.String()
	for _, tc := range secrets {
		if strings.Contains(logs, tc.secret) {
			t.Fatalf("log leaked secret token %q:\n%s", tc.secret, logs)
		}
	}
	if strings.Contains(logs, "secret-down-tok-777777777777") {
		t.Fatalf("SSR error log leaked secret token:\n%s", logs)
	}
	for _, wantRoute := range []string{"/api/v1/share/{token}", "/api/v1/share/:token", "/meet/share/:token", "/c/:token", "/edit/:token"} {
		if !strings.Contains(logs, wantRoute) {
			t.Fatalf("expected sanitized route %q in logs:\n%s", wantRoute, logs)
		}
	}
}

func TestBuildErrorReporter_SendsEnvelopeAndFailsClosedWhenUnset(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	// Unconfigured -> noop, never errors.
	noop, closeNoop := buildErrorReporter(config.Config{}, logger)
	noop.Report(context.Background(), errors.New("ignored"), false)
	closeNoop()

	// Configured -> sends envelope to Custd error capture endpoint non-blockingly.
	gotEnvelope := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case gotEnvelope <- r.URL.Path + "\n" + string(body):
		default:
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	cfg := config.Config{
		ErrorCaptureBaseURL:     srv.URL,
		ErrorCaptureWriteKey:    "site_pk_0123456789abcdefghijklmnopqrstuvwxyz",
		ErrorCaptureEnvironment: "test",
		ErrorCaptureRelease:     "test-1",
	}
	rep, closeRep := buildErrorReporter(cfg, logger)
	rep.Report(context.Background(), errors.New("db exploded"), true)
	closeRep()

	select {
	case env := <-gotEnvelope:
		if !strings.Contains(env, "/api/v1/errors/api/1/envelope/") {
			t.Fatalf("unexpected error capture envelope: %s", env)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected error capture envelope to be delivered")
	}
}

func TestModelCalcAdapterRespectsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	quantities := json.RawMessage(`[{"name":"a","kind":"input","input":{"shape":"fixed","value":1}}]`)
	_, err := (modelCalcAdapter{}).RunModel(ctx, items.ModelCalcInput{
		ModelUUID:   "019a0000-0000-7000-8000-000000000002",
		Seed:        1,
		SampleCount: 100,
		Quantities:  quantities,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
