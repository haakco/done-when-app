package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
)

// CreateRunInput holds client-supplied inputs for starting a new meeting run.
type CreateRunInput struct {
	ID                   string
	TemplateID           string
	TemplateHash         string
	ResolvedTemplateYAML string
	StartedAt            time.Time
	DurationMinutes      int
	InitialEventID       string
	InitialPath          string
	InitialTimestamp     *time.Time
}

// UpdateBoundsInput holds new start/duration bounds for an open run.
type UpdateBoundsInput struct {
	RunID           string
	StartedAt       time.Time
	DurationMinutes int
}

// AppendEventInput represents one client-created timing event in a batch append.
type AppendEventInput struct {
	ID        string
	Path      string
	EventType string
	Timestamp time.Time
}

// UpsertNoteInput holds inputs for a revision-guarded note save.
type UpsertNoteInput struct {
	RunID  string
	NoteID string
	Path   *string
	Kind   string
	Body   string
	// BaseRevision is the stored revision the client last saw. When nil, Revision-1 is assumed.
	BaseRevision *int64
	Revision     int64
}

// UpsertRollCallInput holds inputs for a revision-guarded roll call save.
type UpsertRollCallInput struct {
	RunID string
	Data  model.RollCallData
	// BaseRevision is the stored revision the client last saw. When nil, Revision-1 is assumed.
	BaseRevision *int64
	Revision     int64
}

// FinishRunInput holds inputs for idempotently finishing a run.
type FinishRunInput struct {
	RunID       string
	CompletedAt *time.Time
	Summary     model.FinishSummary
}

// CreateRun persists a new run snapshot and its initial activated event stamped <= now.
func (s *Service) CreateRun(ctx context.Context, owner model.Owner, input CreateRunInput) (model.MeetingRun, []model.TimingEvent, error) {
	if err := validateCreateRunInput(owner, input); err != nil {
		return model.MeetingRun{}, nil, err
	}
	now := s.ServerTime()
	hash := strings.TrimSpace(input.TemplateHash)
	if hash == "" {
		hash = sha256Hex(input.ResolvedTemplateYAML)
	}
	initTS := input.StartedAt.UTC()
	if input.InitialTimestamp != nil && !input.InitialTimestamp.IsZero() {
		initTS = input.InitialTimestamp.UTC()
	}
	if initTS.After(now) {
		initTS = now
	}
	activePath := strings.TrimSpace(input.InitialPath)
	params := CreateRunParams{
		Run: model.MeetingRun{
			ID:                   strings.TrimSpace(input.ID),
			TemplateID:           strings.TrimSpace(input.TemplateID),
			TemplateHash:         hash,
			ResolvedTemplateYAML: input.ResolvedTemplateYAML,
			StartedAt:            input.StartedAt.UTC(),
			DurationMinutes:      input.DurationMinutes,
			ActivePath:           &activePath,
			ChangeSeq:            1,
			CreatedAt:            now,
			UpdatedAt:            now,
		},
		InitialEvent: model.TimingEvent{
			ID:        strings.TrimSpace(input.InitialEventID),
			RunID:     strings.TrimSpace(input.ID),
			Seq:       1,
			Path:      activePath,
			EventType: model.EventActivated,
			Timestamp: initTS,
			CreatedAt: now,
		},
	}
	run, events, err := s.repo.CreateRun(ctx, owner, params)
	if err != nil {
		return model.MeetingRun{}, nil, err
	}
	s.publishRunChange(ctx, run.ID, run.ChangeSeq)
	return run, events, nil
}

