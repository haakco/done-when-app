package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
)

// Service enforces all Meeting HUD domain invariants over a Repository.
type Service struct {
	repo Repository
	now  func() time.Time
}

// New constructs a Service using repo and an optional clock (defaults to UTC wall clock).
func New(repo Repository, now func() time.Time) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{repo: repo, now: now}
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
	return s.repo.ClaimOwnerLink(ctx, linkOwner, accountOwner, s.ServerTime())
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func requireNonEmpty(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%w: %s is required", model.ErrInvalidInput, field)
	}
	return nil
}

func isValidOwner(owner model.Owner) bool {
	if strings.TrimSpace(owner.ID) == "" {
		return false
	}
	return owner.Kind == model.OwnerKindAccount || owner.Kind == model.OwnerKindLink
}
