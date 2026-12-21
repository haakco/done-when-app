package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/model"
)

type fakeRepo struct {
	types     map[string]model.MeetingType
	runs      map[string]model.MeetingRun
	runOwners map[string]model.Owner
	events    map[string][]model.TimingEvent
	notes     map[string]model.RunNote
	rollCall  map[string]model.RunRollCall
	ratings   map[string][]model.RunRating
	latest    map[string]*string
	shares    map[string]string
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		types:     map[string]model.MeetingType{},
		runs:      map[string]model.MeetingRun{},
		runOwners: map[string]model.Owner{},
		events:    map[string][]model.TimingEvent{},
		notes:     map[string]model.RunNote{},
		rollCall:  map[string]model.RunRollCall{},
		ratings:   map[string][]model.RunRating{},
		latest:    map[string]*string{},
		shares:    map[string]string{},
	}
}

func ownerKey(o model.Owner) string { return o.Kind + "|" + o.ID }

func (f *fakeRepo) ListMeetingTypes(_ context.Context, o model.Owner) ([]model.MeetingTypeSummary, error) {
	var out []model.MeetingTypeSummary
	for k, mt := range f.types {
		if len(k) > len(ownerKey(o)) && k[:len(ownerKey(o))+1] == ownerKey(o)+"|" && mt.DeletedAt == nil {
			out = append(out, model.MeetingTypeSummary{ID: mt.ID, Title: mt.Title, ContentHash: mt.ContentHash, Version: mt.Version})
		}
	}
	return out, nil
}

func (f *fakeRepo) GetMeetingType(_ context.Context, o model.Owner, id string) (model.MeetingType, error) {
	mt, ok := f.types[ownerKey(o)+"|"+id]
	if !ok || mt.DeletedAt != nil {
		return model.MeetingType{}, model.ErrNotFound
	}
	return mt, nil
}

func (f *fakeRepo) SaveMeetingType(_ context.Context, o model.Owner, mt model.MeetingType, now time.Time) (model.MeetingType, error) {
	key := ownerKey(o) + "|" + mt.ID
	if prev, ok := f.types[key]; ok {
		if prev.DeletedAt == nil && prev.ContentHash == mt.ContentHash && prev.Title == mt.Title {
			return prev, nil
		}
		mt.Version = prev.Version + 1
		mt.CreatedAt = prev.CreatedAt
	} else {
		mt.Version = 1
	}
	mt.UpdatedAt = now
	f.types[key] = mt
	return mt, nil
}

func (f *fakeRepo) DeleteMeetingType(_ context.Context, o model.Owner, id string, now time.Time) error {
	key := ownerKey(o) + "|" + id
	mt, ok := f.types[key]
	if !ok || mt.DeletedAt != nil {
		return model.ErrNotFound
	}
	mt.DeletedAt = &now
	f.types[key] = mt
	return nil
}

func (f *fakeRepo) CreateRun(_ context.Context, o model.Owner, p CreateRunParams) (model.MeetingRun, []model.TimingEvent, error) {
	if existing, ok := f.runs[p.Run.ID]; ok {
		if existing.TemplateID == "" {
			return model.MeetingRun{}, nil, model.ErrConflict
		}
		return existing, f.events[p.Run.ID], nil
	}
	f.runs[p.Run.ID] = p.Run
	f.runOwners[p.Run.ID] = o
	f.events[p.Run.ID] = []model.TimingEvent{p.InitialEvent}
	id := p.Run.ID
	f.latest[ownerKey(o)] = &id
	return p.Run, []model.TimingEvent{p.InitialEvent}, nil
}

func (f *fakeRepo) GetRunSnapshot(_ context.Context, o model.Owner, runID string, sinceSeq int64) (model.RunSnapshot, error) {
	run, ok := f.runs[runID]
	if !ok {
		return model.RunSnapshot{}, model.ErrNotFound
	}
	if o.Kind != "" && f.runOwners[runID] != o {
		return model.RunSnapshot{}, model.ErrNotFound
	}
	evs := []model.TimingEvent{}
	for _, ev := range f.events[runID] {
		if ev.Seq > sinceSeq {
			evs = append(evs, ev)
		}
	}
	return model.RunSnapshot{Run: run, Events: evs, Notes: []model.RunNote{}, Ratings: f.ratings[runID]}, nil
}

