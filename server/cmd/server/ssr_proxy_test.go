package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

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

func TestSSRProxyAbortedMidStreamDoesNotLog200(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: 4096\r\n\r\n<!doctype html><html><body>partial")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	t.Cleanup(upstream.Close)

	var logBuf lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ssrProxy, err := buildSSRProxyHandler(upstream.URL, logger)
	if err != nil {
		t.Fatalf("buildSSRProxyHandler: %v", err)
	}
	handler := buildRootHandlerWithSSR(http.NewServeMux(), http.NewServeMux(), ssrProxy, logger, noopErrorReporter{})
	frontend := httptest.NewServer(handler)
	t.Cleanup(frontend.Close)

	resp, err := frontend.Client().Get(frontend.URL + "/meet/share/secret-abort-token-99999999")
	if err == nil {
		_, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr == nil {
			t.Fatal("expected aborted SSR stream to fail client body read, got clean EOF")
		}
	}
	// Close frontend to ensure the server handler goroutine has finished flushing logs.
	frontend.Close()

	logs := logBuf.String()
	if strings.Contains(logs, "secret-abort-token-99999999") {
		t.Fatalf("aborted SSR log leaked share token:\n%s", logs)
	}
	var sawRequestLog bool
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("invalid json log line %q: %v", line, err)
		}
		if entry["msg"] == "http_request" {
			sawRequestLog = true
			if status, _ := entry["status"].(float64); status == http.StatusOK {
				t.Fatalf("aborted SSR response MUST NOT log status 200:\n%s", logs)
			}
			if level, _ := entry["level"].(string); level != "ERROR" {
				t.Fatalf("aborted SSR response must log at ERROR level, got %q:\n%s", level, logs)
			}
		}
	}
	if !sawRequestLog {
		t.Fatalf("expected http_request log entry, got:\n%s", logs)
	}
}

func TestSSRProxyUnreachableAnd5xxReturnCleanHTMLAndRobotsTxt(t *testing.T) {
	t.Parallel()

	// Closed upstream simulates SSR container down.
	closedUpstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closedUpstream.URL
	closedUpstream.Close()

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	ssrProxy, err := buildSSRProxyHandler(closedURL, logger)
	if err != nil {
		t.Fatalf("buildSSRProxyHandler: %v", err)
	}
	handler := buildRootHandlerWithSSR(http.NewServeMux(), http.NewServeMux(), ssrProxy, logger, noopErrorReporter{})

	// HTML route returns clean 503 HTML with Retry-After, never raw JSON 502.
	req := httptest.NewRequest(http.MethodGet, "https://done-when.custd.dev/mine", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /mine when SSR down: status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET /mine when SSR down: Content-Type = %q, want text/html", ct)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("GET /mine when SSR down: missing Retry-After header")
	}
	if !strings.Contains(strings.ToLower(rec.Body.String()), "<!doctype html>") {
		t.Fatalf("GET /mine when SSR down: body is not clean HTML: %q", rec.Body.String())
	}

	// /robots.txt returns clean text/plain robots.txt even when SSR is down.
	robotsReq := httptest.NewRequest(http.MethodGet, "https://done-when.custd.dev/robots.txt", nil)
	robotsRec := httptest.NewRecorder()
	handler.ServeHTTP(robotsRec, robotsReq)
	if robotsRec.Code != http.StatusOK {
		t.Fatalf("GET /robots.txt when SSR down: status = %d, want 200", robotsRec.Code)
	}
	if ct := robotsRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("GET /robots.txt: Content-Type = %q, want text/plain", ct)
	}
	if !strings.Contains(robotsRec.Body.String(), "User-agent:") {
		t.Fatalf("GET /robots.txt body = %q, want robots rules", robotsRec.Body.String())
	}

	// Upstream returning 500/502/503/504 also serves clean HTML fallback instead of raw upstream error.
	for _, code := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		errUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, `{"error":"upstream_bad"}`)
		}))
		proxy5xx, err := buildSSRProxyHandler(errUpstream.URL, logger)
		if err != nil {
			errUpstream.Close()
			t.Fatalf("buildSSRProxyHandler(%d): %v", code, err)
		}
		h5xx := buildRootHandlerWithSSR(http.NewServeMux(), http.NewServeMux(), proxy5xx, logger, noopErrorReporter{})
		r := httptest.NewRequest(http.MethodGet, "https://done-when.custd.dev/", nil)
		w := httptest.NewRecorder()
		h5xx.ServeHTTP(w, r)
		errUpstream.Close()
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("upstream %d: got status %d, want 503", code, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("upstream %d: got Content-Type %q, want text/html", code, ct)
		}
	}
}

