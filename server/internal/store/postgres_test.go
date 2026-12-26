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

	// Share-token lookup works without owner scope; EnsureShareToken reuses token until rotated.
	rawShareTok := "share-token-" + suffix
	shareHash := auth.HashToken(rawShareTok)
	gotTok1, err := st.EnsureShareToken(ctx, acctA, r2ID, rawShareTok, shareHash, false, now)
	if err != nil || gotTok1 != rawShareTok {
		t.Fatalf("set share token: got=%q err=%v", gotTok1, err)
	}
	altTok := "share-token-alt-" + suffix
	gotTok2, err := st.EnsureShareToken(ctx, acctA, r2ID, altTok, auth.HashToken(altTok), false, now)
	if err != nil || gotTok2 != rawShareTok {
		t.Fatalf("second non-rotate EnsureShareToken must reuse %q, got %q err=%v", rawShareTok, gotTok2, err)
	}
	shared, err := st.GetRunByShareTokenHash(ctx, shareHash, 2)
	if err != nil || shared.Run.ID != r2ID || len(shared.Events) != 3 {
		t.Fatalf("unexpected shared run snapshot: id=%s events=%d err=%v", shared.Run.ID, len(shared.Events), err)
	}
	rotatedTok := "share-token-rot-" + suffix
	gotRot, err := st.EnsureShareToken(ctx, acctA, r2ID, rotatedTok, auth.HashToken(rotatedTok), true, now)
	if err != nil || gotRot != rotatedTok {
		t.Fatalf("rotate share token: got=%q err=%v", gotRot, err)
	}
	if _, err := st.GetRunByShareTokenHash(ctx, shareHash, 0); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("old share hash must be invalidated after rotate, got %v", err)
	}

	// Revision-guarded note writes return *store.NoteConflictError on stale revisions.
	n1, _, err := st.UpsertNote(ctx, acctA, service.UpsertNoteParams{ID: "n-" + suffix, RunID: r2ID, Kind: model.NoteKindItem, Body: "v2", Revision: 1, Now: now})
	if err != nil || n1.Body != "v2" {
		t.Fatalf("insert note v2: %+v err=%v", n1, err)
	}
	_, _, err = st.UpsertNote(ctx, acctA, service.UpsertNoteParams{ID: "n-" + suffix, RunID: r2ID, Kind: model.NoteKindItem, Body: "v1", Revision: 1, Now: now})
	var noteConflict *store.NoteConflictError
	if !errors.As(err, &noteConflict) || !errors.Is(err, model.ErrConflict) || noteConflict.Current.Body != "v2" || noteConflict.Current.Revision != 1 {
		t.Fatalf("expected *store.NoteConflictError carrying v2, got err=%v", err)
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

	// Delete latest run -> latest_run_id becomes NULL (does NOT resurrect r1ID) and returns next revision.
	delRev, err := st.DeleteRun(ctx, acctA, r2ID, now)
	if err != nil || delRev <= 1 {
		t.Fatalf("delete latest run: rev=%d err=%v", delRev, err)
	}
	lib, err := st.LoadLibraryData(ctx, acctA, model.PageParams{})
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
	acctRunID := "acct-run-" + suffix
	if _, _, err := st.CreateRun(ctx, acct, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: acctRunID, TemplateID: sharedID, TemplateHash: "ah1", ResolvedTemplateYAML: "title: Acct Standup\n",
			StartedAt: now, DurationMinutes: 15, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: "init-" + acctRunID, RunID: acctRunID, Seq: 1, Path: "s/a", EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	}); err != nil {
		t.Fatalf("create acct run: %v", err)
	}
	linkClashRunID := "claim-clash-run-" + suffix
	if _, _, err := st.CreateRun(ctx, link, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: linkClashRunID, TemplateID: sharedID, TemplateHash: "lh1", ResolvedTemplateYAML: "title: Link Standup\n",
			StartedAt: now, DurationMinutes: 20, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: "init-" + linkClashRunID, RunID: linkClashRunID, Seq: 1, Path: "s/a", EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	}); err != nil {
		t.Fatalf("create link clash run: %v", err)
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

	outcome, err := st.ClaimOwnerLink(ctx, link, acct, now)
	if err != nil {
		t.Fatalf("claim owner link: %v", err)
	}
	res := outcome.Result
	if res.MovedTypes != 2 || res.RenamedConflictTypes != 1 || res.SkippedConflictTypes != 0 || res.MovedRuns != 2 {
		t.Fatalf("expected all 2 types moved (1 renamed) without dropping clash and 2 runs moved, got: %+v", res)
	}
	if len(outcome.ActiveRuns) != 2 {
		t.Fatalf("expected 2 active claimed runs for realtime broadcast, got %+v", outcome.ActiveRuns)
	}

	// Account keeps its own standup, keeps renamed link standup, gains retro & both runs.
	kept, err := st.GetMeetingType(ctx, acct, sharedID)
	if err != nil || kept.Title != "Acct Standup" {
		t.Fatalf("account standup should be preserved: %+v err=%v", kept, err)
	}
	if _, err := st.GetMeetingType(ctx, acct, uniqueID); err != nil {
		t.Fatalf("account should now own retro: %v", err)
	}
	allTypes, err := st.ListMeetingTypes(ctx, acct, model.PageParams{})
	if err != nil || len(allTypes) != 3 {
		t.Fatalf("expected 3 meeting types after non-destructive claim, got %d (%+v) err=%v", len(allTypes), allTypes, err)
	}
	var renamedID string
	for _, mt := range allTypes {
		if mt.Title == "Link Standup" {
			renamedID = mt.ID
		}
	}
	if renamedID == "" || renamedID == sharedID {
		t.Fatalf("expected clashing link standup preserved under new id, got %q in %+v", renamedID, allTypes)
	}
	acctSnap, err := st.GetRunSnapshot(ctx, acct, acctRunID, 0)
	if err != nil || acctSnap.Run.TemplateID != sharedID {
		t.Fatalf("account run template_id should remain %q, got %q err=%v", sharedID, acctSnap.Run.TemplateID, err)
	}
	clashSnap, err := st.GetRunSnapshot(ctx, acct, linkClashRunID, 0)
	if err != nil || clashSnap.Run.TemplateID != renamedID {
		t.Fatalf("claimed clash run template_id should be updated to %q, got %q err=%v", renamedID, clashSnap.Run.TemplateID, err)
	}
	if _, err := st.GetRunSnapshot(ctx, acct, runID, 0); err != nil {
		t.Fatalf("account should now own claimed run: %v", err)
	}
	if _, err := st.GetRunSnapshot(ctx, link, runID, 0); !errors.Is(err, store.ErrOwnerLinkClaimed) {
		t.Fatalf("claimed link should fail with ErrOwnerLinkClaimed, got %v", err)
	}
}

