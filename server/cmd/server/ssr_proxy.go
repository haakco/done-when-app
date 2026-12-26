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
	"path"
	"strings"
	"time"

	"github.com/haakco/done-when-app/server/internal/items"
)

const (
	defaultSSRDialTimeout           = 2 * time.Second
	defaultSSRResponseHeaderTimeout = 4 * time.Second
	defaultSSRRequestTimeout        = 10 * time.Second
	defaultSSRClientWriteTimeout    = 30 * time.Second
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
	// RequestTimeout bounds the wait for response headers, and then each wait for more body. It does
	// not bound the whole transfer, so a slow connection can still finish a large asset.
	RequestTimeout time.Duration
	// ClientWriteTimeout bounds each write to the visitor in place of the server-wide WriteTimeout.
	ClientWriteTimeout time.Duration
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
	if o.ClientWriteTimeout <= 0 {
		o.ClientWriteTimeout = defaultSSRClientWriteTimeout
	}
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
			if resp.Request != nil && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
				applyFramingProtection(resp.Header, resp.Request.URL.Path)
			}
			if resp.Body != nil && resp.Request != nil {
				reqCtx := resp.Request.Context()
				stall, _ := reqCtx.Value(ssrStallTimerKey{}).(*time.Timer)
				if stall != nil {
					stall.Stop()
				}
				resp.Body = &abortTrackingReadCloser{
					ReadCloser: resp.Body,
					stall:      stall,
					maxWait:    opts.RequestTimeout,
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
			writeSSRFallbackResponse(w, r)
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCtx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stall := time.AfterFunc(opts.RequestTimeout, cancel)
		defer stall.Stop()
		reqCtx = context.WithValue(reqCtx, ssrStallTimerKey{}, stall)
		proxy.ServeHTTP(&progressWriter{ResponseWriter: w, timeout: opts.ClientWriteTimeout}, r.WithContext(reqCtx))
	}), nil
}

// ssrStallTimerKey carries the timer that cancels a proxied request when the upstream stops answering.
type ssrStallTimerKey struct{}

// progressWriter renews the write deadline before every write, so a download lasts as long as the
// visitor keeps reading it.
type progressWriter struct {
	http.ResponseWriter
	timeout time.Duration
}

func (p *progressWriter) Unwrap() http.ResponseWriter {
	return p.ResponseWriter
}

func (p *progressWriter) Write(b []byte) (int, error) {
	err := http.NewResponseController(p.ResponseWriter).SetWriteDeadline(time.Now().Add(p.timeout))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, fmt.Errorf("extend write deadline: %w", err)
	}
	return p.ResponseWriter.Write(b)
}

type abortTrackingReadCloser struct {
	io.ReadCloser
	onError func()
	stall   *time.Timer
	maxWait time.Duration
}

func (a *abortTrackingReadCloser) Read(p []byte) (int, error) {
	if a.stall != nil {
		a.stall.Reset(a.maxWait)
		defer a.stall.Stop()
	}
	n, err := a.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		if a.onError != nil {
			a.onError()
		}
	}
	return n, err
}

func isSSRFallbackStatus(code int) bool {
	return code == http.StatusInternalServerError ||
		code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

func writeSSRFallbackResponse(w http.ResponseWriter, r *http.Request) {
	applyFallbackSecurityHeaders(w.Header(), r.URL.Path)

	if r.URL.Path == "/robots.txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, fallbackRobotsTxt)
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

func applyFallbackSecurityHeaders(h http.Header, reqPath string) {
	h.Set("X-Content-Type-Options", "nosniff")
	applyFramingProtection(h, reqPath)
	if isFallbackNoIndexPath(reqPath) {
		h.Set("X-Robots-Tag", "noindex")
	}
	if isFallbackNoReferrerPath(reqPath) {
		h.Set("Referrer-Policy", "no-referrer")
	}
}

// applyFramingProtection stops other sites from showing a page in a frame, except the model embed.
func applyFramingProtection(h http.Header, reqPath string) {
	if isEmbeddablePath(reqPath) {
		return
	}
	h.Set("X-Frame-Options", "DENY")
	h.Add("Content-Security-Policy", "frame-ancestors 'none'")
}

// isEmbeddablePath matches only /embed/model/<token>. The path is cleaned first because the renderer
// resolves dot segments, so /embed/model/../../mine is really /mine.
func isEmbeddablePath(reqPath string) bool {
	token, ok := strings.CutPrefix(path.Clean(reqPath), "/embed/model/")
	return ok && !strings.ContainsAny(token, `/\`)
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
