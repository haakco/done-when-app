package items

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

const maxRequestBodyBytes = 4 << 20

// Handler serves all /api/v1/app/* routes.
type Handler struct {
	svc    *Service
	cfg    HandlerConfig
	logger *slog.Logger
}

// NewHandler creates an HTTP handler for Done When own-items routes.
func NewHandler(svc *Service, cfg HandlerConfig) *Handler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{svc: svc, cfg: cfg, logger: logger}
}

// Register mounts all item routes onto mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/app/items", h.handleCreateItem)
	mux.HandleFunc("GET /api/v1/app/items", h.handleListMyItems)
	mux.HandleFunc("GET /api/v1/app/item", h.handleReadItem)
	mux.HandleFunc("PATCH /api/v1/app/item", h.handleUpdateSettings)
	mux.HandleFunc("DELETE /api/v1/app/item", h.handleDeleteItem)
	mux.HandleFunc("POST /api/v1/app/item/claim", h.handleClaimItem)

	mux.HandleFunc("POST /api/v1/app/item/links/{linkUuid}/rotate", h.handleRotateLink)
	mux.HandleFunc("DELETE /api/v1/app/item/links/{linkUuid}", h.handleDeleteLink)
	mux.HandleFunc("POST /api/v1/app/item/entries", h.handleAddEntry)
	mux.HandleFunc("DELETE /api/v1/app/item/entries/{entryUuid}", h.handleDeleteEntry)

	mux.HandleFunc("GET /api/v1/app/item/measurements", h.handleListMeasurements)
	mux.HandleFunc("POST /api/v1/app/item/measurements", h.handleAddMeasurements)
	mux.HandleFunc("POST /api/v1/app/item/measurements/csv", h.handleAddMeasurementsCSV)
	mux.HandleFunc("DELETE /api/v1/app/item/measurements/{observationUuid}", h.handleDeleteMeasurement)
	mux.HandleFunc("GET /api/v1/app/item/runs", h.handleListRuns)
	mux.HandleFunc("POST /api/v1/app/item/runs", h.handleCreateRun)
	mux.HandleFunc("POST /api/v1/app/item/estimates", h.handleCreateEstimate)
	mux.HandleFunc("POST /api/v1/app/item/complete", h.handleCompleteProject)
	mux.HandleFunc("POST /api/v1/app/item/cancel", h.handleCancelProject)
	mux.HandleFunc("POST /api/v1/app/item/reopen", h.handleReopenProject)

	mux.HandleFunc("POST /api/v1/app/forecast/runs", h.handleRunForecast)
	mux.HandleFunc("GET /api/v1/app/forecast/latest", h.handleLatestForecast)
	mux.HandleFunc("GET /api/v1/app/forecast/runs/{runUuid}", h.handleGetForecastRun)
	mux.HandleFunc("GET /api/v1/app/forecast/story", h.handleForecastStory)

	mux.HandleFunc("PATCH /api/v1/app/item/plan", h.handleUpdatePlan)
	mux.HandleFunc("GET /api/v1/app/item/plan/forecast", h.handlePlanForecast)

	mux.HandleFunc("POST /api/v1/app/item/model/versions", h.handleAddModelVersion)
	mux.HandleFunc("POST /api/v1/app/item/model/copy", h.handleCopyModel)
	mux.HandleFunc("POST /api/v1/app/models/runs", h.handleRunModel)
	mux.HandleFunc("GET /api/v1/app/models/latest", h.handleLatestModelRun)
	mux.HandleFunc("GET /api/v1/app/models/runs/{runUuid}", h.handleGetModelRun)
	mux.HandleFunc("POST /api/v1/app/models/calculate", h.handleCalculateModel)

	mux.HandleFunc("GET /api/v1/app/item/alerts", h.handleGetAlerts)
	mux.HandleFunc("GET /api/v1/app/item/alerts/deliveries", h.handleListAlertDeliveries)
	mux.HandleFunc("POST /api/v1/app/item/alerts/rules", h.handleAddAlertRule)
	mux.HandleFunc("DELETE /api/v1/app/item/alerts/rules/{ruleUuid}", h.handleDeleteAlertRule)
	mux.HandleFunc("POST /api/v1/app/item/alerts/webhooks", h.handleAddAlertWebhook)
	mux.HandleFunc("POST /api/v1/app/item/alerts/slack", h.handleAddAlertSlack)
	mux.HandleFunc("DELETE /api/v1/app/item/alerts/webhooks/{webhookUuid}", h.handleDeleteAlertWebhook)
	mux.HandleFunc("POST /api/v1/app/item/alerts/subscription", h.handleSubscribeAlertEmail)
	mux.HandleFunc("DELETE /api/v1/app/item/alerts/subscription", h.handleUnsubscribeAlertEmail)
}