func (f *fakeRepo) GetRunByShareTokenHash(_ context.Context, hash string, sinceSeq int64) (model.RunSnapshot, error) {
	runID, ok := f.shares[hash]
	if !ok {
		return model.RunSnapshot{}, model.ErrNotFound
	}
	return f.GetRunSnapshot(context.Background(), model.Owner{}, runID, sinceSeq)
}

func (f *fakeRepo) UpdateRunBounds(_ context.Context, _ model.Owner, p UpdateBoundsParams) (model.MeetingRun, error) {
	run, ok := f.runs[p.RunID]
	if !ok {
		return model.MeetingRun{}, model.ErrNotFound
	}
	if run.CompletedAt != nil {
		return model.MeetingRun{}, model.ErrRunFinished
	}
	run.StartedAt = p.StartedAt
	run.DurationMinutes = p.DurationMinutes
	run.ChangeSeq++
	run.UpdatedAt = p.Now
	f.runs[p.RunID] = run
	return run, nil
}

func (f *fakeRepo) AppendEvents(_ context.Context, _ model.Owner, runID string, items []EventBatchItem, now time.Time) ([]model.TimingEvent, int64, error) {
	run, ok := f.runs[runID]
	if !ok {
		return nil, 0, model.ErrNotFound
	}
	if run.CompletedAt != nil {
		return nil, 0, model.ErrRunFinished
	}
	existing := map[string]model.TimingEvent{}
	var maxSeq int64
	for _, ev := range f.events[runID] {
		existing[ev.ID] = ev
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
	}
	out := make([]model.TimingEvent, 0, len(items))
	wrote := false
	for _, item := range items {
		if prev, found := existing[item.ID]; found {
			out = append(out, prev)
			continue
		}
		maxSeq++
		ev := model.TimingEvent{ID: item.ID, RunID: runID, Seq: maxSeq, Path: item.Path, EventType: item.EventType, Timestamp: item.Timestamp, CreatedAt: now}
		f.events[runID] = append(f.events[runID], ev)
		existing[ev.ID] = ev
		out = append(out, ev)
		wrote = true
	}
	if wrote {
		run.ChangeSeq++
		f.runs[runID] = run
	}
	return out, run.ChangeSeq, nil
}

func (f *fakeRepo) UpsertNote(_ context.Context, _ model.Owner, p UpsertNoteParams) (model.RunNote, int64, error) {
	run, ok := f.runs[p.RunID]
	if !ok {
		return model.RunNote{}, 0, model.ErrNotFound
	}
	if run.CompletedAt != nil {
		return model.RunNote{}, 0, model.ErrRunFinished
	}
	if prev, found := f.notes[p.ID]; found && p.Revision <= prev.Revision {
		return prev, run.ChangeSeq, nil
	}
	note := model.RunNote{ID: p.ID, RunID: p.RunID, Path: p.Path, Kind: p.Kind, Body: p.Body, Revision: p.Revision, CreatedAt: p.Now, UpdatedAt: p.Now}
	f.notes[p.ID] = note
	run.ChangeSeq++
	f.runs[p.RunID] = run
	return note, run.ChangeSeq, nil
}

func (f *fakeRepo) UpsertRollCall(_ context.Context, _ model.Owner, p UpsertRollCallParams) (model.RunRollCall, int64, error) {
	run, ok := f.runs[p.RunID]
	if !ok {
		return model.RunRollCall{}, 0, model.ErrNotFound
	}
	if run.CompletedAt != nil {
		return model.RunRollCall{}, 0, model.ErrRunFinished
	}
	if prev, found := f.rollCall[p.RunID]; found && p.Revision <= prev.Revision {
		return prev, run.ChangeSeq, nil
	}
	rc := model.RunRollCall{RunID: p.RunID, Data: p.Data, Revision: p.Revision, UpdatedAt: p.Now}
	f.rollCall[p.RunID] = rc
	run.ChangeSeq++
	f.runs[p.RunID] = run
	return rc, run.ChangeSeq, nil
}

