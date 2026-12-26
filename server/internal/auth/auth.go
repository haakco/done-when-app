package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	custd "github.com/haakco/custd-sdk-go/v3"

	"github.com/haakco/done-when-app/server/internal/model"
)

const (
	// OwnerTokenHeader carries the opaque owner-link capability token.
	OwnerTokenHeader = "X-DoneWhen-Owner-Token"

	minOwnerTokenLength = 16
	tokenRandomBytes    = 32
)

var (
	// ErrTokenRefused reports a missing, malformed, or rejected bearer token.
	ErrTokenRefused = errors.New("auth: bearer token refused")
	// ErrKeysUnavailable reports that the issuer JWKS endpoint could not be reached.
	ErrKeysUnavailable = errors.New("auth: signing keys unavailable")
	// ErrAuthUnconfigured reports that account bearer auth is not configured on this server.
	ErrAuthUnconfigured = errors.New("auth: account authentication is not configured")
	// ErrInvalidOwnerToken reports a malformed owner-link token header.
	ErrInvalidOwnerToken = errors.New("auth: invalid owner token")
)

// VerifierConfig configures the multi-audience Custd application token verifier.
type VerifierConfig struct {
	Issuer             string
	EnvironmentID      string
	Audiences          []string
	JWKSURL            string
	KeyRefreshInterval time.Duration
	Leeway             time.Duration
	HTTPClient         *http.Client
}

// MultiAudienceVerifier validates Custd RS256 application access tokens against
// one or more configured audiences (for example "app" and "app-native").
type MultiAudienceVerifier struct {
	issuer    string
	verifiers []*custd.ApplicationTokenVerifier
}

// NewMultiAudienceVerifier builds one Custd ApplicationTokenVerifier per configured audience.
func NewMultiAudienceVerifier(cfg VerifierConfig) (*MultiAudienceVerifier, error) {
	issuer := strings.TrimRight(strings.TrimSpace(cfg.Issuer), "/")
	if issuer == "" {
		return nil, errors.New("auth: issuer is required")
	}
	if len(cfg.Audiences) == 0 {
		return nil, errors.New("auth: at least one audience is required")
	}
	verifiers := make([]*custd.ApplicationTokenVerifier, 0, len(cfg.Audiences))
	for _, aud := range cfg.Audiences {
		v, err := custd.NewApplicationTokenVerifier(custd.ApplicationTokenVerifierConfig{
			Issuer:             issuer,
			Audience:           aud,
			EnvironmentID:      cfg.EnvironmentID,
			JWKSURL:            cfg.JWKSURL,
			KeyRefreshInterval: cfg.KeyRefreshInterval,
			Leeway:             cfg.Leeway,
			HTTPClient:         cfg.HTTPClient,
		})
		if err != nil {
			return nil, fmt.Errorf("auth: build verifier for audience %q: %w", aud, err)
		}
		verifiers = append(verifiers, v)
	}
	return &MultiAudienceVerifier{issuer: issuer, verifiers: verifiers}, nil
}

// Verify checks token against each configured audience verifier until one accepts it.
func (m *MultiAudienceVerifier) Verify(ctx context.Context, token string) (model.Owner, custd.ApplicationPrincipal, error) {
	var sawKeysUnavailable bool
	for _, v := range m.verifiers {
		principal, err := v.Verify(ctx, token)
		if err == nil {
			owner := model.Owner{
				Kind: model.OwnerKindAccount,
				ID:   accountOwnerID(m.issuer, principal.Subject),
			}
			return owner, principal, nil
		}
		if errors.Is(err, custd.ErrApplicationTokenKeysUnavailable) {
			sawKeysUnavailable = true
		}
	}
	if sawKeysUnavailable {
		return model.Owner{}, custd.ApplicationPrincipal{}, ErrKeysUnavailable
	}
	return model.Owner{}, custd.ApplicationPrincipal{}, ErrTokenRefused
}

// accountOwnerID is the stable owner key for a Custd account: the token's issuer and subject.
func accountOwnerID(issuer, subject string) string {
	return issuer + "|" + subject
}

// GenerateToken returns a cryptographically random 32-byte base64url token.
func GenerateToken() (string, error) {
	buf := make([]byte, tokenRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth: generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashToken returns the lowercase SHA-256 hex digest of a raw capability token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ParseOwnerToken validates the owner-link header value and returns its link Owner scope.
func ParseOwnerToken(raw string) (model.Owner, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < minOwnerTokenLength || strings.ContainsAny(trimmed, " \t\r\n") {
		return model.Owner{}, ErrInvalidOwnerToken
	}
	return model.Owner{
		Kind: model.OwnerKindLink,
		ID:   HashToken(trimmed),
	}, nil
}
