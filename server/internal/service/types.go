package service

import (
	"context"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/haakco/done-when-app/server/internal/model"
)

// SaveMeetingTypeInput defines validated inputs for saving or importing a meeting type.
type SaveMeetingTypeInput struct {
	ID          string
	Title       string
	YAMLContent string
}

// ListMeetingTypes returns a bounded page of non-deleted meeting types owned by owner.
func (s *Service) ListMeetingTypes(ctx context.Context, owner model.Owner, page model.PageParams) ([]model.MeetingTypeSummary, error) {
	if !isValidOwner(owner) {
		return nil, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	norm, err := normalizePageParams(page)
	if err != nil {
		return nil, err
	}
	return s.repo.ListMeetingTypes(ctx, owner, norm)
}

// GetMeetingType returns a single non-deleted meeting type owned by owner.
func (s *Service) GetMeetingType(ctx context.Context, owner model.Owner, id string) (model.MeetingType, error) {
	if !isValidOwner(owner) {
		return model.MeetingType{}, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("id", id, maxIDLength, true); err != nil {
		return model.MeetingType{}, err
	}
	return s.repo.GetMeetingType(ctx, owner, strings.TrimSpace(id))
}

// SaveMeetingType validates YAML and stores a new or updated meeting type version.
func (s *Service) SaveMeetingType(ctx context.Context, owner model.Owner, input SaveMeetingTypeInput) (model.MeetingType, error) {
	if !isValidOwner(owner) {
		return model.MeetingType{}, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("id", input.ID, maxIDLength, true); err != nil {
		return model.MeetingType{}, err
	}
	if err := validateTextField("yamlContent", input.YAMLContent, maxYAMLBytes, true); err != nil {
		return model.MeetingType{}, err
	}
	if err := validateTextField("title", input.Title, maxTitleLength, false); err != nil {
		return model.MeetingType{}, err
	}
	yamlTitle, err := parseYAMLTitle(input.YAMLContent)
	if err != nil {
		return model.MeetingType{}, err
	}
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = yamlTitle
	}
	if err := validateTextField("title", title, maxTitleLength, true); err != nil {
		return model.MeetingType{}, err
	}
	now := s.ServerTime()
	mt := model.MeetingType{
		ID:          strings.TrimSpace(input.ID),
		Title:       title,
		YAMLContent: input.YAMLContent,
		ContentHash: sha256Hex(input.YAMLContent),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return s.repo.SaveMeetingType(ctx, owner, mt, now)
}

// ImportMeetingTypes validates and saves one or more meeting types for owner.
func (s *Service) ImportMeetingTypes(ctx context.Context, owner model.Owner, items []SaveMeetingTypeInput) ([]model.MeetingType, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("%w: at least one meeting type is required", model.ErrInvalidInput)
	}
	if len(items) > maxBatchItems {
		return nil, fmt.Errorf("%w: import batch exceeds %d items", model.ErrInvalidInput, maxBatchItems)
	}
	out := make([]model.MeetingType, 0, len(items))
	for _, item := range items {
		saved, err := s.SaveMeetingType(ctx, owner, item)
		if err != nil {
			return nil, err
		}
		out = append(out, saved)
	}
	return out, nil
}

// DeleteMeetingType soft-deletes a meeting type so historical runs remain readable.
func (s *Service) DeleteMeetingType(ctx context.Context, owner model.Owner, id string) error {
	if !isValidOwner(owner) {
		return fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("id", id, maxIDLength, true); err != nil {
		return err
	}
	return s.repo.DeleteMeetingType(ctx, owner, strings.TrimSpace(id), s.ServerTime())
}

func parseYAMLTitle(raw string) (string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return "", fmt.Errorf("%w: invalid YAML: %v", model.ErrInvalidInput, err)
	}
	if doc == nil {
		return "", fmt.Errorf("%w: YAML content must be a mapping", model.ErrInvalidInput)
	}
	if title, ok := doc["title"].(string); ok {
		return strings.TrimSpace(title), nil
	}
	return "", nil
}