func (f *fakeRepo) UpdateRatings(_ context.Context, _ model.Owner, runID string, updates []model.RatingUpdate, now time.Time) ([]model.RunRating, int64, error) {
	run, ok := f.runs[runID]
	if !ok {
		return nil, 0, model.ErrNotFound
	}
	if run.CompletedAt != nil {
		return nil, 0, model.ErrRunFinished
	}
	var next []model.RunRating
	for _, u := range updates {
		if u.Score != nil {
			next = append(next, model.RunRating{RunID: runID, Path: u.Path, Participant: u.Participant, Score: *u.Score, UpdatedAt: now})
		}
	}
	f.ratings[runID] = next
	run.ChangeSeq++
	f.runs[runID] = run
	return next, run.ChangeSeq, nil
}

func (f *fakeRepo) FinishRun(_ context.Context, _ model.Owner, p FinishRunParams) (model.MeetingRun, bool, error) {
	run, ok := f.runs[p.RunID]
	if !ok {
		return model.MeetingRun{}, false, model.ErrNotFound
	}
	if run.CompletedAt != nil {
		return run, false, nil
	}
	sum := p.Summary
	run.CompletedAt = &p.CompletedAt
	run.FinishSummary = &sum
	run.ChangeSeq++
	f.runs[p.RunID] = run
	return run, true, nil
}

func (f *fakeRepo) SetShareTokenHash(_ context.Context, _ model.Owner, runID, hash string, _ time.Time) error {
	f.shares[hash] = runID
	return nil
}

func (f *fakeRepo) DeleteRun(_ context.Context, o model.Owner, runID string, _ time.Time) error {
	if _, ok := f.runs[runID]; !ok {
		return model.ErrNotFound
	}
	delete(f.runs, runID)
	delete(f.events, runID)
	if l := f.latest[ownerKey(o)]; l != nil && *l == runID {
		f.latest[ownerKey(o)] = nil
	}
	delete(f.runOwners, runID)
	return nil
}

func (f *fakeRepo) LoadLibraryData(_ context.Context, o model.Owner) (LibraryData, error) {
	data := LibraryData{LatestRunID: f.latest[ownerKey(o)]}
	for _, mt := range f.types {
		data.Types = append(data.Types, mt)
	}
	for _, run := range f.runs {
		data.Runs = append(data.Runs, run)
	}
	return data, nil
}

func (f *fakeRepo) ClaimOwnerLink(_ context.Context, _, _ model.Owner, _ time.Time) (model.ClaimResult, error) {
	return model.ClaimResult{}, nil
}

