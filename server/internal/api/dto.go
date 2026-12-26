package api

import (
	"time"

	"github.com/haakco/done-when-app/server/internal/model"
)

// ErrorResponse is the standard JSON error envelope.
type ErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// StatusResponse is returned by /healthz and /readyz.
type StatusResponse struct {
	Status     string    `json:"status"`
	ServerTime time.Time `json:"serverTime"`
}

// OwnerLinkResponse returns a newly minted owner-link capability token.
type OwnerLinkResponse struct {
	OwnerToken string    `json:"ownerToken"`
	ServerTime time.Time `json:"serverTime"`
}

// ClaimOwnerLinkResponse summarizes records transferred during claim.
type ClaimOwnerLinkResponse struct {
	Result     model.ClaimResult `json:"result"`
	ServerTime time.Time         `json:"serverTime"`
}

// MeetingTypeListResponse wraps meeting type summaries with serverTime.
type MeetingTypeListResponse struct {
	Types      []model.MeetingTypeSummary `json:"types"`
	Limit      int                        `json:"limit,omitempty"`
	Offset     int                        `json:"offset,omitempty"`
	ServerTime time.Time                  `json:"serverTime"`
}

// MeetingTypeResponse wraps a single meeting type with serverTime.
type MeetingTypeResponse struct {
	Type       model.MeetingType `json:"type"`
	ServerTime time.Time         `json:"serverTime"`
}

// SaveMeetingTypeRequest is the body for PUT /api/v1/meeting-types/{id}.
type SaveMeetingTypeRequest struct {
	Title             string     `json:"title"`
	YAMLContent       string     `json:"yamlContent"`
	ExpectedVersion   *int       `json:"expectedVersion,omitempty"`
	ExpectedUpdatedAt *time.Time `json:"expectedUpdatedAt,omitempty"`
}

// MeetingTypeConflictResponse is returned with 409 Conflict when an optimistic concurrency guard fails.
type MeetingTypeConflictResponse struct {
	Error      string             `json:"error"`
	Message    string             `json:"message"`
	Type       *model.MeetingType `json:"type,omitempty"`
	ServerTime time.Time          `json:"serverTime"`
}

// ImportMeetingTypeItem defines one entry in POST /api/v1/meeting-types/import.
type ImportMeetingTypeItem struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	YAMLContent string `json:"yamlContent"`
}

// ImportMeetingTypesRequest wraps one or more meeting types to import.
type ImportMeetingTypesRequest struct {
	Items []ImportMeetingTypeItem `json:"items"`
}

// ImportMeetingTypesResponse returns imported meeting types with serverTime.
type ImportMeetingTypesResponse struct {
	Types      []model.MeetingType `json:"types"`
	ServerTime time.Time           `json:"serverTime"`
}

// CreateRunRequest is the body for POST /api/v1/meeting-runs.
type CreateRunRequest struct {
	ID                   string     `json:"id"`
	TemplateID           string     `json:"templateId"`
	TemplateHash         string     `json:"templateHash"`
	ResolvedTemplateYAML string     `json:"resolvedTemplateYaml"`
	StartedAt            time.Time  `json:"startedAt"`
	DurationMinutes      int        `json:"durationMinutes"`
	InitialEventID       string     `json:"initialEventId"`
	InitialPath          string     `json:"initialPath"`
	InitialTimestamp     *time.Time `json:"initialTimestamp,omitempty"`
}

// CreateRunResponse returns the created run and its initial activated event.
type CreateRunResponse struct {
	Run        model.MeetingRun    `json:"run"`
	Events     []model.TimingEvent `json:"events"`
	ServerTime time.Time           `json:"serverTime"`
}

// UpdateBoundsRequest is the body for PATCH /api/v1/meeting-runs/{id}/bounds.
type UpdateBoundsRequest struct {
	StartedAt       time.Time `json:"startedAt"`
	DurationMinutes int       `json:"durationMinutes"`
}

// RunResponse wraps a MeetingRun with serverTime.
type RunResponse struct {
	Run        model.MeetingRun `json:"run"`
	ServerTime time.Time        `json:"serverTime"`
}

// AppendEventItem represents one timing event in POST /api/v1/meeting-runs/{id}/events.
type AppendEventItem struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	EventType string    `json:"eventType"`
	Timestamp time.Time `json:"timestamp"`
}

