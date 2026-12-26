package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/haakco/done-when-app/server/internal/items"
)

func buildSSRProxyHandler(rawUpstream string, logger *slog.Logger) (http.Handler, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(rawUpstream), "/")
	if trimmed == "" {
		return nil, nil
	}
	target, err := url.Parse(trimmed)
	if err != nil || target == nil || target.Host == "" {
		return nil, err
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			if forwardedHost := pr.In.Header.Get("X-Forwarded-Host"); forwardedHost != "" {
				pr.Out.Header.Set("X-Forwarded-Host", forwardedHost)
			} else if pr.In.Host != "" {
				pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
			}
			if forwardedProto := pr.In.Header.Get("X-Forwarded-Proto"); forwardedProto != "" {
				pr.Out.Header.Set("X-Forwarded-Proto", forwardedProto)
			} else {
				pr.Out.Header.Set("X-Forwarded-Proto", "https")
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, proxyErr error) {
			if logger != nil {
				logger.Error("ssr_upstream_error",
					"request_id", items.RequestIDFromContext(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"err", proxyErr,
				)
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(items.ProblemResponse{
				Status: http.StatusBadGateway,
				Code:   "ssr_upstream_unavailable",
				Title:  "SSR upstream unavailable",
				Detail: "The page renderer could not be reached.",
			})
		},
	}
	return proxy, nil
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
