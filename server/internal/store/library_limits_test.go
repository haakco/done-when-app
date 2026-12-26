package store_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
)

func TestLibraryLeavesTemplateTextInTheDatabase(t *testing.T) {
	st, _ := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	owner, runID := createRevisionRun(t, st, now)
	if _, err := st.SaveMeetingType(t.Context(), owner, model.MeetingType{ID: "t", Title: "T", YAMLContent: "title: T\n", ContentHash: "h"}, now); err != nil {
		t.Fatal(err)
	}
	lib, err := st.LoadLibraryData(t.Context(), owner, model.PageParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.Types) != 1 || lib.Types[0].Title != "T" || lib.Types[0].YAMLContent != "" {
		t.Fatalf("types must load without their YAML, got %+v", lib.Types)
	}
	if len(lib.Runs) != 1 || lib.Runs[0].ID != runID || lib.Runs[0].ResolvedTemplateYAML != "" {
		t.Fatalf("runs must load without their YAML, got %+v", lib.Runs)
	}
}

func TestRenamedClaimedTypeKeepsAUsableID(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	link := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken(uuid.NewString())}
	account := model.Owner{Kind: model.OwnerKindAccount, ID: uuid.NewString()}
	id := strings.Repeat("é", 128)
	for _, owner := range []model.Owner{link, account} {
		if _, err := st.SaveMeetingType(ctx, owner, model.MeetingType{ID: id, Title: owner.Kind, YAMLContent: "title: T\n", ContentHash: "h"}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.ClaimOwnerLink(ctx, link, account, now); err != nil {
		t.Fatal(err)
	}
	types, err := st.ListMeetingTypes(ctx, account, model.PageParams{})
	if err != nil || len(types) != 2 {
		t.Fatalf("want both types, got %d (%v)", len(types), err)
	}
	for _, mt := range types {
		if len(mt.ID) > model.MaxIDLength || !utf8.ValidString(mt.ID) {
			t.Fatalf("unusable type id of %d bytes: %q", len(mt.ID), mt.ID)
		}
	}
}

func TestRunEventsAndNotesAreCapped(t *testing.T) {
	st, pool := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	owner, runID := createRevisionRun(t, st, now)
	event := func(i int) service.EventBatchItem {
		return service.EventBatchItem{ID: fmt.Sprintf("%s-%d", runID, i), Path: "a/b", EventType: model.EventActivated, Timestamp: now}
	}
	// The run starts with one event.
	if _, err := pool.Exec(ctx, `
		INSERT INTO meeting_timing_events (id, run_id, seq, path, event_type, timestamp, created_at)
		SELECT $1 || '-' || n, $1, n + 1, 'a/b', 'activated', $3, $3 FROM generate_series(1, $2::int) n
	`, runID, store.MaxEventsPerRun-1, now); err != nil {
		t.Fatalf("fill events: %v", err)
	}
	if _, _, err := st.AppendEvents(ctx, owner, runID, []service.EventBatchItem{event(1)}, now); err != nil {
		t.Fatalf("retry at the limit must succeed: %v", err)
	}
	if _, _, err := st.AppendEvents(ctx, owner, runID, []service.EventBatchItem{event(-1)}, now); !errors.Is(err, model.ErrLimitReached) {
		t.Fatalf("want ErrLimitReached for one event too many, got %v", err)
	}

	save := func(id string, baseRevision int64, body string) error {
		_, _, err := st.UpsertNote(ctx, owner, service.UpsertNoteParams{ID: id, RunID: runID, Kind: "item", Body: body, BaseRevision: baseRevision, Now: now})
		return err
	}
	for i := range store.MaxNotesPerRun {
		if err := save(fmt.Sprintf("n%d", i), 0, "x"); err != nil {
			t.Fatalf("note %d: %v", i, err)
		}
	}
	if err := save("n0", 1, "changed"); err != nil {
		t.Fatalf("editing at the limit must succeed: %v", err)
	}
	if err := save("extra", 0, "x"); !errors.Is(err, model.ErrLimitReached) {
		t.Fatalf("want ErrLimitReached for one note too many, got %v", err)
	}
}
