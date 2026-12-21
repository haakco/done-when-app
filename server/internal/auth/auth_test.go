package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type testIssuer struct {
	key    *rsa.PrivateKey
	kid    string
	server *httptest.Server
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	kid := "test-key-1"
	n := base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes())
	jwks := map[string]any{
		"keys": []map[string]any{
			{
				"kty": "RSA",
				"use": "sig",
				"alg": "RS256",
				"kid": kid,
				"n":   n,
				"e":   e,
			},
		},
	}
	raw, err := json.Marshal(jwks)
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	return &testIssuer{key: key, kid: kid, server: srv}
}

func (ti *testIssuer) signToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	headerRaw, err := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": ti.kid})
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	claimsRaw, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerRaw) + "." + base64.RawURLEncoding.EncodeToString(claimsRaw)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, ti.key, 5 /* crypto.SHA256 */, digest[:])
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func validClaims(issuer, envID, audience, subject string, exp time.Time) map[string]any {
	return map[string]any{
		"iss": issuer,
		"sub": subject,
		"aud": audience,
		"exp": exp.Unix(),
		"ext": map[string]any{
			"environment_id":           envID,
			"organisation_id":          "org-1",
			"principal_kind":           "application",
			"application_principal_id": subject,
			"token_purpose":            "application_access",
			"groups":                   []string{"custd-group-" + strings.ToLower(envID) + "-" + audience},
		},
	}
}

func TestMultiAudienceVerifier(t *testing.T) {
	ti := newTestIssuer(t)
	envID := "env-done-when-test"
	verifier, err := NewMultiAudienceVerifier(VerifierConfig{
		Issuer:        ti.server.URL,
		EnvironmentID: envID,
		Audiences:     []string{"app", "app-native"},
		JWKSURL:       ti.server.URL + "/.well-known/jwks.json",
		HTTPClient:    ti.server.Client(),
	})
	if err != nil {
		t.Fatalf("new verifier: %v", err)
	}
	exp := time.Now().Add(5 * time.Minute)

	for _, aud := range []string{"app", "app-native"} {
		token := ti.signToken(t, validClaims(ti.server.URL, envID, aud, "user-123", exp))
		owner, principal, err := verifier.Verify(t.Context(), token)
		if err != nil {
			t.Fatalf("expected audience %q accepted, got %v", aud, err)
		}
		wantOwnerID := ti.server.URL + "|user-123"
		if owner.Kind != "account" || owner.ID != wantOwnerID {
			t.Fatalf("unexpected owner: %+v (want %s)", owner, wantOwnerID)
		}
		if principal.Subject != "user-123" {
			t.Fatalf("unexpected subject: %q", principal.Subject)
		}
	}

	refused := []struct {
		name   string
		claims map[string]any
	}{
		{"wrong audience", validClaims(ti.server.URL, envID, "other-aud", "user-123", exp)},
		{"wrong environment", validClaims(ti.server.URL, "other-env", "app", "user-123", exp)},
		{"wrong issuer", validClaims("https://other.example", envID, "app", "user-123", exp)},
		{"expired", validClaims(ti.server.URL, envID, "app", "user-123", time.Now().Add(-5*time.Minute))},
		{
			"missing audience group",
			func() map[string]any {
				c := validClaims(ti.server.URL, envID, "app", "user-123", exp)
				c["ext"].(map[string]any)["groups"] = []string{"wrong-group"}
				return c
			}(),
		},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			token := ti.signToken(t, tc.claims)
			_, _, err := verifier.Verify(t.Context(), token)
			if !errors.Is(err, ErrTokenRefused) {
				t.Fatalf("expected ErrTokenRefused, got %v", err)
			}
		})
	}
}

func TestVerifierJWKSUnavailable(t *testing.T) {
	ti := newTestIssuer(t)
	downSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer downSrv.Close()

	verifier, err := NewMultiAudienceVerifier(VerifierConfig{
		Issuer:        downSrv.URL,
		EnvironmentID: "env-1",
		Audiences:     []string{"app", "app-native"},
		JWKSURL:       downSrv.URL + "/jwks",
		HTTPClient:    downSrv.Client(),
	})
	if err != nil {
		t.Fatalf("new verifier: %v", err)
	}
	token := ti.signToken(t, validClaims(downSrv.URL, "env-1", "app", "u1", time.Now().Add(time.Minute)))
	_, _, err = verifier.Verify(t.Context(), token)
	if !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("expected ErrKeysUnavailable, got %v", err)
	}
}

func TestMiddlewareAndOwnerLinkHashing(t *testing.T) {
	ti := newTestIssuer(t)
	envID := "env-mw"
	verifier, err := NewMultiAudienceVerifier(VerifierConfig{
		Issuer:        ti.server.URL,
		EnvironmentID: envID,
		Audiences:     []string{"app", "app-native"},
		JWKSURL:       ti.server.URL + "/jwks",
		HTTPClient:    ti.server.Client(),
	})
	if err != nil {
		t.Fatalf("new verifier: %v", err)
	}
	mw := NewMiddleware(verifier)

	rawLink, err := GenerateToken()
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	if len(rawLink) < 32 {
		t.Fatalf("expected strong token, got length %d", len(rawLink))
	}
	wantHash := HashToken(rawLink)

	okHandler := func(w http.ResponseWriter, r *http.Request) {
		owner, ok := OwnerFromContext(r.Context())
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(owner.Kind + ":" + owner.ID))
	}

	// Owner-link succeeds on RequireOwner.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(OwnerTokenHeader, rawLink)
	rec := httptest.NewRecorder()
	mw.RequireOwner(okHandler)(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "link:"+wantHash {
		t.Fatalf("owner-link auth failed: %d %q", rec.Code, rec.Body.String())
	}

	// Owner-link alone fails on RequireAccount.
	req = httptest.NewRequest(http.MethodPost, "/claim", nil)
	req.Header.Set(OwnerTokenHeader, rawLink)
	rec = httptest.NewRecorder()
	mw.RequireAccount(okHandler)(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on RequireAccount with owner token, got %d", rec.Code)
	}

	// Invalid Bearer MUST NOT fall back to valid owner-link header.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	req.Header.Set(OwnerTokenHeader, rawLink)
	rec = httptest.NewRecorder()
	mw.RequireOwner(okHandler)(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when bearer is invalid even with owner header, got %d", rec.Code)
	}

	// Missing credentials returns 401.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rec = httptest.NewRecorder()
	mw.RequireOwner(okHandler)(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with no auth, got %d", rec.Code)
	}
}