func TestPostgresNotesDoNotCollideAcrossRunsOrOwners(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	suffix := uuid.NewString()[:8]
	ownerA := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|notes-a-" + suffix}
	ownerB := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|notes-b-" + suffix}

	createRun := func(owner model.Owner, id string) {
		t.Helper()
		p := "check-in/alice"
		_, _, err := st.CreateRun(ctx, owner, service.CreateRunParams{
			Run: model.MeetingRun{
				ID: id, TemplateID: "daily", TemplateHash: "h1", ResolvedTemplateYAML: "title: Daily\n",
				StartedAt: now, DurationMinutes: 15, ActivePath: &p, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
			},
			InitialEvent: model.TimingEvent{
				ID: "init-" + id, RunID: id, Seq: 1, Path: p, EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
			},
		})
		if err != nil {
			t.Fatalf("create run %s: %v", id, err)
		}
	}

	runA1 := "notes-a1-" + suffix
	runA2 := "notes-a2-" + suffix
	runB1 := "notes-b1-" + suffix
	createRun(ownerA, runA1)
	createRun(ownerA, runA2)
	createRun(ownerB, runB1)

	path := "check-in"
	sharedNoteID := "note-check-in"

	nA1, _, err := st.UpsertNote(ctx, ownerA, service.UpsertNoteParams{
		ID: sharedNoteID, RunID: runA1, Path: &path, Kind: model.NoteKindItem, Body: "Owner A run 1", Revision: 1, Now: now,
	})
	if err != nil || nA1.Body != "Owner A run 1" {
		t.Fatalf("save note on runA1: %+v err=%v", nA1, err)
	}
	nA2, _, err := st.UpsertNote(ctx, ownerA, service.UpsertNoteParams{
		ID: sharedNoteID, RunID: runA2, Path: &path, Kind: model.NoteKindItem, Body: "Owner A run 2", Revision: 1, Now: now,
	})
	if err != nil || nA2.Body != "Owner A run 2" {
		t.Fatalf("save same note id on runA2: %+v err=%v", nA2, err)
	}
	nB1, _, err := st.UpsertNote(ctx, ownerB, service.UpsertNoteParams{
		ID: sharedNoteID, RunID: runB1, Path: &path, Kind: model.NoteKindItem, Body: "Owner B run 1", Revision: 1, Now: now,
	})
	if err != nil || nB1.Body != "Owner B run 1" {
		t.Fatalf("save same note id on runB1: %+v err=%v", nB1, err)
	}

	snapA1, err := st.GetRunSnapshot(ctx, ownerA, runA1, 0)
	if err != nil || len(snapA1.Notes) != 1 || snapA1.Notes[0].Body != "Owner A run 1" {
		t.Fatalf("runA1 note corrupted: %+v err=%v", snapA1.Notes, err)
	}
	snapA2, err := st.GetRunSnapshot(ctx, ownerA, runA2, 0)
	if err != nil || len(snapA2.Notes) != 1 || snapA2.Notes[0].Body != "Owner A run 2" {
		t.Fatalf("runA2 note corrupted: %+v err=%v", snapA2.Notes, err)
	}
	snapB1, err := st.GetRunSnapshot(ctx, ownerB, runB1, 0)
	if err != nil || len(snapB1.Notes) != 1 || snapB1.Notes[0].Body != "Owner B run 1" {
		t.Fatalf("runB1 note corrupted: %+v err=%v", snapB1.Notes, err)
	}
}