// ServeHTTP dispatches item routes directly for standalone testing.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	h.Register(mux)
	mux.ServeHTTP(w, r)
}

func (h *Handler) resolveRequestCreds(r *http.Request) (string, *AccountIdentity, error) {
	var linkToken string
	var account *AccountIdentity

	if h.cfg.ContextAccount != nil {
		if acc, ok := h.cfg.ContextAccount(r.Context()); ok {
			cp := acc
			account = &cp
		}
	}
	if userTok := strings.TrimSpace(r.Header.Get(UserTokenHeader)); userTok != "" {
		acc, err := h.verifyAccountToken(r, userTok)
		if err != nil {
			return "", nil, err
		}
		account = &acc
	}
	if authHeader := strings.TrimSpace(r.Header.Get("Authorization")); authHeader != "" {
		scheme, raw, found := strings.Cut(authHeader, " ")
		if !found || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(raw) == "" {
			return "", nil, newProblem(401, CodeLinkRefused, "Invalid token", "Malformed Authorization header.")
		}
		token := strings.TrimSpace(raw)
		if account == nil && strings.Count(token, ".") == 2 && h.cfg.VerifyAccount != nil {
			acc, err := h.verifyAccountToken(r, token)
			if err != nil {
				return "", nil, err
			}
			account = &acc
		} else {
			linkToken = token
		}
	}
	return linkToken, account, nil
}

func (h *Handler) verifyAccountToken(r *http.Request, token string) (AccountIdentity, error) {
	if h.cfg.VerifyAccount == nil {
		return AccountIdentity{}, newProblem(503, CodeUserCheckUnavail, "Sign-in unavailable", "Account verification is not configured.")
	}
	acc, err := h.cfg.VerifyAccount(r.Context(), token)
	if errors.Is(err, ErrUserUnavailable) {
		return AccountIdentity{}, newProblem(503, CodeUserCheckUnavail, "Sign-in unavailable", "Could not verify sign-in right now.")
	}
	if err != nil {
		return AccountIdentity{}, newProblem(401, CodeUserRefused, "Sign-in refused", "Your sign-in token was refused.")
	}
	return enrichAccountIdentityFromVerifiedJWT(acc, token), nil
}

