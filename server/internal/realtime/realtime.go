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
)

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
	client  *custd.CustdClient
	appSlug string
}

// NewCustdPublisher constructs a CustdPublisher targeting baseURL and appSlug.
func NewCustdPublisher(baseURL, appSlug, token string) (*CustdPublisher, error) {
	cleanURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	cleanSlug := strings.TrimSpace(appSlug)
	cleanToken := strings.TrimSpace(token)
	if cleanURL == "" || cleanSlug == "" || cleanToken == "" {
		return nil, errors.New("realtime: base URL, app slug, and token are required")
	}
	client := custd.NewClient(&custd.ClientConfig{
		BaseURL:       cleanURL,
		APIKey:        cleanToken,
		FlushInterval: time.Hour,
	})
	return &CustdPublisher{
		client:  client,
		appSlug: cleanSlug,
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
		p.appSlug,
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
		p.appSlug,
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
