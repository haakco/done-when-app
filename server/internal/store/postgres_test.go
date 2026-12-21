package store_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
	"github.com/haakco/done-when-app/server/migrations"
)

func openTestStore(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping test postgres: %v", err)
	}
	now := time.Now().UTC()
	applied1, err := migrations.Apply(ctx, pool, now)
	if err != nil {
		t.Fatalf("apply migrations first pass: %v", err)
	}
	applied2, err := migrations.Apply(ctx, pool, now)
	if err != nil {
		t.Fatalf("apply migrations idempotent pass: %v", err)
	}
	if applied2 != 0 {
		t.Fatalf("expected 0 migrations on second pass, got %d (first=%d)", applied2, applied1)
	}
	return store.New(pool), pool
}

func TestPostgresTenantIsolationAndLifecycle(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	suffix := uuid.NewString()[:8]
	acctA := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|acct-a-" + suffix}
	acctB := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|acct-b-" + suffix}
	linkA := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("owner-link-a-" + suffix)}
	linkB := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("owner-link-b-" + suffix)}

	// Meeting type CRUD + versioning.
	mt1, err := st.SaveMeetingType(ctx, acctA, model.MeetingType{
		ID: "daily-" + suffix, Title: "Daily", YAMLContent: "title: Daily\n", ContentHash: "h1",
	}, now)
	if err != nil || mt1.Version != 1 {
		t.Fatalf("save type v1: %+v err=%v", mt1, err)
	}
	if _, err := st.GetMeetingType(ctx, acctB, mt1.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("expected acctB refused on acctA type, got %v", err)
	}
	if _, err := st.GetMeetingType(ctx, linkA, mt1.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("expected linkA refused on acctA type, got %v", err)
	}

	// Create two runs for acctA so we can verify latest_run_id stays NULL after deleting latest.
	r1ID := "r1-" + suffix
	r2ID := "r2-" + suffix
	for i, id := range []string{r1ID, r2ID} {
		_, _, err := st.CreateRun(ctx, acctA, service.CreateRunParams{
			Run: model.MeetingRun{
				ID: id, TemplateID: mt1.ID, TemplateHash: "h1", ResolvedTemplateYAML: "title: Daily\n",
				StartedAt: now.Add(time.Duration(i) * time.Minute), DurationMinutes: 15, ChangeSeq: 1,
				CreatedAt: now, UpdatedAt: now,
			},
			InitialEvent: model.TimingEvent{
				ID: "init-" + id, RunID: id, Seq: 1, Path: "s/a", EventType: model.EventActivated,
				Timestamp: now, CreatedAt: now,
			},
		})
		if err != nil {
			t.Fatalf("create run %s: %v", id, err)
		}
	}

	// Cross-owner run read/write MUST fail with ErrNotFound.
	if _, err := st.GetRunSnapshot(ctx, acctB, r2ID, 0); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("acctB read acctA run: got %v", err)
	}
	if _, err := st.GetRunSnapshot(ctx, linkB, r2ID, 0); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("linkB read acctA run: got %v", err)
	}
	if _, _, err := st.AppendEvents(ctx, acctB, r2ID, []service.EventBatchItem{{ID: "bad-" + suffix, Path: "s/a", EventType: model.EventCompleted, Timestamp: now}}, now); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("acctB append to acctA run: got %v", err)
	}

	// Concurrent event batch appends must produce unique monotonic seqs without conflict.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for g := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			evID := "ev-" + suffix + "-" + string(rune('a'+idx))
			_, _, err := st.AppendEvents(ctx, acctA, r2ID, []service.EventBatchItem{
				{ID: evID, Path: "s/a", EventType: model.EventActivated, Timestamp: now},
			}, now)
			errs <- err
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent append failed: %v", err)
		}
	}
	snap, err := st.GetRunSnapshot(ctx, acctA, r2ID, 0)
	if err != nil || len(snap.Events) != 5 {
		t.Fatalf("expected 5 events after concurrent append, got %d err=%v", len(snap.Events), err)
	}
	for i, ev := range snap.Events {
		if ev.Seq != int64(i+1) {
			t.Fatalf("expected seq %d, got %d", i+1, ev.Seq)
		}
	}

	// Cross-run event ID reuse must be refused with ErrConflict.
	if _, _, err := st.AppendEvents(ctx, acctA, r1ID, []service.EventBatchItem{
		{ID: snap.Events[1].ID, Path: "s/a", EventType: model.EventActivated, Timestamp: now},
	}, now); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on cross-run event id, got %v", err)
	}

	// Share-token lookup works without owner scope.
	shareHash := auth.HashToken("share-token-" + suffix)
	if err := st.SetShareTokenHash(ctx, acctA, r2ID, shareHash, now); err != nil {
		t.Fatalf("set share token: %v", err)
	}
	shared, err := st.GetRunByShareTokenHash(ctx, shareHash, 2)
	if err != nil || shared.Run.ID != r2ID || len(shared.Events) != 3 {
		t.Fatalf("unexpected shared run snapshot: id=%s events=%d err=%v", shared.Run.ID, len(shared.Events), err)
	}

	// Revision-guarded note and roll-call writes.
	n1, _, err := st.UpsertNote(ctx, acctA, service.UpsertNoteParams{ID: "n-" + suffix, RunID: r2ID, Kind: model.NoteKindItem, Body: "v2", Revision: 2, Now: now})
	if err != nil || n1.Body != "v2" {
		t.Fatalf("insert note v2: %+v err=%v", n1, err)
	}
	nOld, _, err := st.UpsertNote(ctx, acctA, service.UpsertNoteParams{ID: "n-" + suffix, RunID: r2ID, Kind: model.NoteKindItem, Body: "v1", Revision: 1, Now: now})
	if err != nil || nOld.Body != "v2" {
		t.Fatalf("stale note overwrote v2: %+v err=%v", nOld, err)
	}

	// Ratings set & clear.
	score := 9
	ratings, _, err := st.UpdateRatings(ctx, acctA, r2ID, []model.RatingUpdate{{Path: "close/rate", Participant: "Alex", Score: &score}}, now)
	if err != nil || len(ratings) != 1 || ratings[0].Score != 9 {
		t.Fatalf("set rating: %+v err=%v", ratings, err)
	}
	ratings, _, err = st.UpdateRatings(ctx, acctA, r2ID, []model.RatingUpdate{{Path: "close/rate", Participant: "Alex", Score: nil}}, now)
	if err != nil || len(ratings) != 0 {
		t.Fatalf("clear rating: %+v err=%v", ratings, err)
	}

	// Finish idempotent & rejects mutation.
	if _, did, err := st.FinishRun(ctx, acctA, service.FinishRunParams{RunID: r2ID, CompletedAt: now, Summary: model.FinishSummary{ActualDurationSeconds: 120}, Now: now}); err != nil || !did {
		t.Fatalf("finish run: did=%v err=%v", did, err)
	}
	if _, err := st.UpdateRunBounds(ctx, acctA, service.UpdateBoundsParams{RunID: r2ID, StartedAt: now, DurationMinutes: 20, Now: now}); !errors.Is(err, model.ErrRunFinished) {
		t.Fatalf("expected ErrRunFinished, got %v", err)
	}

	// Delete latest run -> latest_run_id becomes NULL (does NOT resurrect r1ID).
	if err := st.DeleteRun(ctx, acctA, r2ID, now); err != nil {
		t.Fatalf("delete latest run: %v", err)
	}
	lib, err := st.LoadLibraryData(ctx, acctA)
	if err != nil || lib.LatestRunID != nil {
		t.Fatalf("expected LatestRunID nil after deleting latest, got %v err=%v", lib.LatestRunID, err)
	}
}