func validateCreateRunInput(owner model.Owner, input CreateRunInput) error {
	if !isValidOwner(owner) {
		return fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	checks := []struct {
		field    string
		value    string
		maxBytes int
		required bool
	}{
		{"id", input.ID, maxIDLength, true},
		{"templateId", input.TemplateID, maxIDLength, true},
		{"templateHash", input.TemplateHash, maxIDLength, false},
		{"resolvedTemplateYaml", input.ResolvedTemplateYAML, maxYAMLBytes, true},
		{"initialEventId", input.InitialEventID, maxIDLength, true},
		{"initialPath", input.InitialPath, maxPathLength, true},
	}
	for _, c := range checks {
		if err := validateTextField(c.field, c.value, c.maxBytes, c.required); err != nil {
			return err
		}
	}
	if _, err := parseYAMLTitle(input.ResolvedTemplateYAML); err != nil {
		return err
	}
	if err := validateDurationMinutes(input.DurationMinutes); err != nil {
		return err
	}
	if err := validateTimestamp("startedAt", input.StartedAt); err != nil {
		return err
	}
	if input.InitialTimestamp != nil && !input.InitialTimestamp.IsZero() {
		if err := validateTimestamp("initialTimestamp", *input.InitialTimestamp); err != nil {
			return err
		}
	}
	return nil
}

// GetRun returns the run projection with events strictly after sinceSeq and current serverTime.
func (s *Service) GetRun(ctx context.Context, owner model.Owner, runID string, sinceSeq int64) (model.RunSnapshot, error) {
	if !isValidOwner(owner) {
		return model.RunSnapshot{}, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", runID, maxIDLength, true); err != nil {
		return model.RunSnapshot{}, err
	}
	if sinceSeq < 0 {
		return model.RunSnapshot{}, fmt.Errorf("%w: sinceSeq must be non-negative", model.ErrInvalidInput)
	}
	snap, err := s.repo.GetRunSnapshot(ctx, owner, strings.TrimSpace(runID), sinceSeq)
	if err != nil {
		return model.RunSnapshot{}, err
	}
	if sinceSeq == 0 && len(snap.Events) > 0 {
		snap.Run.ActivePath = model.DeriveActivePath(snap.Events)
	}
	snap.ServerTime = s.ServerTime()
	return snap, nil
}

// GetRunByShareToken returns a read-only run snapshot without owner metadata.
func (s *Service) GetRunByShareToken(ctx context.Context, rawToken string, sinceSeq int64) (model.RunSnapshot, error) {
	token := strings.TrimSpace(rawToken)
	if len(token) < 16 {
		return model.RunSnapshot{}, fmt.Errorf("%w: invalid share token", model.ErrNotFound)
	}
	if sinceSeq < 0 {
		return model.RunSnapshot{}, fmt.Errorf("%w: sinceSeq must be non-negative", model.ErrInvalidInput)
	}
	snap, err := s.repo.GetRunByShareTokenHash(ctx, auth.HashToken(token), sinceSeq)
	if err != nil {
		return model.RunSnapshot{}, err
	}
	if sinceSeq == 0 && len(snap.Events) > 0 {
		snap.Run.ActivePath = model.DeriveActivePath(snap.Events)
	}
	snap.ServerTime = s.ServerTime()
	return snap, nil
}

// UpdateBounds updates run start time and duration without mutating timing events.
func (s *Service) UpdateBounds(ctx context.Context, owner model.Owner, input UpdateBoundsInput) (model.MeetingRun, error) {
	if !isValidOwner(owner) {
		return model.MeetingRun{}, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", input.RunID, maxIDLength, true); err != nil {
		return model.MeetingRun{}, err
	}
	if err := validateDurationMinutes(input.DurationMinutes); err != nil {
		return model.MeetingRun{}, err
	}
	if err := validateTimestamp("startedAt", input.StartedAt); err != nil {
		return model.MeetingRun{}, err
	}
	run, err := s.repo.UpdateRunBounds(ctx, owner, UpdateBoundsParams{
		RunID:           strings.TrimSpace(input.RunID),
		StartedAt:       input.StartedAt.UTC(),
		DurationMinutes: input.DurationMinutes,
		Now:             s.ServerTime(),
	})
	if err != nil {
		return model.MeetingRun{}, err
	}
	s.publishRunChange(ctx, run.ID, run.ChangeSeq)
	return run, nil
}

// AppendEvents appends timing events atomically with server-assigned monotonic seqs.
func (s *Service) AppendEvents(ctx context.Context, owner model.Owner, runID string, inputs []AppendEventInput) ([]model.TimingEvent, int64, error) {
	if !isValidOwner(owner) {
		return nil, 0, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", runID, maxIDLength, true); err != nil {
		return nil, 0, err
	}
	if len(inputs) == 0 {
		return nil, 0, fmt.Errorf("%w: events list cannot be empty", model.ErrInvalidInput)
	}
	if len(inputs) > maxBatchItems {
		return nil, 0, fmt.Errorf("%w: events batch exceeds %d items", model.ErrInvalidInput, maxBatchItems)
	}
	items := make([]EventBatchItem, 0, len(inputs))
	for _, ev := range inputs {
		item, err := validateEventInput(ev)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	trimmedRunID := strings.TrimSpace(runID)
	events, changeSeq, err := s.repo.AppendEvents(ctx, owner, trimmedRunID, items, s.ServerTime())
	if err != nil {
		return nil, 0, err
	}
	s.publishRunChange(ctx, trimmedRunID, changeSeq)
	return events, changeSeq, nil
}

func validateEventInput(ev AppendEventInput) (EventBatchItem, error) {
	if err := validateTextField("event.id", ev.ID, maxIDLength, true); err != nil {
		return EventBatchItem{}, err
	}
	if err := validateTextField("event.path", ev.Path, maxPathLength, true); err != nil {
		return EventBatchItem{}, err
	}
	if !isValidEventType(ev.EventType) {
		return EventBatchItem{}, fmt.Errorf("%w: invalid eventType %q", model.ErrInvalidInput, ev.EventType)
	}
	if err := validateTimestamp("event.timestamp", ev.Timestamp); err != nil {
		return EventBatchItem{}, err
	}
	return EventBatchItem{
		ID:        strings.TrimSpace(ev.ID),
		Path:      strings.TrimSpace(ev.Path),
		EventType: ev.EventType,
		Timestamp: ev.Timestamp.UTC(),
	}, nil
}

func isValidEventType(kind string) bool {
	switch kind {
	case model.EventActivated, model.EventDeactivated, model.EventCompleted, model.EventUncompleted:
		return true
	default:
		return false
	}
}

// UpsertNote writes a note only when it was based on the stored revision.
func (s *Service) UpsertNote(ctx context.Context, owner model.Owner, input UpsertNoteInput) (model.RunNote, int64, error) {
	if !isValidOwner(owner) {
		return model.RunNote{}, 0, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", input.RunID, maxIDLength, true); err != nil {
		return model.RunNote{}, 0, err
	}
	if err := validateTextField("noteId", input.NoteID, maxIDLength, true); err != nil {
		return model.RunNote{}, 0, err
	}
	if err := validateTextField("body", input.Body, maxNoteBodyBytes, false); err != nil {
		return model.RunNote{}, 0, err
	}
	if !isValidNoteKind(input.Kind) {
		return model.RunNote{}, 0, fmt.Errorf("%w: invalid note kind %q", model.ErrInvalidInput, input.Kind)
	}
	baseRevision, err := resolveBaseRevision(input.BaseRevision, input.Revision)
	if err != nil {
		return model.RunNote{}, 0, err
	}
	var path *string
	if input.Path != nil {
		if err := validateTextField("path", *input.Path, maxPathLength, false); err != nil {
			return model.RunNote{}, 0, err
		}
		trimmed := strings.TrimSpace(*input.Path)
		if trimmed != "" {
			path = &trimmed
		}
	}
	trimmedRunID := strings.TrimSpace(input.RunID)
	note, changeSeq, err := s.repo.UpsertNote(ctx, owner, UpsertNoteParams{
		ID:           strings.TrimSpace(input.NoteID),
		RunID:        trimmedRunID,
		Path:         path,
		Kind:         input.Kind,
		Body:         input.Body,
		BaseRevision: baseRevision,
		Now:          s.ServerTime(),
	})
	if err != nil {
		return model.RunNote{}, 0, err
	}
	s.publishRunChange(ctx, trimmedRunID, changeSeq)
	return note, changeSeq, nil
}

// resolveBaseRevision returns the revision a save was made against. A client that sends only its own
// next revision was editing the one before it.
func resolveBaseRevision(base *int64, revision int64) (int64, error) {
	if base != nil {
		if *base < 0 {
			return 0, fmt.Errorf("%w: baseRevision must be >= 0", model.ErrInvalidInput)
		}
		return *base, nil
	}
	if revision < 1 {
		return 0, fmt.Errorf("%w: baseRevision, or a revision >= 1, is required", model.ErrInvalidInput)
	}
	return revision - 1, nil
}

func isValidNoteKind(kind string) bool {
	switch kind {
	case model.NoteKindItem, model.NoteKindMeeting, model.NoteKindSpinOff:
		return true
	default:
		return false
	}
}

// UpsertRollCall writes roll call state only when it was based on the stored revision.
func (s *Service) UpsertRollCall(ctx context.Context, owner model.Owner, input UpsertRollCallInput) (model.RunRollCall, int64, error) {
	if !isValidOwner(owner) {
		return model.RunRollCall{}, 0, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", input.RunID, maxIDLength, true); err != nil {
		return model.RunRollCall{}, 0, err
	}
	baseRevision, err := resolveBaseRevision(input.BaseRevision, input.Revision)
	if err != nil {
		return model.RunRollCall{}, 0, err
	}
	if err := validateRollCallData(input.Data); err != nil {
		return model.RunRollCall{}, 0, err
	}
	trimmedRunID := strings.TrimSpace(input.RunID)
	rc, changeSeq, err := s.repo.UpsertRollCall(ctx, owner, UpsertRollCallParams{
		RunID:        trimmedRunID,
		Data:         normalizeRollCall(input.Data),
		BaseRevision: baseRevision,
		Now:          s.ServerTime(),
	})
	if err != nil {
		return model.RunRollCall{}, 0, err
	}
	s.publishRunChange(ctx, trimmedRunID, changeSeq)
	return rc, changeSeq, nil
}

func validateRollCallData(d model.RollCallData) error {
	for field, list := range map[string][]string{
		"rollCall.original":   d.Original,
		"rollCall.present":    d.Present,
		"rollCall.additional": d.Additional,
	} {
		if len(list) > maxParticipants {
			return fmt.Errorf("%w: %s exceeds %d entries", model.ErrInvalidInput, field, maxParticipants)
		}
		for _, name := range list {
			if err := validateTextField(field, name, maxParticipantLen, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func normalizeRollCall(d model.RollCallData) model.RollCallData {
	if d.Original == nil {
		d.Original = []string{}
	}
	if d.Present == nil {
		d.Present = []string{}
	}
	if d.Additional == nil {
		d.Additional = []string{}
	}
	return d
}

// UpdateRatings sets (1..10) or clears (nil) participant ratings on an open run.
func (s *Service) UpdateRatings(ctx context.Context, owner model.Owner, runID string, updates []model.RatingUpdate) ([]model.RunRating, int64, error) {
	if !isValidOwner(owner) {
		return nil, 0, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", runID, maxIDLength, true); err != nil {
		return nil, 0, err
	}
	if len(updates) == 0 {
		return nil, 0, fmt.Errorf("%w: ratings list cannot be empty", model.ErrInvalidInput)
	}
	if len(updates) > maxBatchItems {
		return nil, 0, fmt.Errorf("%w: ratings batch exceeds %d items", model.ErrInvalidInput, maxBatchItems)
	}
	cleaned := make([]model.RatingUpdate, 0, len(updates))
	for _, u := range updates {
		item, err := validateRatingUpdate(u)
		if err != nil {
			return nil, 0, err
		}
		cleaned = append(cleaned, item)
	}
	trimmedRunID := strings.TrimSpace(runID)
	ratings, changeSeq, err := s.repo.UpdateRatings(ctx, owner, trimmedRunID, cleaned, s.ServerTime())
	if err != nil {
		return nil, 0, err
	}
	s.publishRunChange(ctx, trimmedRunID, changeSeq)
	return ratings, changeSeq, nil
}

func validateRatingUpdate(u model.RatingUpdate) (model.RatingUpdate, error) {
	if err := validateTextField("rating.path", u.Path, maxPathLength, true); err != nil {
		return model.RatingUpdate{}, err
	}
	if err := validateTextField("rating.participant", u.Participant, maxParticipantLen, true); err != nil {
		return model.RatingUpdate{}, err
	}
	if u.Score != nil && (*u.Score < 1 || *u.Score > 10) {
		return model.RatingUpdate{}, fmt.Errorf("%w: rating score must be between 1 and 10", model.ErrInvalidInput)
	}
	return model.RatingUpdate{
		Path:        strings.TrimSpace(u.Path),
		Participant: strings.TrimSpace(u.Participant),
		Score:       u.Score,
	}, nil
}

// FinishRun idempotently marks a run completed and stores its finish summary.
func (s *Service) FinishRun(ctx context.Context, owner model.Owner, input FinishRunInput) (model.MeetingRun, bool, error) {
	if !isValidOwner(owner) {
		return model.MeetingRun{}, false, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", input.RunID, maxIDLength, true); err != nil {
		return model.MeetingRun{}, false, err
	}
	now := s.ServerTime()
	completedAt := now
	if input.CompletedAt != nil && !input.CompletedAt.IsZero() {
		if err := validateTimestamp("completedAt", *input.CompletedAt); err != nil {
			return model.MeetingRun{}, false, err
		}
		completedAt = input.CompletedAt.UTC()
	}
	summary := normalizeFinishSummary(input.Summary)
	if err := validateFinishSummary(summary); err != nil {
		return model.MeetingRun{}, false, err
	}
	run, didComplete, err := s.repo.FinishRun(ctx, owner, FinishRunParams{
		RunID:       strings.TrimSpace(input.RunID),
		CompletedAt: completedAt,
		Summary:     summary,
		Now:         now,
	})
	if err != nil {
		return model.MeetingRun{}, false, err
	}
	if didComplete {
		s.publishRunChange(ctx, run.ID, run.ChangeSeq)
	}
	return run, didComplete, nil
}

func validateFinishSummary(s model.FinishSummary) error {
	if s.ActualDurationSeconds < 0 {
		return fmt.Errorf("%w: actualDurationSeconds cannot be negative", model.ErrInvalidInput)
	}
	for k, v := range s.SectionElapsedSeconds {
		if err := validateTextField("sectionElapsedSeconds key", k, maxPathLength, true); err != nil {
			return err
		}
		if v < 0 {
			return fmt.Errorf("%w: sectionElapsedSeconds cannot be negative", model.ErrInvalidInput)
		}
	}
	for k, v := range s.LeafElapsedSeconds {
		if err := validateTextField("leafElapsedSeconds key", k, maxPathLength, true); err != nil {
			return err
		}
		if v < 0 {
			return fmt.Errorf("%w: leafElapsedSeconds cannot be negative", model.ErrInvalidInput)
		}
	}
	return nil
}

func normalizeFinishSummary(s model.FinishSummary) model.FinishSummary {
	if s.SectionElapsedSeconds == nil {
		s.SectionElapsedSeconds = map[string]int64{}
	}
	if s.LeafElapsedSeconds == nil {
		s.LeafElapsedSeconds = map[string]int64{}
	}
	return s
}

// CreateShareLink returns the existing active read-only share token or mints one if absent.
func (s *Service) CreateShareLink(ctx context.Context, owner model.Owner, runID string) (string, error) {
	return s.ensureShareLink(ctx, owner, runID, false)
}

// RotateShareLink mints a fresh read-only share token, replacing and invalidating any existing token.
func (s *Service) RotateShareLink(ctx context.Context, owner model.Owner, runID string) (string, error) {
	return s.ensureShareLink(ctx, owner, runID, true)
}

func (s *Service) ensureShareLink(ctx context.Context, owner model.Owner, runID string, rotate bool) (string, error) {
	if !isValidOwner(owner) {
		return "", fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", runID, maxIDLength, true); err != nil {
		return "", err
	}
	token, err := auth.GenerateToken()
	if err != nil {
		return "", err
	}
	return s.repo.EnsureShareToken(ctx, owner, strings.TrimSpace(runID), token, auth.HashToken(token), rotate, s.ServerTime())
}

// CreateRunRealtimeGrant verifies owner access to runID and mints a listen-only realtime grant.
func (s *Service) CreateRunRealtimeGrant(ctx context.Context, owner model.Owner, runID string) (model.RealtimeGrant, error) {
	snap, err := s.GetRun(ctx, owner, runID, 0)
	if err != nil {
		return model.RealtimeGrant{}, err
	}
	return s.publisher.CreateRunGrant(ctx, snap.Run.ID)
}

// CreateSharedRunRealtimeGrant verifies a read-only share token and mints a listen-only realtime grant.
func (s *Service) CreateSharedRunRealtimeGrant(ctx context.Context, shareToken string) (model.RealtimeGrant, error) {
	snap, err := s.GetRunByShareToken(ctx, shareToken, 0)
	if err != nil {
		return model.RealtimeGrant{}, err
	}
	return s.publisher.CreateRunGrant(ctx, snap.Run.ID)
}

// DeleteRun removes a run and all dependent records in one transaction and notifies realtime listeners.
func (s *Service) DeleteRun(ctx context.Context, owner model.Owner, runID string) error {
	if !isValidOwner(owner) {
		return fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	if err := validateTextField("runId", runID, maxIDLength, true); err != nil {
		return err
	}
	trimmedRunID := strings.TrimSpace(runID)
	nextRev, err := s.repo.DeleteRun(ctx, owner, trimmedRunID, s.ServerTime())
	if err != nil {
		return err
	}
	s.publishRunChange(ctx, trimmedRunID, nextRev)
	return nil
}
