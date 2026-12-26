package service

import (
	"context"
	"time"

	"github.com/haakco/done-when-app/server/internal/model"
)

// CreateRunParams holds validated inputs passed to Repository.CreateRun.
type CreateRunParams struct {
	Run          model.MeetingRun
	InitialEvent model.TimingEvent
}

// UpdateBoundsParams holds validated inputs passed to Repository.UpdateRunBounds.
type UpdateBoundsParams struct {
	RunID           string
	StartedAt       time.Time
	DurationMinutes int
	Now             time.Time
}

// EventBatchItem holds one validated event input for atomic insertion.
type EventBatchItem struct {
	ID        string
	Path      string
	EventType string
	Timestamp time.Time
}

// UpsertNoteParams holds validated inputs for revision-guarded note writes.
type UpsertNoteParams struct {
	ID    string
	RunID string
	Path  *string
	Kind  string
	Body  string
	// BaseRevision is the stored revision the client last saw; 0 means none existed.
	BaseRevision int64
	Now          time.Time
}

// UpsertRollCallParams holds validated inputs for revision-guarded roll call writes.
type UpsertRollCallParams struct {
	RunID string
	Data  model.RollCallData
	// BaseRevision is the stored revision the client last saw; 0 means none existed.
	BaseRevision int64
	Now          time.Time
}

// FinishRunParams holds validated inputs for idempotently finishing a run.
type FinishRunParams struct {
	RunID       string
	CompletedAt time.Time
	Summary     model.FinishSummary
	Now         time.Time
}

// LibraryData holds raw owner-scoped records used to assemble LibraryView.
type LibraryData struct {
	LatestRunID *string
	CurrentRun  *model.MeetingRun
	Types       []model.MeetingType
	Runs        []model.MeetingRun
}

// ClaimedRunChange identifies an active run moved during owner-link claim for realtime broadcast.
type ClaimedRunChange struct {
	RunID     string
	ChangeSeq int64
}

// ClaimOutcome pairs the public ClaimResult with claimed active runs needing realtime updates.
type ClaimOutcome struct {
	Result     model.ClaimResult
	ActiveRuns []ClaimedRunChange
}

// Repository defines the persistence boundary implemented by PostgreSQL store and unit-test fakes.
type Repository interface {
	ListMeetingTypes(ctx context.Context, owner model.Owner, page model.PageParams) ([]model.MeetingTypeSummary, error)
	GetMeetingType(ctx context.Context, owner model.Owner, id string) (model.MeetingType, error)
	SaveMeetingType(ctx context.Context, owner model.Owner, mt model.MeetingType, now time.Time) (model.MeetingType, error)
	DeleteMeetingType(ctx context.Context, owner model.Owner, id string, now time.Time) error

	CreateRun(ctx context.Context, owner model.Owner, params CreateRunParams) (model.MeetingRun, []model.TimingEvent, error)
	GetRunSnapshot(ctx context.Context, owner model.Owner, runID string, sinceSeq int64) (model.RunSnapshot, error)
	GetRunByShareTokenHash(ctx context.Context, tokenHash string, sinceSeq int64) (model.RunSnapshot, error)
	UpdateRunBounds(ctx context.Context, owner model.Owner, params UpdateBoundsParams) (model.MeetingRun, error)
	AppendEvents(ctx context.Context, owner model.Owner, runID string, events []EventBatchItem, now time.Time) ([]model.TimingEvent, int64, error)
	UpsertNote(ctx context.Context, owner model.Owner, params UpsertNoteParams) (model.RunNote, int64, error)
	UpsertRollCall(ctx context.Context, owner model.Owner, params UpsertRollCallParams) (model.RunRollCall, int64, error)
	UpdateRatings(ctx context.Context, owner model.Owner, runID string, updates []model.RatingUpdate, now time.Time) ([]model.RunRating, int64, error)
	FinishRun(ctx context.Context, owner model.Owner, params FinishRunParams) (model.MeetingRun, bool, error)
	EnsureShareToken(ctx context.Context, owner model.Owner, runID, token, tokenHash string, rotate bool, now time.Time) (string, error)
	DeleteRun(ctx context.Context, owner model.Owner, runID string, now time.Time) (int64, error)

	LoadLibraryData(ctx context.Context, owner model.Owner, page model.PageParams) (LibraryData, error)
	ClaimOwnerLink(ctx context.Context, linkOwner, accountOwner model.Owner, now time.Time) (ClaimOutcome, error)
}