func TestPostgresActivePathDerivedOnAppendAndRead(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)

	suffix := uuid.NewString()[:8]
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|active-" + suffix}
	runID := "active-run-" + suffix
	initPath := "open/check-in"
	_, _, err := st.CreateRun(ctx, owner, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: runID, TemplateID: "weekly", TemplateHash: "h1", ResolvedTemplateYAML: "title: Weekly\n",
			StartedAt: now, DurationMinutes: 30, ActivePath: &initPath, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: "init-" + runID, RunID: runID, Seq: 1, Path: initPath, EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}

	_, _, err = st.AppendEvents(ctx, owner, runID, []service.EventBatchItem{
		{ID: "ev2-" + suffix, Path: initPath, EventType: model.EventCompleted, Timestamp: now.Add(time.Minute)},
		{ID: "ev3-" + suffix, Path: "agenda/topic-2", EventType: model.EventActivated, Timestamp: now.Add(time.Minute)},
	}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("append events: %v", err)
	}

	snap, err := st.GetRunSnapshot(ctx, owner, runID, 0)
	if err != nil || snap.Run.ActivePath == nil || *snap.Run.ActivePath != "agenda/topic-2" {
		t.Fatalf("expected activePath=agenda/topic-2, got %v err=%v", snap.Run.ActivePath, err)
	}
	snapDelta, err := st.GetRunSnapshot(ctx, owner, runID, 3)
	if err != nil || snapDelta.Run.ActivePath == nil || *snapDelta.Run.ActivePath != "agenda/topic-2" {
		t.Fatalf("expected activePath=agenda/topic-2 with sinceSeq=3, got %v err=%v", snapDelta.Run.ActivePath, err)
	}

	_, _, err = st.AppendEvents(ctx, owner, runID, []service.EventBatchItem{
		{ID: "ev4-" + suffix, Path: "agenda/topic-2", EventType: model.EventCompleted, Timestamp: now.Add(2 * time.Minute)},
	}, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("complete active item: %v", err)
	}
	snapNone, err := st.GetRunSnapshot(ctx, owner, runID, 0)
	if err != nil || snapNone.Run.ActivePath != nil {
		t.Fatalf("expected activePath=nil after completing active item, got %v err=%v", snapNone.Run.ActivePath, err)
	}
}

