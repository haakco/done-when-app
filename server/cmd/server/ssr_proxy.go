package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/haakco/done-when-app/server/internal/items"
)

const (
	defaultSSRDialTimeout           = 2 * time.Second
	defaultSSRResponseHeaderTimeout = 4 * time.Second
	defaultSSRRequestTimeout        = 10 * time.Second
	defaultSSRRetryAfterSeconds     = "5"
)

const fallbackRobotsTxt = "User-agent: *\nAllow: /\n"

const fallbackUnavailableHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <meta http-equiv="refresh" content="5" />
  <title>Done When — Temporarily Unavailable</title>
  <style>
    body { font-family: system-ui, -apple-system, sans-serif; margin: 0; padding: 2rem; color: #1f2937; background: #f9fafb; }
    main { max-width: 32rem; margin: 12vh auto 0; background: #fff; border: 1px solid #e5e7eb; border-radius: 12px; padding: 2rem; }
    h1 { margin: 0 0 0.75rem; font-size: 1.35rem; }
    p { margin: 0 0 1.25rem; line-height: 1.5; color: #4b5563; }
    button { font: inherit; padding: 0.6rem 1.1rem; border-radius: 8px; border: 1px solid #111827; background: #111827; color: #fff; cursor: pointer; }
  </style>
</head>
<body>
  <main>
    <h1>Done When is momentarily unavailable</h1>
    <p>The page renderer is restarting or temporarily unreachable. Your saved data is safe, and this page will retry automatically in a few seconds.</p>
    <button type="button" onclick="window.location.reload()">Try again</button>
  </main>
</body>
</html>
`

type ssrProxyOptions struct {
	DialTimeout           time.Duration
	ResponseHeaderTimeout time.Duration
	RequestTimeout        time.Duration
	StaticFallbackDir     string
}

func (o ssrProxyOptions) withDefaults() ssrProxyOptions {
	if o.DialTimeout <= 0 {
		o.DialTimeout = defaultSSRDialTimeout
	}
	if o.ResponseHeaderTimeout <= 0 {
		o.ResponseHeaderTimeout = defaultSSRResponseHeaderTimeout
	}
	if o.RequestTimeout <= 0 {
		o.RequestTimeout = defaultSSRRequestTimeout
	}
	o.StaticFallbackDir = strings.TrimSpace(o.StaticFallbackDir)
	return o
}

func buildSSRProxyHandler(rawUpstream string, logger *slog.Logger) (http.Handler, error) {
	return buildSSRProxyHandlerWithOptions(rawUpstream, logger, ssrProxyOptions{})
}

func buildSSRProxyHandlerWithOptions(rawUpstream string, logger *slog.Logger, rawOpts ssrProxyOptions) (http.Handler, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(rawUpstream), "/")
	if trimmed == "" {
		return nil, nil
	}
	target, err := url.Parse(trimmed)
	if err != nil || target == nil || target.Host == "" {
		return nil, err
	}
	opts := rawOpts.withDefaults()
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   opts.DialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   opts.DialTimeout,
		ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}

	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			publicHost := pr.In.Header.Get("X-Forwarded-Host")
			if publicHost == "" {
				publicHost = pr.In.Host
			}
			if publicHost != "" {
				pr.Out.Header.Set("X-Forwarded-Host", publicHost)
				pr.Out.Header.Set("X-DoneWhen-Public-Host", publicHost)
			}
			if forwardedProto := pr.In.Header.Get("X-Forwarded-Proto"); forwardedProto != "" {
				pr.Out.Header.Set("X-Forwarded-Proto", forwardedProto)
			} else {
				pr.Out.Header.Set("X-Forwarded-Proto", "https")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if isSSRFallbackStatus(resp.StatusCode) {
				return fmt.Errorf("ssr upstream returned status %d", resp.StatusCode)
			}
			// done-when-ssr marks responses noindex on its internal hostname (and Varnish
			// caches that response across hosts); strip noindex on indexable 200 public
			// routes when served from the canonical done-when server.
			if resp.StatusCode == http.StatusOK && resp.Request != nil && !isFallbackNoIndexPath(resp.Request.URL.Path) {
				resp.Header.Del("X-Robots-Tag")
			}
			if resp.Body != nil && resp.Request != nil {
				reqCtx := resp.Request.Context()
				resp.Body = &abortTrackingReadCloser{
					ReadCloser: resp.Body,
					onError: func() {
						markRequestAborted(reqCtx)
					},
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, proxyErr error) {
			if logger != nil {
				logger.Error("ssr_upstream_error",
					"request_id", items.RequestIDFromContext(r.Context()),
					"method", r.Method,
					"route", sanitizeRouteForLog(r),
					"err", proxyErr,
				)
			}
			writeSSRFallbackResponse(w, r, opts.StaticFallbackDir)
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCtx, cancel := context.WithTimeout(r.Context(), opts.RequestTimeout)
		defer cancel()
		proxy.ServeHTTP(w, r.WithContext(reqCtx))
	}), nil
}

type abortTrackingReadCloser struct {
	io.ReadCloser
	onError func()
}

func (a *abortTrackingReadCloser) Read(p []byte) (int, error) {
	n, err := a.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		if a.onError != nil {
			a.onError()
		}
	}
	return n, err
}

func isSSRFallbackStatus(code int) bool {
	return code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

func writeSSRFallbackResponse(w http.ResponseWriter, r *http.Request, staticDir string) {
	applyFallbackSecurityHeaders(w.Header(), r.URL.Path)

	if r.URL.Path == "/robots.txt" {
		body := readStaticFallbackRobots(staticDir)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}

	if shell, ok := readStaticFallbackHTML(staticDir); ok {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(shell)
		}
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", defaultSSRRetryAfterSeconds)
	w.WriteHeader(http.StatusServiceUnavailable)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, fallbackUnavailableHTML)
	}
}

func readStaticFallbackHTML(staticDir string) ([]byte, bool) {
	var candidates []string
	if staticDir != "" {
		candidates = []string{
			filepath.Join(staticDir, "client", "index.html"),
			filepath.Join(staticDir, "app.html"),
			filepath.Join(staticDir, "index.html"),
		}
	} else {
		candidates = []string{
			filepath.Join("dist", "client", "index.html"),
		}
	}
	for _, candidate := range candidates {
		data, err := os.ReadFile(candidate)
		if err == nil && len(data) > 0 {
			return data, true
		}
	}
	return nil, false
}

func readStaticFallbackRobots(staticDir string) []byte {
	if staticDir != "" {
		for _, candidate := range []string{
			filepath.Join(staticDir, "robots.txt"),
			filepath.Join(staticDir, "client", "robots.txt"),
		} {
			if data, err := os.ReadFile(candidate); err == nil && len(data) > 0 {
				return data
			}
		}
	}
	return []byte(fallbackRobotsTxt)
}

func applyFallbackSecurityHeaders(h http.Header, reqPath string) {
	h.Set("X-Content-Type-Options", "nosniff")
	if !strings.HasPrefix(reqPath, "/embed/model/") {
		h.Set("X-Frame-Options", "DENY")
	}
	if isFallbackNoIndexPath(reqPath) {
		h.Set("X-Robots-Tag", "noindex")
	}
	if isFallbackNoReferrerPath(reqPath) {
		h.Set("Referrer-Policy", "no-referrer")
	}
}

func isFallbackNoIndexPath(reqPath string) bool {
	switch reqPath {
	case "/mine", "/meet", "/api", "/auth/callback":
		return true
	}
	for _, prefix := range []string{"/mine/", "/meet/", "/edit/", "/new/", "/api/", "/embed/model/"} {
		if strings.HasPrefix(reqPath, prefix) {
			return true
		}
	}
	return false
}

func isFallbackNoReferrerPath(reqPath string) bool {
	for _, prefix := range []string{"/c/", "/p/", "/m/", "/d/", "/plan/", "/meet/share/", "/edit/", "/embed/model/"} {
		if strings.HasPrefix(reqPath, prefix) {
			return true
		}
	}
	return false
}

func isSSRProxyPath(method, reqPath string) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	if reqPath == "/healthz" || reqPath == "/readyz" {
		return false
	}
	if reqPath == "/api/v1" || strings.HasPrefix(reqPath, "/api/v1/") {
		return false
	}
	return true
}
