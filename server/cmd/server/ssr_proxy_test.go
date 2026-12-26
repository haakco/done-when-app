package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildRootHandlerWithSSRProxiesDynamicHTMLAndKeepsAPIOnGo(t *testing.T) {
	t.Parallel()

	var seenPath string
	var seenForwardedHost string
	var seenOwnerToken string
	ssrUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenForwardedHost = r.Header.Get("X-Forwarded-Host")
		seenOwnerToken = r.Header.Get("X-Donewhen-Owner-Token")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Robots-Tag", "noindex")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `<!doctype html><html><body><div id="root"><main>SSR Ready</main></div></body></html>`)
	}))
	t.Cleanup(ssrUpstream.Close)

	ssrProxy, err := buildSSRProxyHandler(ssrUpstream.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil || ssrProxy == nil {
		t.Fatalf("buildSSRProxyHandler() = (%v, %v)", ssrProxy, err)
	}

	itemMux := http.NewServeMux()
	itemMux.HandleFunc("GET /api/v1/app/ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":"items"}`)
	})
	hudMux := http.NewServeMux()
	hudMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	hudMux.HandleFunc("GET /api/v1/library", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":"hud"}`)
	})

	handler := buildRootHandlerWithSSR(itemMux, hudMux, ssrProxy, slog.New(slog.NewTextHandler(io.Discard, nil)), noopErrorReporter{})

	// Dynamic SSR route proxies to Node SSR upstream.
	req := httptest.NewRequest(http.MethodGet, "https://done-when.custd.dev/mine", nil)
	req.Header.Set("X-Forwarded-Host", "done-when.custd.dev")
	req.Header.Set("X-Donewhen-Owner-Token", "tok-123")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /mine status = %d, want 200", rec.Code)
	}
	if seenPath != "/mine" || seenForwardedHost != "done-when.custd.dev" || seenOwnerToken != "tok-123" {
		t.Fatalf("unexpected upstream request: path=%q host=%q token=%q", seenPath, seenForwardedHost, seenOwnerToken)
	}
	if rec.Header().Get("X-Robots-Tag") != "noindex" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing SSR headers: robots=%q referrer=%q", rec.Header().Get("X-Robots-Tag"), rec.Header().Get("Referrer-Policy"))
	}
	if !strings.Contains(rec.Body.String(), "<main>SSR Ready</main>") {
		t.Fatalf("body = %q, want rendered SSR markup", rec.Body.String())
	}

	// API and health routes remain on Go handlers.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/healthz", `{"status":"ok"}`},
		{"/api/v1/library", `{"ok":"hud"}`},
		{"/api/v1/app/ping", `{"ok":"items"}`},
	} {
		apiReq := httptest.NewRequest(http.MethodGet, "https://done-when.custd.dev"+tc.path, nil)
		apiRec := httptest.NewRecorder()
		handler.ServeHTTP(apiRec, apiReq)
		if apiRec.Code != http.StatusOK || apiRec.Body.String() != tc.want {
			t.Fatalf("GET %s = (%d, %q), want (200, %q)", tc.path, apiRec.Code, apiRec.Body.String(), tc.want)
		}
	}
}
