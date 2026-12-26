package model

import "time"

// MaxIDLength is the longest ID in bytes that requests may use.
const MaxIDLength = 256

// OwnerKind enumerates valid owner scopes for meeting records.
const (
	OwnerKindAccount = "account"
	OwnerKindLink    = "link"
)

// TimingEventType enumerates valid append-only timing event types.
const (
	EventActivated   = "activated"
	EventDeactivated = "deactivated"
	EventCompleted   = "completed"
	EventUncompleted = "uncompleted"
)

// NoteKind enumerates valid meeting run note kinds.
const (
	NoteKindItem    = "item"
	NoteKindMeeting = "meeting"
	NoteKindSpinOff = "spin-off"
)

// Default and maximum paging bounds for list endpoints.
const (
	DefaultPageLimit = 100
	MaxPageLimit     = 200
)

// PageParams defines bounded offset pagination parameters for list endpoints.
type PageParams struct {
	Limit  int
	Offset int
}

// DeriveActivePath replays ordered timing events (seq ASC) to find the currently active path.
// Returns nil when no item is active (for example after deactivation or completion of the active item).
func DeriveActivePath(events []TimingEvent) *string {
	var active *string
	for _, ev := range events {
		switch ev.EventType {
		case EventActivated:
			path := ev.Path
			active = &path
		case EventDeactivated, EventCompleted:
			if active != nil && *active == ev.Path {
				active = nil
			}
		}
	}
	return active
}

// Owner identifies the tenant boundary for every meeting query and write.
type Owner struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// MeetingType represents a reusable meeting agenda template owned by an account or link.
type MeetingType struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	YAMLContent string     `json:"yamlContent"`
	ContentHash string     `json:"contentHash"`
	Version     int        `json:"version"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	DeletedAt   *time.Time `json:"deletedAt,omitempty"`
}

// MeetingTypeSummary omits YAML content for list views.
type MeetingTypeSummary struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	ContentHash string    `json:"contentHash"`
	Version     int       `json:"version"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// FinishSummary stores client-computed elapsed seconds recorded when finishing a run.
type FinishSummary struct {
	ActualDurationSeconds int64            `json:"actualDurationSeconds"`
	SectionElapsedSeconds map[string]int64 `json:"sectionElapsedSeconds"`
	LeafElapsedSeconds    map[string]int64 `json:"leafElapsedSeconds"`
}

// MeetingRun represents one execution of a resolved meeting template.
type MeetingRun struct {
	ID                   string         `json:"id"`
	TemplateID           string         `json:"templateId"`
	TemplateHash         string         `json:"templateHash"`
	ResolvedTemplateYAML string         `json:"resolvedTemplateYaml"`
	StartedAt            time.Time      `json:"startedAt"`
	DurationMinutes      int            `json:"durationMinutes"`
	ActivePath           *string        `json:"activePath,omitempty"`
	CompletedAt          *time.Time     `json:"completedAt,omitempty"`
	ChangeSeq            int64          `json:"changeSeq"`
	FinishSummary        *FinishSummary `json:"finishSummary,omitempty"`
	CreatedAt            time.Time      `json:"createdAt"`
	UpdatedAt            time.Time      `json:"updatedAt"`
}

// TimingEvent represents one append-only state transition in a meeting run.
type TimingEvent struct {
	ID        string    `json:"id"`
	RunID     string    `json:"runId"`
	Seq       int64     `json:"seq"`
	Path      string    `json:"path"`
	EventType string    `json:"eventType"`
	Timestamp time.Time `json:"timestamp"`
	CreatedAt time.Time `json:"createdAt"`
}

// RunNote represents an item, meeting, or spin-off note with revision concurrency control.
type RunNote struct {
	ID        string    `json:"id"`
	RunID     string    `json:"runId"`
	Path      *string   `json:"path,omitempty"`
	Kind      string    `json:"kind"`
	Body      string    `json:"body"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// RollCallData captures attendance adjustments for a meeting run.
type RollCallData struct {
	Original   []string `json:"original"`
	Present    []string `json:"present"`
	Additional []string `json:"additional"`
}

// RunRollCall stores revisioned roll call state for a meeting run.
type RunRollCall struct {
	RunID     string       `json:"runId"`
	Data      RollCallData `json:"data"`
	Revision  int64        `json:"revision"`
	UpdatedAt time.Time    `json:"updatedAt"`
}

// RunRating stores a 1..10 score for a participant on a rating path.
type RunRating struct {
	RunID       string    `json:"runId"`
	Path        string    `json:"path"`
	Participant string    `json:"participant"`
	Score       int       `json:"score"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// RatingUpdate sets a rating score (1..10) or clears it when Score is nil.
type RatingUpdate struct {
	Path        string `json:"path"`
	Participant string `json:"participant"`
	Score       *int   `json:"score"`
}

// RunSnapshot is the full readable projection of a meeting run.
type RunSnapshot struct {
	Run        MeetingRun    `json:"run"`
	Events     []TimingEvent `json:"events"`
	Notes      []RunNote     `json:"notes"`
	RollCall   *RunRollCall  `json:"rollCall,omitempty"`
	Ratings    []RunRating   `json:"ratings"`
	ServerTime time.Time     `json:"serverTime"`
}

// RunSummary summarizes a run inside the library response.
type RunSummary struct {
	ID              string         `json:"id"`
	TemplateID      string         `json:"templateId"`
	TemplateHash    string         `json:"templateHash"`
	StartedAt       time.Time      `json:"startedAt"`
	DurationMinutes int            `json:"durationMinutes"`
	CompletedAt     *time.Time     `json:"completedAt,omitempty"`
	ChangeSeq       int64          `json:"changeSeq"`
	FinishSummary   *FinishSummary `json:"finishSummary,omitempty"`
}

// LibraryTypeSummary aggregates run counts and section averages for one meeting type.
type LibraryTypeSummary struct {
	ID                           string             `json:"id"`
	Title                        string             `json:"title"`
	Version                      int                `json:"version"`
	ContentHash                  string             `json:"contentHash"`
	Deleted                      bool               `json:"deleted"`
	RunCount                     int                `json:"runCount"`
	UnfinishedCount              int                `json:"unfinishedCount"`
	CompletedCount               int                `json:"completedCount"`
	AverageActualDurationSeconds *float64           `json:"averageActualDurationSeconds,omitempty"`
	AverageSectionElapsedSeconds map[string]float64 `json:"averageSectionElapsedSeconds"`
}

// LibraryView groups runs into Current / Unfinished / Completed and per-type averages.
type LibraryView struct {
	LatestRunID *string              `json:"latestRunId,omitempty"`
	Current     *RunSummary          `json:"current,omitempty"`
	Unfinished  []RunSummary         `json:"unfinished"`
	Completed   []RunSummary         `json:"completed"`
	Types       []LibraryTypeSummary `json:"types"`
	Limit       int                  `json:"limit,omitempty"`
	Offset      int                  `json:"offset,omitempty"`
	ServerTime  time.Time            `json:"serverTime"`
}

// ClaimResult summarizes records moved from an owner link to an authenticated account.
type ClaimResult struct {
	MovedTypes           int  `json:"movedTypes"`
	RenamedConflictTypes int  `json:"renamedConflictTypes,omitempty"`
	SkippedConflictTypes int  `json:"skippedConflictTypes"`
	MovedRuns            int  `json:"movedRuns"`
	UpdatedSessionState  bool `json:"updatedSessionState"`
}

// RealtimeGrant is a short-lived listen-only token scoped to one run channel.
type RealtimeGrant struct {
	Channel   string    `json:"channel"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}