func TestSSRProxyHungUpstreamTimesOutQuicklyAndServesHTML(t *testing.T) {
	t.Parallel()

	unblock := make(chan struct{})
	hungUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(unblock)
		hungUpstream.Close()
	})

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	ssrProxy, err := buildSSRProxyHandlerWithOptions(hungUpstream.URL, logger, ssrProxyOptions{
		DialTimeout:           100 * time.Millisecond,
		ResponseHeaderTimeout: 120 * time.Millisecond,
		RequestTimeout:        300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("buildSSRProxyHandlerWithOptions: %v", err)
	}
	handler := buildRootHandlerWithSSR(http.NewServeMux(), http.NewServeMux(), ssrProxy, logger, noopErrorReporter{})

	start := time.Now()
	req := httptest.NewRequest(http.MethodGet, "https://done-when.custd.dev/meet/run-1", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("hung SSR upstream did not time out quickly: elapsed=%v", elapsed)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("hung SSR status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("hung SSR Content-Type = %q, want text/html", ct)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("hung SSR missing Retry-After header")
	}
}

func TestSSRProxySetsFramingProtectionExceptOnModelEmbed(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html>ok</html>")
	}))
	t.Cleanup(upstream.Close)
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for name, upstreamURL := range map[string]string{"rendered": upstream.URL, "fallback": closed.URL} {
		handler, err := buildSSRProxyHandler(upstreamURL, logger)
		if err != nil {
			t.Fatalf("buildSSRProxyHandler: %v", err)
		}
		for reqPath, framed := range map[string]bool{
			"/":                               false,
			"/mine":                           false,
			"/m/token":                        false,
			"/embed/model/token":              true,
			"/embed/model/token/":             true,
			"/embed/model/":                   false,
			"/embed/model/../../mine":         false,
			"/embed/model/%2e%2e/%2e%2e/mine": false,
		} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, reqPath, nil))
			wantFrame, wantCSP := "DENY", "frame-ancestors 'none'"
			if framed {
				wantFrame, wantCSP = "", ""
			}
			if got := rec.Header().Get("X-Frame-Options"); got != wantFrame {
				t.Errorf("%s GET %s X-Frame-Options = %q, want %q", name, reqPath, got, wantFrame)
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
				t.Errorf("%s GET %s Content-Security-Policy = %q, want %q", name, reqPath, got, wantCSP)
			}
		}
	}
}

func TestSSRProxyFinishesSlowDownloadsAndCutsStalledOnes(t *testing.T) {
	t.Parallel()

	const chunks, chunkSize = 8, 1000
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(chunks*chunkSize))
		for i := range chunks {
			if r.URL.Path == "/assets/stalled.js" && i == 1 {
				<-r.Context().Done()
				return
			}
			_, _ = w.Write(bytes.Repeat([]byte("x"), chunkSize))
			_ = http.NewResponseController(w).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	t.Cleanup(upstream.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	proxy, err := buildSSRProxyHandlerWithOptions(upstream.URL, logger, ssrProxyOptions{RequestTimeout: 400 * time.Millisecond})
	if err != nil {
		t.Fatalf("buildSSRProxyHandlerWithOptions: %v", err)
	}
	frontend := httptest.NewUnstartedServer(buildRootHandlerWithSSR(http.NewServeMux(), http.NewServeMux(), proxy, logger, noopErrorReporter{}))
	frontend.Config.WriteTimeout = 400 * time.Millisecond
	frontend.Start()
	t.Cleanup(frontend.Close)

	download := func(reqPath string) (int, error) {
		resp, err := frontend.Client().Get(frontend.URL + reqPath)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		return len(body), err
	}
	if n, err := download("/assets/app.js"); err != nil || n != chunks*chunkSize {
		t.Fatalf("slow download = %d bytes, err %v; want %d complete", n, err, chunks*chunkSize)
	}
	if n, err := download("/assets/stalled.js"); err == nil {
		t.Fatalf("stalled upstream returned %d bytes without an error", n)
	}
}

func TestSSRProxyStripsSSRHostNoIndexOnPublicRoutesOnly(t *testing.T) {
	t.Parallel()

	// Simulates done-when-ssr behind Hosting Varnish returning X-Robots-Tag: noindex
	// for every page served from the internal SSR hostname.
	ssrUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Robots-Tag", "noindex")
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "<html>not found</html>")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<html>ok</html>")
	}))
	t.Cleanup(ssrUpstream.Close)

	ssrProxy, err := buildSSRProxyHandler(ssrUpstream.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("buildSSRProxyHandler: %v", err)
	}
	handler := buildRootHandlerWithSSR(http.NewServeMux(), http.NewServeMux(), ssrProxy, slog.New(slog.NewTextHandler(io.Discard, nil)), noopErrorReporter{})

	for _, tc := range []struct {
		path       string
		wantRobots string
	}{
		{"/", ""},
		{"/examples/plan", ""},
		{"/help/forecasting", ""},
		{"/mine", "noindex"},
		{"/meet", "noindex"},
		{"/meet/share/tok-123", "noindex"},
		{"/missing", "noindex"},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://done-when.custd.dev"+tc.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Robots-Tag"); got != tc.wantRobots {
			t.Errorf("GET %s X-Robots-Tag = %q, want %q", tc.path, got, tc.wantRobots)
		}
	}
}
