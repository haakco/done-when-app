package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	custd "github.com/haakco/custd-sdk-go/v3"
)

const (
	userinfoTimeout  = 5 * time.Second
	maxUserinfoBytes = 64 << 10
)

// ErrUserinfoUnavailable reports that the issuer's userinfo endpoint could not answer.
var ErrUserinfoUnavailable = errors.New("auth: userinfo unavailable")

// UserinfoClient reads a signed-in person's OIDC claims from Custd. Custd never puts contact
// details such as email on the access token; userinfo is where a resource server reads them.
type UserinfoClient struct {
	issuer     string
	httpClient *http.Client
}

// NewUserinfoClient reads claims from issuer's userinfo endpoint. httpClient may be nil.
func NewUserinfoClient(issuer string, httpClient *http.Client) *UserinfoClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: userinfoTimeout}
	}
	return &UserinfoClient{issuer: strings.TrimRight(strings.TrimSpace(issuer), "/"), httpClient: httpClient}
}

// VerifiedEmail returns the verified email address of ownerID, the account accessToken was verified
// for, or "" when the account has none or did not grant the email scope.
func (c *UserinfoClient) VerifiedEmail(ctx context.Context, accessToken, ownerID string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.issuer+"/userinfo", nil)
	if err != nil {
		return "", fmt.Errorf("auth: build userinfo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUserinfoUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", ErrTokenRefused
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: status %d", ErrUserinfoUnavailable, resp.StatusCode)
	}
	var claims custd.ApplicationIdentityClaims
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxUserinfoBytes)).Decode(&claims); err != nil {
		return "", fmt.Errorf("%w: decode claims: %w", ErrUserinfoUnavailable, err)
	}
	if accountOwnerID(c.issuer, claims.Subject) != ownerID {
		return "", ErrTokenRefused
	}
	if claims.EmailVerified == nil || !*claims.EmailVerified {
		return "", nil
	}
	return strings.TrimSpace(claims.Email), nil
}
