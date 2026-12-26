package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/realtime"
)

const (
	realtimePublishTimeout = 2 * time.Second
	maxPendingPublishes    = 1024

	maxIDLength        = model.MaxIDLength
	maxTitleLength     = 500
	maxPathLength      = 512
	maxParticipantLen  = 256
	maxYAMLBytes       = 512 * 1024
	maxNoteBodyBytes   = 512 * 1024
	maxDurationMinutes = 10080 // 7 days; stays safely inside PostgreSQL INT
	maxBatchItems      = 500
	maxParticipants    = 500
	minValidYear       = 1970
	maxValidYear       = 2999
)

type publishTask struct {
	ctx      context.Context
	runID    string
	revision int64
}

// Option configures optional dependencies on a Service instance.
type Option func(*Service)

// WithPublisher configures the realtime publisher used for run change hints and grants.
func WithPublisher(p realtime.Publisher) Option {
	return func(s *Service) {
		if p != nil {
			s.publisher = p
		}
	}
}

// WithLogger configures the structured logger used for non-fatal warnings.
func WithLogger(l *slog.Logger) Option {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

// Service enforces all Meeting HUD domain invariants over a Repository.
type Service struct {
	repo      Repository
	now       func() time.Time
	publisher realtime.Publisher
	logger    *slog.Logger

	pubMu      sync.Mutex
	pubQueue   []publishTask
	pubRunning bool
	pubWg      sync.WaitGroup
}

// New constructs a Service using repo and an optional clock (defaults to UTC wall clock).
func New(repo Repository, now func() time.Time, opts ...Option) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	s := &Service{
		repo:      repo,
		now:       now,
		publisher: realtime.NoopPublisher{},
		logger:    slog.Default(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Service) publishRunChange(ctx context.Context, runID string, revision int64) {
	if s.publisher == nil || revision <= 0 || strings.TrimSpace(runID) == "" {
		return
	}
	s.pubMu.Lock()
	if len(s.pubQueue) >= maxPendingPublishes {
		s.pubMu.Unlock()
		s.logger.Warn("realtime_publish_queue_full", "run_id", runID, "revision", revision)
		return
	}
	s.pubQueue = append(s.pubQueue, publishTask{
		ctx:      context.WithoutCancel(ctx),
		runID:    runID,
		revision: revision,
	})
	s.pubWg.Add(1)
	if !s.pubRunning {
		s.pubRunning = true
		go s.drainPublishes()
	}
	s.pubMu.Unlock()
}

func (s *Service) drainPublishes() {
	for {
		s.pubMu.Lock()
		if len(s.pubQueue) == 0 {
			s.pubQueue = nil
			s.pubRunning = false
			s.pubMu.Unlock()
			return
		}
		task := s.pubQueue[0]
		s.pubQueue = s.pubQueue[1:]
		s.pubMu.Unlock()

		s.executePublish(task)
		s.pubWg.Done()
	}
}

func (s *Service) executePublish(task publishTask) {
	pubCtx, cancel := context.WithTimeout(task.ctx, realtimePublishTimeout)
	defer cancel()
	if err := s.publisher.PublishRunChange(pubCtx, task.runID, task.revision); err != nil {
		s.logger.Warn("realtime_publish_failed",
			"run_id", task.runID,
			"channel", realtime.ChannelForRun(task.runID),
			"revision", task.revision,
			"err", err,
		)
	}
}

// WaitPendingPublishes blocks until all queued asynchronous realtime notifications finish.
func (s *Service) WaitPendingPublishes() {
	s.pubWg.Wait()
}

// ServerTime returns the current UTC timestamp from the service clock.
func (s *Service) ServerTime() time.Time {
	return s.now().UTC()
}

// MintOwnerLink generates a fresh opaque owner-link capability token.
func (s *Service) MintOwnerLink() (string, error) {
	return auth.GenerateToken()
}

// ClaimOwnerLink atomically transfers all link-owned records to accountOwner.
func (s *Service) ClaimOwnerLink(ctx context.Context, rawOwnerToken string, accountOwner model.Owner) (model.ClaimResult, error) {
	if accountOwner.Kind != model.OwnerKindAccount || strings.TrimSpace(accountOwner.ID) == "" {
		return model.ClaimResult{}, fmt.Errorf("%w: account owner required", model.ErrForbidden)
	}
	linkOwner, err := auth.ParseOwnerToken(rawOwnerToken)
	if err != nil {
		return model.ClaimResult{}, fmt.Errorf("%w: invalid owner token", model.ErrInvalidInput)
	}
	outcome, err := s.repo.ClaimOwnerLink(ctx, linkOwner, accountOwner, s.ServerTime())
	if err != nil {
		return model.ClaimResult{}, err
	}
	for _, rc := range outcome.ActiveRuns {
		s.publishRunChange(ctx, rc.RunID, rc.ChangeSeq)
	}
	return outcome.Result, nil
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func validateTextField(field, value string, maxBytes int, required bool) error {
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return fmt.Errorf("%w: %s contains invalid characters", model.ErrInvalidInput, field)
	}
	if required && strings.TrimSpace(value) == "" {
		return fmt.Errorf("%w: %s is required", model.ErrInvalidInput, field)
	}
	if maxBytes > 0 && len(value) > maxBytes {
		return fmt.Errorf("%w: %s exceeds maximum length", model.ErrInvalidInput, field)
	}
	return nil
}

func validateTimestamp(field string, ts time.Time) error {
	if ts.IsZero() {
		return fmt.Errorf("%w: %s is required", model.ErrInvalidInput, field)
	}
	year := ts.UTC().Year()
	if year < minValidYear || year > maxValidYear {
		return fmt.Errorf("%w: %s timestamp out of supported range", model.ErrInvalidInput, field)
	}
	return nil
}

func validateDurationMinutes(minutes int) error {
	if minutes <= 0 || minutes > maxDurationMinutes {
		return fmt.Errorf("%w: durationMinutes must be between 1 and %d", model.ErrInvalidInput, maxDurationMinutes)
	}
	return nil
}

func normalizePageParams(page model.PageParams) (model.PageParams, error) {
	if page.Limit == 0 {
		page.Limit = model.DefaultPageLimit
	}
	if page.Limit < 0 || page.Limit > model.MaxPageLimit {
		return model.PageParams{}, fmt.Errorf("%w: limit must be between 1 and %d", model.ErrInvalidInput, model.MaxPageLimit)
	}
	if page.Offset < 0 {
		return model.PageParams{}, fmt.Errorf("%w: offset must be non-negative", model.ErrInvalidInput)
	}
	return page, nil
}

func isValidOwner(owner model.Owner) bool {
	if strings.TrimSpace(owner.ID) == "" {
		return false
	}
	return owner.Kind == model.OwnerKindAccount || owner.Kind == model.OwnerKindLink
}
