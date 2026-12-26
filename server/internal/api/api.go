package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
)

const maxJSONBodyBytes = 2 << 20

// Pinger reports database readiness for /readyz.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Server serves the Done When Meeting HUD HTTP API.
type Server struct {
	svc    *service.Service
	auth   *auth.Middleware
	pinger Pinger
	logger *slog.Logger
}

// NewServer constructs a Server instance.
func NewServer(svc *service.Service, authMW *auth.Middleware, pinger Pinger, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{svc: svc, auth: authMW, pinger: pinger, logger: logger}
}

// Handler returns the configured HTTP router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)

	mux.HandleFunc("POST /api/v1/owner-links", s.handleMintOwnerLink)
	mux.HandleFunc("POST /api/v1/owner-links/claim", s.auth.RequireAccount(s.handleClaimOwnerLink))

	mux.HandleFunc("GET /api/v1/library", s.auth.RequireOwner(s.handleGetLibrary))

	mux.HandleFunc("GET /api/v1/meeting-types", s.auth.RequireOwner(s.handleListMeetingTypes))
	mux.HandleFunc("POST /api/v1/meeting-types/import", s.auth.RequireOwner(s.handleImportMeetingTypes))
	mux.HandleFunc("GET /api/v1/meeting-types/{id}", s.auth.RequireOwner(s.handleGetMeetingType))
	mux.HandleFunc("PUT /api/v1/meeting-types/{id}", s.auth.RequireOwner(s.handleSaveMeetingType))
	mux.HandleFunc("DELETE /api/v1/meeting-types/{id}", s.auth.RequireOwner(s.handleDeleteMeetingType))
	mux.HandleFunc("GET /api/v1/meeting-types/{id}/export", s.auth.RequireOwner(s.handleExportMeetingType))

	mux.HandleFunc("POST /api/v1/meeting-runs", s.auth.RequireOwner(s.handleCreateRun))
	mux.HandleFunc("GET /api/v1/meeting-runs/{id}", s.auth.RequireOwner(s.handleGetRun))
	mux.HandleFunc("PATCH /api/v1/meeting-runs/{id}/bounds", s.auth.RequireOwner(s.handleUpdateBounds))
	mux.HandleFunc("POST /api/v1/meeting-runs/{id}/events", s.auth.RequireOwner(s.handleAppendEvents))
	mux.HandleFunc("PUT /api/v1/meeting-runs/{id}/notes/{noteId}", s.auth.RequireOwner(s.handleUpsertNote))
	mux.HandleFunc("PUT /api/v1/meeting-runs/{id}/roll-call", s.auth.RequireOwner(s.handleUpsertRollCall))
	mux.HandleFunc("PUT /api/v1/meeting-runs/{id}/ratings", s.auth.RequireOwner(s.handleUpdateRatings))
	mux.HandleFunc("POST /api/v1/meeting-runs/{id}/finish", s.auth.RequireOwner(s.handleFinishRun))
	mux.HandleFunc("POST /api/v1/meeting-runs/{id}/share-link", s.auth.RequireOwner(s.handleCreateShareLink))
	mux.HandleFunc("POST /api/v1/meeting-runs/{id}/share-link/rotate", s.auth.RequireOwner(s.handleRotateShareLink))
	mux.HandleFunc("POST /api/v1/meeting-runs/{id}/realtime-grant", s.auth.RequireOwner(s.handleCreateRunRealtimeGrant))
	mux.HandleFunc("DELETE /api/v1/meeting-runs/{id}", s.auth.RequireOwner(s.handleDeleteRun))

	mux.HandleFunc("GET /api/v1/share/{token}", s.handleGetSharedRun)
	mux.HandleFunc("POST /api/v1/share/{token}/realtime-grant", s.handleCreateSharedRunRealtimeGrant)
	return s.withRequestLog(mux)
}

func (s *Server) withRequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now().UTC()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.logger.Info("http_request",
			"method", r.Method,
			"route", r.Pattern,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, StatusResponse{Status: "ok", ServerTime: s.svc.ServerTime()})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if s.pinger == nil {
		writeJSON(w, http.StatusOK, StatusResponse{Status: "ready", ServerTime: s.svc.ServerTime()})
		return
	}
	if err := s.pinger.Ping(r.Context()); err != nil {
		s.logger.Error("readiness_check_failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "not_ready", "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, StatusResponse{Status: "ready", ServerTime: s.svc.ServerTime()})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON matching schema")
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain a single JSON object")
		return false
	}
	return true
}

func parseSinceSeq(r *http.Request) (int64, bool) {
	raw := r.URL.Query().Get("sinceSeq")
	if raw == "" {
		return 0, true
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq < 0 {
		return 0, false
	}
	return seq, true
}

func parsePageParams(r *http.Request) (model.PageParams, error) {
	q := r.URL.Query()
	page := model.PageParams{Limit: model.DefaultPageLimit}
	if q.Has("limit") {
		rawLimit := q.Get("limit")
		limit, err := strconv.Atoi(rawLimit)
		if err != nil || limit <= 0 || limit > model.MaxPageLimit {
			return model.PageParams{}, model.ErrInvalidInput
		}
		page.Limit = limit
	}
	if q.Has("offset") {
		rawOffset := q.Get("offset")
		offset, err := strconv.Atoi(rawOffset)
		if err != nil || offset < 0 {
			return model.PageParams{}, model.ErrInvalidInput
		}
		page.Offset = offset
	}
	return page, nil
}

func ownerOrFail(w http.ResponseWriter, r *http.Request) (model.Owner, bool) {
	owner, ok := auth.OwnerFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing authenticated owner")
		return model.Owner{}, false
	}
	return owner, true
}

func (s *Server) writeDomainError(w http.ResponseWriter, err error) {
	var noteConflict *store.NoteConflictError
	var rollCallConflict *store.RollCallConflictError
	var typeConflict *store.MeetingTypeConflictError

	switch {
	case errors.Is(err, store.ErrOwnerLinkClaimed):
		writeError(w, http.StatusUnauthorized, "owner_link_claimed", err.Error())
	case errors.As(err, &noteConflict):
		writeJSON(w, http.StatusConflict, NoteConflictResponse{
			Error:      "conflict",
			Message:    noteConflict.Error(),
			Note:       noteConflict.Current,
			ChangeSeq:  noteConflict.ChangeSeq,
			ServerTime: s.svc.ServerTime(),
		})
	case errors.As(err, &rollCallConflict):
		writeJSON(w, http.StatusConflict, RollCallConflictResponse{
			Error:      "conflict",
			Message:    rollCallConflict.Error(),
			RollCall:   rollCallConflict.Current,
			ChangeSeq:  rollCallConflict.ChangeSeq,
			ServerTime: s.svc.ServerTime(),
		})
	case errors.As(err, &typeConflict):
		writeJSON(w, http.StatusConflict, MeetingTypeConflictResponse{
			Error:      "conflict",
			Message:    typeConflict.Error(),
			Type:       typeConflict.Current,
			ServerTime: s.svc.ServerTime(),
		})
	case errors.Is(err, model.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, model.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, model.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, model.ErrLimitReached):
		writeError(w, http.StatusUnprocessableEntity, "limit_reached", err.Error())
	case errors.Is(err, model.ErrRunFinished):
		writeError(w, http.StatusConflict, "run_finished", err.Error())
	case errors.Is(err, model.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, model.ErrRealtimeUnavailable):
		writeError(w, http.StatusServiceUnavailable, "realtime_unavailable", err.Error())
	default:
		s.logger.Error("internal_error", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, ErrorResponse{Error: code, Message: message})
}
