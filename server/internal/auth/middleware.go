package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	custd "github.com/haakco/custd-sdk-go/v3"

	"github.com/haakco/done-when-app/server/internal/model"
)

type ownerContextKey struct{}
type principalContextKey struct{}

// OwnerFromContext returns the authenticated owner attached by auth middleware.
func OwnerFromContext(ctx context.Context) (model.Owner, bool) {
	owner, ok := ctx.Value(ownerContextKey{}).(model.Owner)
	return owner, ok
}

// PrincipalFromContext returns the Custd account principal when authenticated via Bearer token.
func PrincipalFromContext(ctx context.Context) (custd.ApplicationPrincipal, bool) {
	principal, ok := ctx.Value(principalContextKey{}).(custd.ApplicationPrincipal)
	return principal, ok
}

// Middleware authenticates HTTP requests using Custd Bearer tokens and/or owner-link headers.
type Middleware struct {
	verifier *MultiAudienceVerifier
}

// NewMiddleware constructs auth middleware. verifier may be nil in owner-link-only local mode.
func NewMiddleware(verifier *MultiAudienceVerifier) *Middleware {
	return &Middleware{verifier: verifier}
}

// RequireOwner accepts either a valid Bearer account token OR a valid X-DoneWhen-Owner-Token header.
// When an Authorization header is present, it is verified strictly without falling back to owner links.
func (m *Middleware) RequireOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if authHeader := strings.TrimSpace(r.Header.Get("Authorization")); authHeader != "" {
			m.handleBearer(w, r, authHeader, next)
			return
		}
		rawOwner := r.Header.Get(OwnerTokenHeader)
		if strings.TrimSpace(rawOwner) == "" {
			writeAuthError(w, http.StatusUnauthorized, "unauthorized", "missing authentication credentials")
			return
		}
		owner, err := ParseOwnerToken(rawOwner)
		if err != nil {
			writeAuthError(w, http.StatusUnauthorized, "invalid_owner_token", "invalid owner token")
			return
		}
		ctx := context.WithValue(r.Context(), ownerContextKey{}, owner)
		next(w, r.WithContext(ctx))
	}
}

// RequireAccount accepts only a valid Custd Bearer account token.
func (m *Middleware) RequireAccount(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if authHeader == "" {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeAuthError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		m.handleBearer(w, r, authHeader, next)
	}
}

func (m *Middleware) handleBearer(w http.ResponseWriter, r *http.Request, authHeader string, next http.HandlerFunc) {
	scheme, token, found := strings.Cut(authHeader, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeAuthError(w, http.StatusUnauthorized, "invalid_token", "invalid bearer token")
		return
	}
	if m.verifier == nil {
		writeAuthError(w, http.StatusServiceUnavailable, "auth_unavailable", ErrAuthUnconfigured.Error())
		return
	}
	owner, principal, err := m.verifier.Verify(r.Context(), strings.TrimSpace(token))
	if errors.Is(err, ErrKeysUnavailable) {
		writeAuthError(w, http.StatusServiceUnavailable, "keys_unavailable", "signing keys unavailable")
		return
	}
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeAuthError(w, http.StatusUnauthorized, "invalid_token", "bearer token refused")
		return
	}
	ctx := context.WithValue(r.Context(), ownerContextKey{}, owner)
	ctx = context.WithValue(ctx, principalContextKey{}, principal)
	next(w, r.WithContext(ctx))
}

type authErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeAuthError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(authErrorBody{Error: code, Message: message})
}