func TestPostgresClaimOwnerLink(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)

	suffix := uuid.NewString()[:8]
	link := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("claim-link-" + suffix)}
	acct := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|claim-acct-" + suffix}

	// Shared colliding type id ("standup-"+suffix) plus unique link type ("retro-"+suffix).
	sharedID := "standup-" + suffix
	uniqueID := "retro-" + suffix
	if _, err := st.SaveMeetingType(ctx, acct, model.MeetingType{ID: sharedID, Title: "Acct Standup", YAMLContent: "title: Acct Standup\n", ContentHash: "ah1"}, now); err != nil {
		t.Fatalf("save acct shared type: %v", err)
	}
	if _, err := st.SaveMeetingType(ctx, link, model.MeetingType{ID: sharedID, Title: "Link Standup", YAMLContent: "title: Link Standup\n", ContentHash: "lh1"}, now); err != nil {
		t.Fatalf("save link shared type: %v", err)
	}
	if _, err := st.SaveMeetingType(ctx, link, model.MeetingType{ID: uniqueID, Title: "Link Retro", YAMLContent: "title: Link Retro\n", ContentHash: "lr1"}, now); err != nil {
		t.Fatalf("save link unique type: %v", err)
	}
	runID := "claim-run-" + suffix
	if _, _, err := st.CreateRun(ctx, link, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: runID, TemplateID: uniqueID, TemplateHash: "lr1", ResolvedTemplateYAML: "title: Link Retro\n",
			StartedAt: now, DurationMinutes: 30, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: "init-" + runID, RunID: runID, Seq: 1, Path: "s/a", EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	}); err != nil {
		t.Fatalf("create link run: %v", err)
	}

	res, err := st.ClaimOwnerLink(ctx, link, acct, now)
	if err != nil {
		t.Fatalf("claim owner link: %v", err)
	}
	if res.MovedTypes != 1 || res.SkippedConflictTypes != 1 || res.MovedRuns != 1 || !res.UpdatedSessionState {
		t.Fatalf("unexpected claim result: %+v", res)
	}

	// Account keeps its own standup, gains retro & run, and link now owns nothing.
	kept, err := st.GetMeetingType(ctx, acct, sharedID)
	if err != nil || kept.Title != "Acct Standup" {
		t.Fatalf("account standup should be preserved: %+v err=%v", kept, err)
	}
	if _, err := st.GetMeetingType(ctx, acct, uniqueID); err != nil {
		t.Fatalf("account should now own retro: %v", err)
	}
	if _, err := st.GetRunSnapshot(ctx, acct, runID, 0); err != nil {
		t.Fatalf("account should now own claimed run: %v", err)
	}
	if _, err := st.GetRunSnapshot(ctx, link, runID, 0); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("link should no longer own run, got %v", err)
	}
}
