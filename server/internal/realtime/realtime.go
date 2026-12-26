package realtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	custd "github.com/haakco/custd-sdk-go/v3"

	"github.com/haakco/done-when-app/server/internal/model"
)

const (
	// ChannelPrefix prefixes every per-run Custd realtime channel name.
	ChannelPrefix = "run."
	// DefaultGrantTTLSeconds is the lifetime of issued listen-only grants.
	DefaultGrantTTLSeconds = 300
	// DefaultPublishTimeout caps best-effort publish calls so writes never stall.
	DefaultPublishTimeout = 2 * time.Second
	// DefaultAPIAudience is the default Custd API audience for app server credentials.
	DefaultAPIAudience = "custd"
	// RealtimePublishScope is the OAuth2 scope required for app realtime publishing and grants.
	RealtimePublishScope = "apps.realtime.publish"
)

// CustdPublisherConfig configures a CustdPublisher using either an OAuth2 client credential
// (preferred for Custd Hosting) or a static bearer token (local dev/tests).
type CustdPublisherConfig struct {
	BaseURL       string
	EnvironmentID string
	AppSlug       string
	Token         string
	TokenURL      string
	Audience      string
	ClientID      string
	ClientSecret  string
}

// Publisher announces run revision changes and mints listen-only channel grants.
type Publisher interface {
	PublishRunChange(ctx context.Context, runID string, revision int64) error
	CreateRunGrant(ctx context.Context, runID string) (model.RealtimeGrant, error)
}

// ChannelForRun returns the canonical Custd realtime channel name for a run ID.
func ChannelForRun(runID string) string {
	return ChannelPrefix + strings.TrimSpace(runID)
}

// NoopPublisher is used when Custd realtime credentials are not configured.
type NoopPublisher struct{}

// PublishRunChange is a no-op when realtime updates are unconfigured.
func (NoopPublisher) PublishRunChange(context.Context, string, int64) error {
	return nil
}

// CreateRunGrant reports that live updates are unavailable.
func (NoopPublisher) CreateRunGrant(context.Context, string) (model.RealtimeGrant, error) {
	return model.RealtimeGrant{}, model.ErrRealtimeUnavailable
}

// CustdPublisher publishes run revision updates and mints grants via the Custd Go SDK.
type CustdPublisher struct {
	client        *custd.CustdClient
	environmentID string
}

// NewCustdPublisher constructs a CustdPublisher targeting baseURL and environmentID with a static token.
func NewCustdPublisher(baseURL, environmentID, token string) (*CustdPublisher, error) {
	return NewCustdPublisherFromConfig(CustdPublisherConfig{
		BaseURL:       baseURL,
		EnvironmentID: environmentID,
		Token:         token,
	})
}

// NewCustdPublisherFromConfig constructs a CustdPublisher using OAuth2 client credentials when
// present or a static bearer token otherwise.
func NewCustdPublisherFromConfig(cfg CustdPublisherConfig) (*CustdPublisher, error) {
	cleanURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cleanTarget := strings.TrimSpace(cfg.EnvironmentID)
	if cleanTarget == "" {
		cleanTarget = strings.TrimSpace(cfg.AppSlug)
	}
	cleanToken := strings.TrimSpace(cfg.Token)
	cleanClientID := strings.TrimSpace(cfg.ClientID)
	cleanClientSecret := strings.TrimSpace(cfg.ClientSecret)
	cleanTokenURL := strings.TrimSpace(cfg.TokenURL)
	cleanAudience := strings.TrimSpace(cfg.Audience)
	if cleanURL == "" || cleanTarget == "" {
		return nil, errors.New("realtime: base URL and environment ID are required")
	}
	if cleanClientID != "" || cleanClientSecret != "" || cleanTokenURL != "" {
		if cleanClientID == "" || cleanClientSecret == "" || cleanTokenURL == "" {
			return nil, errors.New("realtime: client ID, client secret, and token URL are all required for OAuth2")
		}
		if cleanAudience == "" {
			cleanAudience = DefaultAPIAudience
		}
		client := custd.NewClient(&custd.ClientConfig{
			BaseURL:       cleanURL,
			ClientID:      cleanClientID,
			ClientSecret:  cleanClientSecret,
			TokenURL:      cleanTokenURL,
			Audience:      cleanAudience,
			Scopes:        []string{RealtimePublishScope},
			FlushInterval: time.Hour,
		})
		return &CustdPublisher{
			client:        client,
			environmentID: cleanTarget,
		}, nil
	}
	if cleanToken == "" {
		return nil, errors.New("realtime: base URL, environment ID, and credentials are required")
	}
	client := custd.NewClient(&custd.ClientConfig{
		BaseURL:       cleanURL,
		APIKey:        cleanToken,
		FlushInterval: time.Hour,
	})
	return &CustdPublisher{
		client:        client,
		environmentID: cleanTarget,
	}, nil
}

// PublishRunChange announces that runID reached the given positive revision.
func (p *CustdPublisher) PublishRunChange(ctx context.Context, runID string, revision int64) error {
	channel := ChannelForRun(runID)
	if channel == ChannelPrefix || revision <= 0 {
		return fmt.Errorf("%w: runId and positive revision are required", model.ErrInvalidInput)
	}
	pubCtx, cancel := context.WithTimeout(ctx, DefaultPublishTimeout)
	defer cancel()
	_, err := p.client.Admin.AuthProjects.PublishAppRealtimeChanges(
		pubCtx,
		p.environmentID,
		custd.AppRealtimePublishBatch{
			Changes: []custd.AppRealtimeChange{{Channel: channel, Revision: revision}},
		},
	)
	if err != nil {
		return fmt.Errorf("realtime: publish %s rev %d: %w", channel, revision, err)
	}
	return nil
}

// CreateRunGrant mints a short-lived listen-only grant scoped to run.<runID>.
func (p *CustdPublisher) CreateRunGrant(ctx context.Context, runID string) (model.RealtimeGrant, error) {
	channel := ChannelForRun(runID)
	if channel == ChannelPrefix {
		return model.RealtimeGrant{}, fmt.Errorf("%w: runId is required", model.ErrInvalidInput)
	}
	grant, err := p.client.Admin.AuthProjects.CreateAppRealtimeGrant(
		ctx,
		p.environmentID,
		custd.AppRealtimeGrantRequest{
			Channels:   []string{channel},
			TTLSeconds: DefaultGrantTTLSeconds,
		},
	)
	if err != nil {
		return model.RealtimeGrant{}, fmt.Errorf("realtime: create grant for %s: %w", channel, err)
	}
	if grant == nil || grant.Token == "" {
		return model.RealtimeGrant{}, model.ErrRealtimeUnavailable
	}
	return model.RealtimeGrant{
		Channel:   channel,
		Token:     grant.Token,
		ExpiresAt: grant.ExpiresAt,
	}, nil
}

// Close releases background resources owned by the underlying Custd SDK client.
func (p *CustdPublisher) Close(ctx context.Context) error {
	if p.client == nil {
		return nil
	}
	return p.client.Close(ctx)
}
