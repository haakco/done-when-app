package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	custd "github.com/haakco/custd-sdk-go/v3"

	"github.com/haakco/done-when-app/server/internal/config"
	"github.com/haakco/done-when-app/server/internal/items"
)

const (
	requestIDHeader         = "X-Request-Id"
	maxRequestIDLen         = 128
	errorReportCloseTimeout = 3 * time.Second
	notificationSendTimeout = 5 * time.Second
	notificationSendScope   = "apps.notifications.send"
)

var custdULIDPattern = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)

type errorReporter interface {
	Report(ctx context.Context, err any, unhandled bool)
}

type errorReportFunc func(ctx context.Context, err any, unhandled bool)

func (f errorReportFunc) Report(ctx context.Context, err any, unhandled bool) {
	f(ctx, err, unhandled)
}

type noopErrorReporter struct{}

func (noopErrorReporter) Report(context.Context, any, bool) {}

type custdErrorReporterAdapter struct {
	reporter *custd.ErrorReporter
}

func (a custdErrorReporterAdapter) Report(ctx context.Context, err any, unhandled bool) {
	if a.reporter == nil || err == nil {
		return
	}
	mode := custd.ErrorCaptureHandled
	if unhandled {
		mode = custd.ErrorCaptureUnhandled
	}
	req := custd.CaptureExceptionRequest{
		Error: err,
		Mode:  mode,
	}
	if reqID := items.RequestIDFromContext(ctx); custdULIDPattern.MatchString(reqID) {
		req.CorrelationID = reqID
	}
	a.reporter.Report(ctx, req)
}

func buildErrorReporter(cfg config.Config, logger *slog.Logger) (errorReporter, func()) {
	if !cfg.ErrorCaptureEnabled() {
		return noopErrorReporter{}, func() {}
	}
	rep, err := custd.NewErrorReporter(custd.ErrorCaptureConfig{
		BaseURL:             cfg.ErrorCaptureBaseURL,
		WriteKey:            cfg.ErrorCaptureWriteKey,
		Environment:         cfg.ErrorCaptureEnvironment,
		Release:             cfg.ErrorCaptureRelease,
		IncludeErrorMessage: true,
	})
	if err != nil {
		logger.Warn("custd_error_capture_disabled", "reason", "invalid_configuration", "err", err)
		return noopErrorReporter{}, func() {}
	}
	logger.Info("custd_error_capture_enabled", "environment", cfg.ErrorCaptureEnvironment)
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), errorReportCloseTimeout)
		defer cancel()
		if err := rep.Close(ctx); err != nil {
			logger.Warn("custd_error_capture_close_failed", "err", err)
		}
	}
	return custdErrorReporterAdapter{reporter: rep}, cleanup
}

func buildAlertDispatcher(cfg config.Config, logger *slog.Logger) (items.AlertDispatcher, func()) {
	var emailSender items.EmailAlertSender
	cleanup := func() {}

	if cfg.NotificationsEnabled() {
		client := buildNotificationsClient(cfg)
		if client != nil {
			appSlug := cfg.RealtimeAppSlug
			templateKey := cfg.NotificationTemplateKey
			emailSender = func(ctx context.Context, job items.AlertDeliveryJob) error {
				sendCtx, cancel := context.WithTimeout(ctx, notificationSendTimeout)
				defer cancel()
				_, err := client.AppNotifications.SendAppNotification(sendCtx, appSlug, custd.SendAppNotificationRequest{
					TemplateKey:    templateKey,
					RecipientEmail: job.RecipientEmail,
					SourceKey:      "done-when-alert:" + job.DeliveryUUID,
					Variables: map[string]any{
						"itemUuid":   job.ItemUUID,
						"ruleUuid":   job.RuleUUID,
						"ruleType":   job.RuleType,
						"crossing":   job.Crossing,
						"occurredAt": job.OccurredAt.UTC().Format(time.RFC3339),
					},
				})
				return err
			}
			cleanup = func() {
				ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
				defer cancel()
				if err := client.Close(ctx); err != nil {
					logger.Warn("notifications_client_close_failed", "err", err)
				}
			}
			logger.Info("alert_email_notifications_enabled", "app_slug", appSlug, "template_key", templateKey)
		}
	}
	return items.NewHTTPAlertDispatcher(&http.Client{Timeout: 5 * time.Second}, emailSender, logger), cleanup
}

func buildNotificationsClient(cfg config.Config) *custd.CustdClient {
	if cfg.RealtimeClientCredsConfigured() {
		return custd.NewClient(&custd.ClientConfig{
			BaseURL:       cfg.RealtimeAPIURL,
			ClientID:      cfg.RealtimeClientID,
			ClientSecret:  cfg.RealtimeClientSecret,
			TokenURL:      cfg.RealtimeTokenURL,
			Audience:      cfg.RealtimeAPIAudience,
			Scopes:        []string{notificationSendScope},
			FlushInterval: time.Hour,
		})
	}
	token := cfg.NotificationToken
	if token == "" {
		token = cfg.RealtimeToken
	}
	if token == "" {
		return nil
	}
	return custd.NewClient(&custd.ClientConfig{
		BaseURL:       cfg.RealtimeAPIURL,
		APIKey:        token,
		FlushInterval: time.Hour,
	})
}

func buildRootHandler(itemHandler, hudHandler http.Handler, logger *slog.Logger, reporter errorReporter) http.Handler {
	return buildRootHandlerWithSSR(itemHandler, hudHandler, nil, logger, reporter)
}