func TestServiceInvariants(t *testing.T) {
	clock := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	repo := newFakeRepo()
	svc := New(repo, func() time.Time { return clock })
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|user-1"}
	ctx := t.Context()

	// Save meeting type & verify idempotent version behavior.
	mt, err := svc.SaveMeetingType(ctx, owner, SaveMeetingTypeInput{
		ID:          "standup",
		YAMLContent: "title: Daily Standup\ndurationMinutes: 15\n",
	})
	if err != nil || mt.Title != "Daily Standup" || mt.Version != 1 {
		t.Fatalf("unexpected saved type: %+v err=%v", mt, err)
	}
	mtSame, err := svc.SaveMeetingType(ctx, owner, SaveMeetingTypeInput{
		ID:          "standup",
		YAMLContent: "title: Daily Standup\ndurationMinutes: 15\n",
	})
	if err != nil || mtSame.Version != 1 {
		t.Fatalf("expected version unchanged on identical save: %+v err=%v", mtSame, err)
	}

	// Invariant 5: Initial activated event timestamp clamped to min(provided, now).
	future := clock.Add(5 * time.Minute)
	run, initEvents, err := svc.CreateRun(ctx, owner, CreateRunInput{
		ID:                   "run-1",
		TemplateID:           "standup",
		ResolvedTemplateYAML: mt.YAMLContent,
		StartedAt:            clock.Add(-time.Minute),
		DurationMinutes:      15,
		InitialEventID:       "ev-init",
		InitialPath:          "standup/alex",
		InitialTimestamp:     &future,
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	if len(initEvents) != 1 || !initEvents[0].Timestamp.Equal(clock) || initEvents[0].Seq != 1 {
		t.Fatalf("expected initial event clamped to clock with seq=1, got %+v", initEvents)
	}
	if run.TemplateHash != sha256Hex(mt.YAMLContent) {
		t.Fatalf("expected template hash computed from yaml")
	}

	// Invariant 1: Append-only events with retry idempotency.
	batch := []AppendEventInput{
		{ID: "ev-2", Path: "standup/alex", EventType: model.EventCompleted, Timestamp: clock.Add(10 * time.Second)},
		{ID: "ev-3", Path: "standup/blair", EventType: model.EventActivated, Timestamp: clock.Add(10 * time.Second)},
	}
	first, cs1, err := svc.AppendEvents(ctx, owner, run.ID, batch)
	if err != nil || len(first) != 2 || first[0].Seq != 2 || first[1].Seq != 3 {
		t.Fatalf("first append failed: %+v cs=%d err=%v", first, cs1, err)
	}
	retry, cs2, err := svc.AppendEvents(ctx, owner, run.ID, batch)
	if err != nil || retry[0].Seq != 2 || retry[1].Seq != 3 || cs2 != cs1 {
		t.Fatalf("retry should return same seqs and changeSeq: %+v cs=%d err=%v", retry, cs2, err)
	}

	// Invariant 4: Updating bounds never modifies events.
	updatedRun, err := svc.UpdateBounds(ctx, owner, UpdateBoundsInput{
		RunID:           run.ID,
		StartedAt:       clock.Add(-2 * time.Minute),
		DurationMinutes: 30,
	})
	if err != nil || updatedRun.DurationMinutes != 30 || updatedRun.ChangeSeq != cs1+1 {
		t.Fatalf("update bounds failed: %+v err=%v", updatedRun, err)
	}

	// Invariant 7: Higher-revision note and roll-call win.
	note2, _, err := svc.UpsertNote(ctx, owner, UpsertNoteInput{RunID: run.ID, NoteID: "n1", Kind: model.NoteKindMeeting, Body: "rev2", Revision: 2})
	if err != nil || note2.Body != "rev2" {
		t.Fatalf("note rev2 failed: %+v err=%v", note2, err)
	}
	note1, _, err := svc.UpsertNote(ctx, owner, UpsertNoteInput{RunID: run.ID, NoteID: "n1", Kind: model.NoteKindMeeting, Body: "stale", Revision: 1})
	if err != nil || note1.Body != "rev2" || note1.Revision != 2 {
		t.Fatalf("stale note overwrote newer revision: %+v err=%v", note1, err)
	}

	// Rating validation rejects out-of-range scores.
	badScore := 11
	if _, _, err := svc.UpdateRatings(ctx, owner, run.ID, []model.RatingUpdate{{Path: "close/rate", Participant: "Alex", Score: &badScore}}); !errors.Is(err, model.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for score 11, got %v", err)
	}

	// Invariant 6: Finish is idempotent and finished run rejects mutations.
	finished, didComplete, err := svc.FinishRun(ctx, owner, FinishRunInput{
		RunID: run.ID,
		Summary: model.FinishSummary{
			ActualDurationSeconds: 600,
			SectionElapsedSeconds: map[string]int64{"standup": 450, "close": 150},
			LeafElapsedSeconds:    map[string]int64{"standup/alex": 200},
		},
	})
	if err != nil || !didComplete || finished.CompletedAt == nil {
		t.Fatalf("finish failed: %+v didComplete=%v err=%v", finished, didComplete, err)
	}
	_, didCompleteAgain, err := svc.FinishRun(ctx, owner, FinishRunInput{RunID: run.ID})
	if err != nil || didCompleteAgain {
		t.Fatalf("second finish must be idempotent: didComplete=%v err=%v", didCompleteAgain, err)
	}
	if _, _, err := svc.AppendEvents(ctx, owner, run.ID, batch); !errors.Is(err, model.ErrRunFinished) {
		t.Fatalf("expected ErrRunFinished on AppendEvents, got %v", err)
	}
	if _, err := svc.UpdateBounds(ctx, owner, UpdateBoundsInput{RunID: run.ID, StartedAt: clock, DurationMinutes: 20}); !errors.Is(err, model.ErrRunFinished) {
		t.Fatalf("expected ErrRunFinished on UpdateBounds, got %v", err)
	}

	// Invariant 10 & 11: Library returns serverTime, grouping, and averages.
	lib, err := svc.GetLibrary(ctx, owner)
	if err != nil {
		t.Fatalf("get library: %v", err)
	}
	if !lib.ServerTime.Equal(clock) || len(lib.Completed) != 1 || lib.Current == nil || lib.Current.ID != run.ID {
		t.Fatalf("unexpected library view: %+v", lib)
	}
	if len(lib.Types) != 1 || lib.Types[0].AverageSectionElapsedSeconds["standup"] != 450 {
		t.Fatalf("unexpected library averages: %+v", lib.Types)
	}

	// Invariant 8: Deleting latest run leaves latestRunId nil.
	if err := svc.DeleteRun(ctx, owner, run.ID); err != nil {
		t.Fatalf("delete run: %v", err)
	}
	libAfter, err := svc.GetLibrary(ctx, owner)
	if err != nil || libAfter.LatestRunID != nil || libAfter.Current != nil {
		t.Fatalf("expected nil latest run after delete: %+v err=%v", libAfter, err)
	}
}

type publishedChange struct {
	runID    string
	revision int64
}

type recordingPublisher struct {
	mu         sync.Mutex
	changes    []publishedChange
	grantCalls []string
	pubErr     error
	grantResp  model.RealtimeGrant
	grantErr   error
}

func (p *recordingPublisher) PublishRunChange(_ context.Context, runID string, revision int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.changes = append(p.changes, publishedChange{runID: runID, revision: revision})
	return p.pubErr
}

func (p *recordingPublisher) CreateRunGrant(_ context.Context, runID string) (model.RealtimeGrant, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.grantCalls = append(p.grantCalls, runID)
	if p.grantErr != nil {
		return model.RealtimeGrant{}, p.grantErr
	}
	return p.grantResp, nil
}

func exerciseAllRunWrites(t *testing.T, svc *Service, owner model.Owner, clock time.Time, runID string) {
	t.Helper()
	ctx := t.Context()
	yamlDoc := "title: Weekly Sync\ndurationMinutes: 30\n"
	if _, _, err := svc.CreateRun(ctx, owner, CreateRunInput{
		ID: runID, TemplateID: "weekly", ResolvedTemplateYAML: yamlDoc,
		StartedAt: clock, DurationMinutes: 30, InitialEventID: runID + "-e1", InitialPath: "sync/open",
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if _, err := svc.UpdateBounds(ctx, owner, UpdateBoundsInput{
		RunID: runID, StartedAt: clock.Add(-time.Minute), DurationMinutes: 45,
	}); err != nil {
		t.Fatalf("UpdateBounds: %v", err)
	}
	if _, _, err := svc.AppendEvents(ctx, owner, runID, []AppendEventInput{
		{ID: runID + "-e2", Path: "sync/open", EventType: model.EventCompleted, Timestamp: clock.Add(time.Minute)},
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}
	if _, _, err := svc.UpsertNote(ctx, owner, UpsertNoteInput{
		RunID: runID, NoteID: runID + "-n1", Kind: model.NoteKindMeeting, Body: "notes", Revision: 1,
	}); err != nil {
		t.Fatalf("UpsertNote: %v", err)
	}
	if _, _, err := svc.UpsertRollCall(ctx, owner, UpsertRollCallInput{
		RunID: runID, Data: model.RollCallData{Original: []string{"Alex"}, Present: []string{"Alex"}, Additional: []string{}}, Revision: 1,
	}); err != nil {
		t.Fatalf("UpsertRollCall: %v", err)
	}
	score := 8
	if _, _, err := svc.UpdateRatings(ctx, owner, runID, []model.RatingUpdate{
		{Path: "close/rate", Participant: "Alex", Score: &score},
	}); err != nil {
		t.Fatalf("UpdateRatings: %v", err)
	}
	if _, didComplete, err := svc.FinishRun(ctx, owner, FinishRunInput{
		RunID: runID, Summary: model.FinishSummary{ActualDurationSeconds: 1200},
	}); err != nil || !didComplete {
		t.Fatalf("FinishRun: didComplete=%v err=%v", didComplete, err)
	}
	if _, didCompleteAgain, err := svc.FinishRun(ctx, owner, FinishRunInput{RunID: runID}); err != nil || didCompleteAgain {
		t.Fatalf("repeat FinishRun: didComplete=%v err=%v", didCompleteAgain, err)
	}
}

func TestRealtimePublishAllWritesAndStrictRevisions(t *testing.T) {
	clock := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	repo := newFakeRepo()
	pub := &recordingPublisher{}
	svc := New(repo, func() time.Time { return clock }, WithPublisher(pub))
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|owner-a"}

	exerciseAllRunWrites(t, svc, owner, clock, "run-rt-1")

	if len(pub.changes) != 7 {
		t.Fatalf("published %d changes, want 7 (repeat finish must not publish): %+v", len(pub.changes), pub.changes)
	}
	var prev int64
	for i, ch := range pub.changes {
		if ch.runID != "run-rt-1" {
			t.Fatalf("change[%d].runID = %q, want run-rt-1", i, ch.runID)
		}
		if ch.revision <= prev {
			t.Fatalf("change[%d].revision = %d, want strictly > %d (%+v)", i, ch.revision, prev, pub.changes)
		}
		prev = ch.revision
	}
}

func TestRealtimePublishFailureDoesNotFailWrites(t *testing.T) {
	clock := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	repo := newFakeRepo()
	pub := &recordingPublisher{pubErr: errors.New("realtime down")}
	svc := New(repo, func() time.Time { return clock }, WithPublisher(pub))
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|owner-a"}

	exerciseAllRunWrites(t, svc, owner, clock, "run-rt-fail")

	snap, err := svc.GetRun(t.Context(), owner, "run-rt-fail", 0)
	if err != nil {
		t.Fatalf("GetRun after failing publishes: %v", err)
	}
	if snap.Run.CompletedAt == nil || snap.Run.ChangeSeq != 7 {
		t.Fatalf("expected all writes persisted despite publish errors: %+v", snap.Run)
	}
	if len(pub.changes) != 7 {
		t.Fatalf("expected 7 publish attempts, got %d", len(pub.changes))
	}
}

func TestRealtimeGrantAuthorization(t *testing.T) {
	clock := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	repo := newFakeRepo()
	wantGrant := model.RealtimeGrant{
		Channel:   "run.run-auth",
		Token:     "grant-tok-1",
		ExpiresAt: clock.Add(5 * time.Minute),
	}
	pub := &recordingPublisher{grantResp: wantGrant}
	svc := New(repo, func() time.Time { return clock }, WithPublisher(pub))
	ownerA := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|owner-a"}
	ownerB := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|owner-b"}
	ctx := t.Context()

	if _, _, err := svc.CreateRun(ctx, ownerA, CreateRunInput{
		ID: "run-auth", TemplateID: "weekly", ResolvedTemplateYAML: "title: Weekly\n",
		StartedAt: clock, DurationMinutes: 30, InitialEventID: "ev-a", InitialPath: "open",
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	shareToken, err := svc.CreateShareLink(ctx, ownerA, "run-auth")
	if err != nil {
		t.Fatalf("CreateShareLink: %v", err)
	}

	if _, err := svc.CreateRunRealtimeGrant(ctx, ownerB, "run-auth"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("owner B err = %v, want ErrNotFound", err)
	}
	if _, err := svc.CreateSharedRunRealtimeGrant(ctx, "invalid-share-token-value"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("invalid share token err = %v, want ErrNotFound", err)
	}
	if len(pub.grantCalls) != 0 {
		t.Fatalf("unauthorized callers invoked CreateRunGrant: %+v", pub.grantCalls)
	}

	gotOwner, err := svc.CreateRunRealtimeGrant(ctx, ownerA, "run-auth")
	if err != nil || gotOwner != wantGrant {
		t.Fatalf("owner A grant = %+v err=%v", gotOwner, err)
	}
	gotShare, err := svc.CreateSharedRunRealtimeGrant(ctx, shareToken)
	if err != nil || gotShare != wantGrant {
		t.Fatalf("share grant = %+v err=%v", gotShare, err)
	}
	if len(pub.grantCalls) != 2 {
		t.Fatalf("expected 2 authorized grant calls, got %d", len(pub.grantCalls))
	}
}
