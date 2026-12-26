package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
)

func createRevisionRun(t *testing.T, st *store.Store, now time.Time) (model.Owner, string) {
	t.Helper()
	runID := "rev-" + uuid.NewString()
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: runID}
	path := "a/b"
	if _, _, err := st.CreateRun(t.Context(), owner, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: runID, TemplateID: "t", TemplateHash: "h", ResolvedTemplateYAML: "title: T\n",
			StartedAt: now, DurationMinutes: 15, ActivePath: &path, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: "init-" + runID, RunID: runID, Seq: 1, Path: path, EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	return owner, runID
}

// revisionStep saves body at revision and expects either a conflict or a stored row.
type revisionStep struct {
	body         string
	revision     int64
	conflict     bool
	wantRevision int64
	wantBody     string
}

var revisionSteps = []revisionStep{
	{"first", 5, true, 0, ""},         // a new row starts at 1
	{"first", 1, false, 1, "first"},   // new row
	{"first", 1, false, 1, "first"},   // safe retry
	{"first", 9, false, 1, "first"},   // identical content at any revision
	{"other", 1, true, 1, "first"},    // stale
	{"other", 3, true, 1, "first"},    // skips a revision it never saw
	{"second", 2, false, 2, "second"}, // current + 1
}

func TestNoteSaveRequiresNextRevision(t *testing.T) {
	st, _ := openTestStore(t)
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	owner, runID := createRevisionRun(t, st, now)
	for i, step := range revisionSteps {
		got, _, err := st.UpsertNote(t.Context(), owner, service.UpsertNoteParams{
			ID: "n", RunID: runID, Kind: model.NoteKindMeeting, Body: step.body, Revision: step.revision, Now: now,
		})
		var conflict *store.NoteConflictError
		if errors.As(err, &conflict) != step.conflict || (err != nil && !step.conflict) {
			t.Fatalf("step %d: err = %v, want conflict %t", i, err, step.conflict)
		}
		if step.conflict {
			got = conflict.Current
		}
		if got.Revision != step.wantRevision || got.Body != step.wantBody || got.ID != "n" {
			t.Fatalf("step %d: note = %+v, want revision %d body %q", i, got, step.wantRevision, step.wantBody)
		}
	}
}

func TestRollCallSaveRequiresNextRevision(t *testing.T) {
	st, _ := openTestStore(t)
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	owner, runID := createRevisionRun(t, st, now)
	for i, step := range revisionSteps {
		got, _, err := st.UpsertRollCall(t.Context(), owner, service.UpsertRollCallParams{
			RunID: runID, Data: model.RollCallData{Original: []string{}, Present: []string{step.body}, Additional: []string{}},
			Revision: step.revision, Now: now,
		})
		var conflict *store.RollCallConflictError
		if errors.As(err, &conflict) != step.conflict || (err != nil && !step.conflict) {
			t.Fatalf("step %d: err = %v, want conflict %t", i, err, step.conflict)
		}
		if step.conflict {
			got = conflict.Current
		}
		body := ""
		if len(got.Data.Present) == 1 {
			body = got.Data.Present[0]
		}
		if got.Revision != step.wantRevision || body != step.wantBody || got.Data.Present == nil {
			t.Fatalf("step %d: roll call = %+v, want revision %d body %q", i, got, step.wantRevision, step.wantBody)
		}
	}
}