// enrichAccountIdentityFromVerifiedJWT extracts verified email claims from a JWT payload
// (supporting both top-level OIDC claims and Custd Hydra's nested "ext" claim object)
// ONLY after VerifyAccount has cryptographically verified the token signature and issuer.
func enrichAccountIdentityFromVerifiedJWT(acc AccountIdentity, verifiedToken string) AccountIdentity {
	if acc.Email != "" {
		return acc
	}
	parts := strings.Split(verifiedToken, ".")
	if len(parts) != 3 {
		return acc
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return acc
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Ext           *struct {
			Email         string `json:"email"`
			EmailVerified bool   `json:"email_verified"`
		} `json:"ext"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return acc
	}
	email := strings.TrimSpace(claims.Email)
	verified := claims.EmailVerified
	if email == "" && claims.Ext != nil {
		email = strings.TrimSpace(claims.Ext.Email)
		verified = claims.Ext.EmailVerified
	}
	if email != "" {
		acc.Email = email
		acc.EmailVerified = verified
	}
	return acc
}

func (h *Handler) requireAccess(w http.ResponseWriter, r *http.Request, requireWrite bool) (AccessContext, bool) {
	linkTok, account, err := h.resolveRequestCreds(r)
	if err != nil {
		h.writeErr(w, r, err)
		return AccessContext{}, false
	}
	access, err := h.svc.ResolveAccess(r.Context(), AccessRequest{
		LinkToken:    linkTok,
		Account:      account,
		ItemUUID:     strings.TrimSpace(r.URL.Query().Get("item")),
		ViaUUID:      strings.TrimSpace(r.URL.Query().Get("via")),
		RequireWrite: requireWrite,
	})
	if err != nil {
		h.writeErr(w, r, err)
		return AccessContext{}, false
	}
	return access, true
}

func (h *Handler) handleCreateItem(w http.ResponseWriter, r *http.Request) {
	_, account, err := h.resolveRequestCreds(r)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	var req CreateItemRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.CreateItem(r.Context(), req, account)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleListMyItems(w http.ResponseWriter, r *http.Request) {
	_, account, err := h.resolveRequestCreds(r)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	res, err := h.svc.ListMyItems(r.Context(), account)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleReadItem(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, etag, err := h.svc.ReadItem(r.Context(), access)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeConditionalJSON(w, r, etag, res)
}

func (h *Handler) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req UpdateSettingsRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.UpdateSettings(r.Context(), access, req)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleDeleteItem(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if err := h.svc.DeleteItem(r.Context(), access); err != nil {
		h.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleClaimItem(w http.ResponseWriter, r *http.Request) {
	linkTok, account, err := h.resolveRequestCreds(r)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	res, err := h.svc.ClaimItem(r.Context(), linkTok, account, strings.TrimSpace(r.URL.Query().Get("item")))
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleRotateLink(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	res, err := h.svc.Store().RotateLink(r.Context(), access.ItemID, r.PathValue("linkUuid"), h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleDeleteLink(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if err := h.svc.Store().DeleteLink(r.Context(), access.ItemID, r.PathValue("linkUuid"), h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleAddEntry(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req AddEntryRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.AddCollectionEntry(r.Context(), access, req.Token)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleDeleteEntry(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if err := h.svc.Store().DeleteCollectionEntry(r.Context(), access.ItemID, r.PathValue("entryUuid"), h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) {
		writeJSONResponse(w, http.StatusRequestTimeout, ProblemResponse{
			Status: http.StatusRequestTimeout,
			Code:   "request_canceled",
			Title:  "Request canceled",
			Detail: "The request was canceled before completion.",
		})
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = newProblem(http.StatusGatewayTimeout, "request_timeout", "Request timed out", "The operation exceeded its time limit.")
	}
	var prob *ProblemError
	if errors.As(err, &prob) {
		if prob.RetryAfterSeconds > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(prob.RetryAfterSeconds))
		}
		if prob.Status >= http.StatusInternalServerError {
			h.logAndReport5xx(r, prob.Status, err)
		}
		writeJSONResponse(w, prob.Status, ProblemResponse{
			Status: prob.Status,
			Code:   prob.Code,
			Title:  prob.Title,
			Detail: prob.Detail,
		})
		return
	}
	h.logAndReport5xx(r, http.StatusInternalServerError, err)
	writeJSONResponse(w, http.StatusInternalServerError, ProblemResponse{
		Status: http.StatusInternalServerError,
		Code:   "internal_error",
		Title:  "Internal error",
		Detail: "An unexpected error occurred.",
	})
}

func (h *Handler) logAndReport5xx(r *http.Request, status int, err error) {
	route := r.Pattern
	if route == "" {
		route = r.URL.Path
	}
	h.logger.Error("items_http_5xx",
		"request_id", RequestIDFromContext(r.Context()),
		"method", r.Method,
		"route", route,
		"status", status,
		"err", err,
	)
	if h.cfg.WriteErrorHook != nil {
		h.cfg.WriteErrorHook(r, err)
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		writeJSONResponse(w, http.StatusBadRequest, ProblemResponse{
			Status: http.StatusBadRequest,
			Code:   CodeInvalid,
			Title:  "Invalid JSON",
			Detail: "Request body must be valid JSON.",
		})
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSONResponse(w, http.StatusBadRequest, ProblemResponse{
			Status: http.StatusBadRequest,
			Code:   CodeInvalid,
			Title:  "Invalid JSON",
			Detail: "Request body must contain a single JSON object.",
		})
		return false
	}
	return true
}

func writeJSONResponse(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeConditionalJSON(w http.ResponseWriter, r *http.Request, etag string, body any) {
	if etag != "" {
		w.Header().Set("ETag", etag)
		if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	writeJSONResponse(w, http.StatusOK, body)
}

func parseLimitQuery(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return DefaultPageLimit, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return 0, newProblem(http.StatusBadRequest, CodeInvalid, "Invalid limit", "limit must be a positive integer.")
	}
	return v, nil
}