func TestPostgresSimultaneousSaveMeetingTypeAndReusedInitialEventID(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	suffix := uuid.NewString()[:8]
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|race-" + suffix}
	typeID := "concurrent-" + suffix

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			yamlDoc := "title: Same\n"
			hash := "same-hash"
			if idx%2 == 1 {
				yamlDoc = "title: Variant\n"
				hash = "var-hash"
			}
			_, err := st.SaveMeetingType(ctx, owner, model.MeetingType{
				ID: typeID, Title: "Concurrent", YAMLContent: yamlDoc, ContentHash: hash,
			}, now)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent SaveMeetingType failed: %v", err)
		}
	}

	// Reusing an initial event ID on a different run must return ErrConflict, not a 500 error.
	initID := "reused-init-" + suffix
	p := "s/a"
	_, _, err := st.CreateRun(ctx, owner, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: "r-init-1-" + suffix, TemplateID: typeID, TemplateHash: "h1", ResolvedTemplateYAML: "title: T\n",
			StartedAt: now, DurationMinutes: 15, ActivePath: &p, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: initID, RunID: "r-init-1-" + suffix, Seq: 1, Path: p, EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	})
	if err != nil {
		t.Fatalf("create first run: %v", err)
	}
	_, _, err = st.CreateRun(ctx, owner, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: "r-init-2-" + suffix, TemplateID: typeID, TemplateHash: "h1", ResolvedTemplateYAML: "title: T\n",
			StartedAt: now, DurationMinutes: 15, ActivePath: &p, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: initID, RunID: "r-init-2-" + suffix, Seq: 1, Path: p, EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	})
	if !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict on reused initial event id, got %v", err)
	}
}

func TestPostgresClaimOwnerLinkAtomicallyClosesOldLinkUnderConcurrency(t *testing.T) {
	st, pool := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	for round := range 10 {
		suffix := uuid.NewString()[:8]
		link := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("conc-link-" + suffix)}
		acct := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|conc-acct-" + suffix}
		otherAcct := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|conc-other-" + suffix}

		const writers = 8
		type result struct {
			typeID string
			runID  string
			err    error
		}
		results := make([]result, writers)
		gate := make(chan struct{})
		var wg sync.WaitGroup

		for w := range writers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-gate
				if idx%2 == 0 {
					tid := "t-" + suffix + "-" + string(rune('a'+idx))
					_, err := st.SaveMeetingType(ctx, link, model.MeetingType{
						ID: tid, Title: "Type", YAMLContent: "title: Type\n", ContentHash: "h-" + tid,
					}, now)
					results[idx] = result{typeID: tid, err: err}
					return
				}
				rid := "r-" + suffix + "-" + string(rune('a'+idx))
				p := "open/a"
				_, _, err := st.CreateRun(ctx, link, service.CreateRunParams{
					Run: model.MeetingRun{
						ID: rid, TemplateID: "daily", TemplateHash: "h1", ResolvedTemplateYAML: "title: Daily\n",
						StartedAt: now, DurationMinutes: 15, ActivePath: &p, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
					},
					InitialEvent: model.TimingEvent{
						ID: "init-" + rid, RunID: rid, Seq: 1, Path: p, EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
					},
				})
				results[idx] = result{runID: rid, err: err}
			}(w)
		}

		var claimErr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			_, claimErr = st.ClaimOwnerLink(ctx, link, acct, now)
		}()

		close(gate)
		wg.Wait()

		if claimErr != nil {
			t.Fatalf("round %d ClaimOwnerLink failed: %v", round, claimErr)
		}

		for _, r := range results {
			if r.err == nil {
				if r.typeID != "" {
					if _, err := st.GetMeetingType(ctx, acct, r.typeID); err != nil {
						t.Fatalf("round %d LOST meeting type %s: write succeeded under link but missing from account: %v", round, r.typeID, err)
					}
				}
				if r.runID != "" {
					if _, err := st.GetRunSnapshot(ctx, acct, r.runID, 0); err != nil {
						t.Fatalf("round %d LOST meeting run %s: write succeeded under link but missing from account: %v", round, r.runID, err)
					}
				}
				continue
			}
			if !errors.Is(r.err, store.ErrOwnerLinkClaimed) {
				t.Fatalf("round %d unexpected write error: %v", round, r.err)
			}
		}

		// Zero rows may remain owned by the claimed link.
		var leftoverTypes, leftoverRuns int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM meeting_types WHERE owner_kind = $1 AND owner_id = $2`, link.Kind, link.ID).Scan(&leftoverTypes); err != nil {
			t.Fatalf("count leftover types: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM meeting_runs WHERE owner_kind = $1 AND owner_id = $2`, link.Kind, link.ID).Scan(&leftoverRuns); err != nil {
			t.Fatalf("count leftover runs: %v", err)
		}
		if leftoverTypes != 0 || leftoverRuns != 0 {
			t.Fatalf("round %d rows leaked under claimed link: types=%d runs=%d", round, leftoverTypes, leftoverRuns)
		}

		// Same account retry is idempotent; different account is refused.
		retryOutcome, err := st.ClaimOwnerLink(ctx, link, acct, now)
		if err != nil || retryOutcome.Result.MovedTypes != 0 || retryOutcome.Result.MovedRuns != 0 {
			t.Fatalf("round %d same-account retry failed: outcome=%+v err=%v", round, retryOutcome, err)
		}
		if _, err := st.ClaimOwnerLink(ctx, link, otherAcct, now); !errors.Is(err, store.ErrOwnerLinkClaimed) {
			t.Fatalf("round %d other-account reclaim should fail with ErrOwnerLinkClaimed, got %v", round, err)
		}
	}
}