// AppendEventsRequest wraps a batch of timing events.
type AppendEventsRequest struct {
	Events []AppendEventItem `json:"events"`
}

// AppendEventsResponse returns persisted events with assigned seqs and the run's changeSeq.
type AppendEventsResponse struct {
	Events     []model.TimingEvent `json:"events"`
	ChangeSeq  int64               `json:"changeSeq"`
	ServerTime time.Time           `json:"serverTime"`
}

// UpsertNoteRequest is the body for PUT /api/v1/meeting-runs/{id}/notes/{noteId}.
type UpsertNoteRequest struct {
	Path *string `json:"path,omitempty"`
	Kind string  `json:"kind"`
	Body string  `json:"body"`
	// BaseRevision is the revision the client last received; the server assigns the next one.
	BaseRevision *int64 `json:"baseRevision,omitempty"`
	Revision     int64  `json:"revision,omitempty"`
}

// NoteResponse returns the authoritative stored note and run changeSeq.
type NoteResponse struct {
	Note       model.RunNote `json:"note"`
	ChangeSeq  int64         `json:"changeSeq"`
	ServerTime time.Time     `json:"serverTime"`
}

// NoteConflictResponse is returned with 409 Conflict when a note save was not based on the stored revision.
type NoteConflictResponse struct {
	Error      string        `json:"error"`
	Message    string        `json:"message"`
	Note       model.RunNote `json:"note"`
	ChangeSeq  int64         `json:"changeSeq"`
	ServerTime time.Time     `json:"serverTime"`
}

// UpsertRollCallRequest is the body for PUT /api/v1/meeting-runs/{id}/roll-call.
type UpsertRollCallRequest struct {
	Data model.RollCallData `json:"data"`
	// BaseRevision is the revision the client last received; the server assigns the next one.
	BaseRevision *int64 `json:"baseRevision,omitempty"`
	Revision     int64  `json:"revision,omitempty"`
}

// RollCallResponse returns the authoritative stored roll call and run changeSeq.
type RollCallResponse struct {
	RollCall   model.RunRollCall `json:"rollCall"`
	ChangeSeq  int64             `json:"changeSeq"`
	ServerTime time.Time         `json:"serverTime"`
}

// RollCallConflictResponse is returned with 409 Conflict when a roll call save was not based on the stored revision.
type RollCallConflictResponse struct {
	Error      string            `json:"error"`
	Message    string            `json:"message"`
	RollCall   model.RunRollCall `json:"rollCall"`
	ChangeSeq  int64             `json:"changeSeq"`
	ServerTime time.Time         `json:"serverTime"`
}

// UpdateRatingsRequest is the body for PUT /api/v1/meeting-runs/{id}/ratings.
type UpdateRatingsRequest struct {
	Ratings []model.RatingUpdate `json:"ratings"`
}

// RatingsResponse returns current ratings for the run and changeSeq.
type RatingsResponse struct {
	Ratings    []model.RunRating `json:"ratings"`
	ChangeSeq  int64             `json:"changeSeq"`
	ServerTime time.Time         `json:"serverTime"`
}

// FinishRunRequest is the body for POST /api/v1/meeting-runs/{id}/finish.
type FinishRunRequest struct {
	CompletedAt *time.Time          `json:"completedAt,omitempty"`
	Summary     model.FinishSummary `json:"summary"`
}

// FinishRunResponse returns the finished run and whether this request transitioned it.
type FinishRunResponse struct {
	Run         model.MeetingRun `json:"run"`
	DidComplete bool             `json:"didComplete"`
	ServerTime  time.Time        `json:"serverTime"`
}

// ShareLinkResponse returns a newly minted read-only share token once.
type ShareLinkResponse struct {
	RunID      string    `json:"runId"`
	ShareToken string    `json:"shareToken"`
	ServerTime time.Time `json:"serverTime"`
}

// RealtimeGrantResponse returns a short-lived listen-only token for a run channel.
type RealtimeGrantResponse struct {
	Channel    string    `json:"channel"`
	Token      string    `json:"token"`
	ExpiresAt  time.Time `json:"expiresAt"`
	ServerTime time.Time `json:"serverTime"`
}