func buildRootHandlerWithSSR(itemHandler, hudHandler, ssrHandler http.Handler, logger *slog.Logger, reporter errorReporter) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	if reporter == nil {
		reporter = noopErrorReporter{}
	}
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/app/") {
			itemHandler.ServeHTTP(w, r)
			return
		}
		if ssrHandler != nil && isSSRProxyPath(r.Method, r.URL.Path) {
			ssrHandler.ServeHTTP(w, r)
			return
		}
		hudHandler.ServeHTTP(w, r)
	})
	return withUnifiedRequestMiddleware(dispatch, logger, reporter)
}

type requestAbortStateKey struct{}

type requestAbortState struct {
	aborted atomic.Bool
}

func markRequestAborted(ctx context.Context) {
	if state, ok := ctx.Value(requestAbortStateKey{}).(*requestAbortState); ok && state != nil {
		state.aborted.Store(true)
	}
}

func isRequestAborted(ctx context.Context) bool {
	if state, ok := ctx.Value(requestAbortStateKey{}).(*requestAbortState); ok && state != nil {
		return state.aborted.Load()
	}
	return false
}

var sensitivePathPrefixes = []string{
	"/api/v1/share/",
	"/meet/share/",
	"/embed/model/",
	"/plan/",
	"/edit/",
	"/c/",
	"/p/",
	"/m/",
	"/d/",
}

func sanitizeRouteForLog(r *http.Request) string {
	if r == nil {
		return ""
	}
	if r.Pattern != "" {
		return r.Pattern
	}
	if r.URL == nil {
		return ""
	}
	return sanitizePathForLog(r.URL.Path)
}

func sanitizePathForLog(rawPath string) string {
	if rawPath == "" {
		return "/"
	}
	cleaned := path.Clean("/" + rawPath)
	for _, prefix := range sensitivePathPrefixes {
		// Match any letter case: a mistyped link is not routed, but it still carries a working token.
		if len(cleaned) < len(prefix) || !strings.EqualFold(cleaned[:len(prefix)], prefix) {
			continue
		}
		rest := cleaned[len(prefix):]
		if rest == "" {
			return prefix
		}
		if _, after, found := strings.Cut(rest, "/"); found {
			return prefix + ":token/" + after
		}
		return prefix + ":token"
	}
	return cleaned
}

func withUnifiedRequestMiddleware(next http.Handler, logger *slog.Logger, reporter errorReporter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := resolveRequestID(r.Header.Get(requestIDHeader))
		w.Header().Set(requestIDHeader, reqID)
		abortState := &requestAbortState{}
		ctx := items.WithRequestID(r.Context(), reqID)
		ctx = context.WithValue(ctx, requestAbortStateKey{}, abortState)
		r = r.WithContext(ctx)

		start := time.Now().UTC()
		rec := &responseStatusRecorder{ResponseWriter: w, status: http.StatusOK}

		defer func() {
			route := sanitizeRouteForLog(r)
			if panicVal := recover(); panicVal != nil {
				if panicVal == http.ErrAbortHandler {
					abortState.aborted.Store(true)
					logger.Error("http_request",
						"request_id", reqID,
						"method", r.Method,
						"route", route,
						"status", http.StatusBadGateway,
						"aborted", true,
						"duration_ms", time.Since(start).Milliseconds(),
					)
					panic(http.ErrAbortHandler)
				}
				logger.Error("http_panic",
					"request_id", reqID,
					"method", r.Method,
					"route", route,
					"panic", fmt.Sprint(panicVal),
				)
				reporter.Report(r.Context(), panicVal, true)
				if !rec.wroteHeader {
					rec.Header().Set("Content-Type", "application/json; charset=utf-8")
					rec.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(rec).Encode(items.ProblemResponse{
						Status: http.StatusInternalServerError,
						Code:   "internal_error",
						Title:  "Internal error",
						Detail: "An unexpected error occurred.",
					})
				} else {
					rec.status = http.StatusInternalServerError
				}
			}
			if abortState.aborted.Load() {
				logger.Error("http_request",
					"request_id", reqID,
					"method", r.Method,
					"route", route,
					"status", http.StatusBadGateway,
					"aborted", true,
					"duration_ms", time.Since(start).Milliseconds(),
				)
				return
			}
			level := slog.LevelInfo
			if rec.status >= http.StatusInternalServerError {
				level = slog.LevelError
			}
			logger.Log(r.Context(), level, "http_request",
				"request_id", reqID,
				"method", r.Method,
				"route", route,
				"status", rec.status,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		}()

		next.ServeHTTP(rec, r)
	})
}

func resolveRequestID(incoming string) string {
	trimmed := strings.TrimSpace(incoming)
	if trimmed == "" || len(trimmed) > maxRequestIDLen {
		return uuid.NewString()
	}
	for i := range len(trimmed) {
		c := trimmed[i]
		if c < 0x21 || c > 0x7e {
			return uuid.NewString()
		}
	}
	return trimmed
}

type responseStatusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *responseStatusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *responseStatusRecorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status = code
		r.wroteHeader = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseStatusRecorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.wroteHeader = true
	}
	return r.ResponseWriter.Write(b)
}

// suppressInnerHTTPRequestLogHandler avoids duplicate http_request info logs from internal/api
// while forwarding all error/warning logs unchanged.
type suppressInnerHTTPRequestLogHandler struct {
	next slog.Handler
}

func (h suppressInnerHTTPRequestLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h suppressInnerHTTPRequestLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level == slog.LevelInfo && r.Message == "http_request" {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h suppressInnerHTTPRequestLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return suppressInnerHTTPRequestLogHandler{next: h.next.WithAttrs(attrs)}
}

func (h suppressInnerHTTPRequestLogHandler) WithGroup(name string) slog.Handler {
	return suppressInnerHTTPRequestLogHandler{next: h.next.WithGroup(name)}
}