func TestPostgresSaveMeetingTypeOptimisticConcurrencyAndRollCallConflict(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)

	suffix := uuid.NewString()[:8]
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|occ-store-" + suffix}
	typeID := "occ-type-" + suffix

	// Concurrent expectedVersion=0 creates: exactly one wins, the other gets MeetingTypeConflictError.
	zero := 0
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			condCtx := store.WithSaveMeetingTypeCondition(ctx, store.SaveMeetingTypeCondition{ExpectedVersion: &zero})
			_, err := st.SaveMeetingType(condCtx, owner, model.MeetingType{
				ID: typeID, Title: "Creator", YAMLContent: "title: Creator\n", ContentHash: "h0-" + string(rune('a'+idx)),
			}, now)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	var wins, conflicts int
	for err := range errs {
		if err == nil {
			wins++
		} else {
			var mtConflict *store.MeetingTypeConflictError
			if errors.As(err, &mtConflict) && mtConflict.Current != nil && mtConflict.Current.Version == 1 {
				conflicts++
			} else {
				t.Fatalf("unexpected error in concurrent expectedVersion=0 create: %v", err)
			}
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("expected 1 win and 1 conflict for expectedVersion=0 race, got wins=%d conflicts=%d", wins, conflicts)
	}

	// Stale roll call returns *store.RollCallConflictError and preserves newer revision.
	runID := "rc-conflict-" + suffix
	p := "s/a"
	if _, _, err := st.CreateRun(ctx, owner, service.CreateRunParams{
		Run: model.MeetingRun{
			ID: runID, TemplateID: typeID, TemplateHash: "h1", ResolvedTemplateYAML: "title: T\n",
			StartedAt: now, DurationMinutes: 15, ActivePath: &p, ChangeSeq: 1, CreatedAt: now, UpdatedAt: now,
		},
		InitialEvent: model.TimingEvent{
			ID: "init-" + runID, RunID: runID, Seq: 1, Path: p, EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
		},
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if _, _, err := st.UpsertRollCall(ctx, owner, service.UpsertRollCallParams{
		RunID:    runID,
		Data:     model.RollCallData{Original: []string{"Alice", "Bob"}, Present: []string{"Alice", "Bob"}, Additional: []string{}},
		Revision: 1,
		Now:      now,
	}); err != nil {
		t.Fatalf("upsert roll call rev 1: %v", err)
	}
	_, _, err := st.UpsertRollCall(ctx, owner, service.UpsertRollCallParams{
		RunID:    runID,
		Data:     model.RollCallData{Original: []string{"Alice"}, Present: []string{"Alice"}, Additional: []string{}},
		Revision: 1,
		Now:      now,
	})
	var rcConflict *store.RollCallConflictError
	if !errors.As(err, &rcConflict) || !errors.Is(err, model.ErrConflict) || rcConflict.Current.Revision != 1 || len(rcConflict.Current.Data.Present) != 2 {
		t.Fatalf("expected *store.RollCallConflictError with rev 1, got %v", err)
	}
}
