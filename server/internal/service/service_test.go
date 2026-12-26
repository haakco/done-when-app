package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
)

type fakeRepo struct {
	types       map[string]model.MeetingType
	runs        map[string]model.MeetingRun
	runOwners   map[string]model.Owner
	events      map[string][]model.TimingEvent
	notes       map[string]model.RunNote
	rollCall    map[string]model.RunRollCall
	ratings     map[string][]model.RunRating
	latest      map[string]*string
	shares      map[string]string // tokenHash -> runID
	shareTokens map[string]string // runID -> rawToken
	shareHashes map[string]string // runID -> tokenHash
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		types:       map[string]model.MeetingType{},
		runs:        map[string]model.MeetingRun{},
		runOwners:   map[string]model.Owner{},
		events:      map[string][]model.TimingEvent{},
		notes:       map[string]model.RunNote{},
		rollCall:    map[string]model.RunRollCall{},
		ratings:     map[string][]model.RunRating{},
		latest:      map[string]*string{},
		shares:      map[string]string{},
		shareTokens: map[string]string{},
		shareHashes: map[string]string{},
	}
}

func ownerKey(o model.Owner) string { return o.Kind + "|" + o.ID }

func (f *fakeRepo) ListMeetingTypes(_ context.Context, o model.Owner, page model.PageParams) ([]model.MeetingTypeSummary, error) {
	var out []model.MeetingTypeSummary
	for k, mt := range f.types {
		if len(k) > len(ownerKey(o)) && k[:len(ownerKey(o))+1] == ownerKey(o)+"|" && mt.DeletedAt == nil {
			out = append(out, model.MeetingTypeSummary{ID: mt.ID, Title: mt.Title, ContentHash: mt.ContentHash, Version: mt.Version})
		}
	}
	slices.SortFunc(out, func(a, b model.MeetingTypeSummary) int {
		return strings.Compare(a.ID, b.ID)
	})
	return slicePage(out, page), nil
}

func slicePage[T any](items []T, page model.PageParams) []T {
	limit := page.Limit
	if limit <= 0 {
		limit = model.DefaultPageLimit
	}
	if page.Offset >= len(items) {
		return []T{}
	}
	end := min(page.Offset+limit, len(items))
	return items[page.Offset:end]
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
		run.ActivePath = model.DeriveActivePath(f.events[runID])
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
	key := p.RunID + "|" + p.ID
	prev, found := f.notes[key]
	if found && p.BaseRevision != prev.Revision {
		return model.RunNote{}, 0, model.ErrConflict
	}
	note := model.RunNote{ID: p.ID, RunID: p.RunID, Path: p.Path, Kind: p.Kind, Body: p.Body, Revision: prev.Revision + 1, CreatedAt: p.Now, UpdatedAt: p.Now}
	f.notes[key] = note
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
	prev, found := f.rollCall[p.RunID]
	if found && p.BaseRevision != prev.Revision {
		return model.RunRollCall{}, 0, model.ErrConflict
	}
	rc := model.RunRollCall{RunID: p.RunID, Data: p.Data, Revision: prev.Revision + 1, UpdatedAt: p.Now}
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

func (f *fakeRepo) EnsureShareToken(_ context.Context, o model.Owner, runID, token, hash string, rotate bool, _ time.Time) (string, error) {
	if _, ok := f.runs[runID]; !ok || f.runOwners[runID] != o {
		return "", model.ErrNotFound
	}
	if !rotate {
		if existing, ok := f.shareTokens[runID]; ok && existing != "" {
			return existing, nil
		}
	}
	if oldHash, ok := f.shareHashes[runID]; ok {
		delete(f.shares, oldHash)
	}
	f.shares[hash] = runID
	f.shareTokens[runID] = token
	f.shareHashes[runID] = hash
	return token, nil
}

func (f *fakeRepo) DeleteRun(_ context.Context, o model.Owner, runID string, _ time.Time) (int64, error) {
	run, ok := f.runs[runID]
	if !ok || f.runOwners[runID] != o {
		return 0, model.ErrNotFound
	}
	nextRev := run.ChangeSeq + 1
	delete(f.runs, runID)
	delete(f.events, runID)
	if l := f.latest[ownerKey(o)]; l != nil && *l == runID {
		f.latest[ownerKey(o)] = nil
	}
	delete(f.runOwners, runID)
	return nextRev, nil
}

func (f *fakeRepo) LoadLibraryData(_ context.Context, o model.Owner, page model.PageParams) (LibraryData, error) {
	data := LibraryData{LatestRunID: f.latest[ownerKey(o)]}
	if data.LatestRunID != nil {
		if cur, ok := f.runs[*data.LatestRunID]; ok && f.runOwners[cur.ID] == o {
			copied := cur
			data.CurrentRun = &copied
		}
	}
	prefix := ownerKey(o) + "|"
	var types []model.MeetingType
	for k, mt := range f.types {
		if strings.HasPrefix(k, prefix) {
			types = append(types, mt)
		}
	}
	slices.SortFunc(types, func(a, b model.MeetingType) int {
		return strings.Compare(a.ID, b.ID)
	})
	data.Types = slicePage(types, page)

	var unfinished, completed []model.MeetingRun
	for id, run := range f.runs {
		if f.runOwners[id] != o {
			continue
		}
		if run.CompletedAt == nil {
			unfinished = append(unfinished, run)
		} else {
			completed = append(completed, run)
		}
	}
	slices.SortFunc(unfinished, func(a, b model.MeetingRun) int {
		return b.StartedAt.Compare(a.StartedAt)
	})
	slices.SortFunc(completed, func(a, b model.MeetingRun) int {
		return b.CompletedAt.Compare(*a.CompletedAt)
	})
	data.Runs = append(slicePage(unfinished, page), slicePage(completed, page)...)
	return data, nil
}

func (f *fakeRepo) ClaimOwnerLink(_ context.Context, linkOwner, accountOwner model.Owner, now time.Time) (ClaimOutcome, error) {
	var outcome ClaimOutcome
	for id, run := range f.runs {
		if f.runOwners[id] != linkOwner {
			continue
		}
		f.runOwners[id] = accountOwner
		run.ChangeSeq++
		run.UpdatedAt = now
		f.runs[id] = run
		outcome.Result.MovedRuns++
		if run.CompletedAt == nil {
			outcome.ActiveRuns = append(outcome.ActiveRuns, ClaimedRunChange{
				RunID:     id,
				ChangeSeq: run.ChangeSeq,
			})
		}
	}
	return outcome, nil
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

	// Invariant 7: A note edited from an old revision never overwrites the stored one.
	note, _, err := svc.UpsertNote(ctx, owner, UpsertNoteInput{RunID: run.ID, NoteID: "n1", Kind: model.NoteKindMeeting, Body: "first", Revision: 1})
	if err != nil || note.Revision != 1 {
		t.Fatalf("note rev2 failed: %+v err=%v", note, err)
	}
	if _, _, err := svc.UpsertNote(ctx, owner, UpsertNoteInput{RunID: run.ID, NoteID: "n1", Kind: model.NoteKindMeeting, Body: "stale", Revision: 1}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale note err = %v, want ErrConflict", err)
	}
	negative := int64(-1)
	for name, input := range map[string]UpsertNoteInput{
		"no revision":   {RunID: run.ID, NoteID: "n1", Kind: model.NoteKindMeeting, Body: "x"},
		"negative base": {RunID: run.ID, NoteID: "n1", Kind: model.NoteKindMeeting, Body: "x", BaseRevision: &negative},
	} {
		if _, _, err := svc.UpsertNote(ctx, owner, input); !errors.Is(err, model.ErrInvalidInput) {
			t.Fatalf("%s err = %v, want ErrInvalidInput", name, err)
		}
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
	lib, err := svc.GetLibrary(ctx, owner, model.PageParams{})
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
	libAfter, err := svc.GetLibrary(ctx, owner, model.PageParams{})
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
	blockCh    <-chan struct{}
	grantResp  model.RealtimeGrant
	grantErr   error
}

func (p *recordingPublisher) PublishRunChange(ctx context.Context, runID string, revision int64) error {
	if p.blockCh != nil {
		select {
		case <-p.blockCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.changes = append(p.changes, publishedChange{runID: runID, revision: revision})
	return p.pubErr
}

func (p *recordingPublisher) snapshotChanges() []publishedChange {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]publishedChange, len(p.changes))
	copy(out, p.changes)
	return out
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
	svc.WaitPendingPublishes()

	changes := pub.snapshotChanges()
	if len(changes) != 7 {
		t.Fatalf("published %d changes, want 7 (repeat finish must not publish): %+v", len(changes), changes)
	}
	var prev int64
	for i, ch := range changes {
		if ch.runID != "run-rt-1" {
			t.Fatalf("change[%d].runID = %q, want run-rt-1", i, ch.runID)
		}
		if ch.revision <= prev {
			t.Fatalf("change[%d].revision = %d, want strictly > %d (%+v)", i, ch.revision, prev, changes)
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
	svc.WaitPendingPublishes()

	snap, err := svc.GetRun(t.Context(), owner, "run-rt-fail", 0)
	if err != nil {
		t.Fatalf("GetRun after failing publishes: %v", err)
	}
	if snap.Run.CompletedAt == nil || snap.Run.ChangeSeq != 7 {
		t.Fatalf("expected all writes persisted despite publish errors: %+v", snap.Run)
	}
	if got := len(pub.snapshotChanges()); got != 7 {
		t.Fatalf("expected 7 publish attempts, got %d", got)
	}
}

func TestRealtimePublishOnDeleteAndClaimNonBlocking(t *testing.T) {
	clock := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	repo := newFakeRepo()
	gate := make(chan struct{})
	pub := &recordingPublisher{blockCh: gate, pubErr: errors.New("realtime offline")}
	svc := New(repo, func() time.Time { return clock }, WithPublisher(pub))
	ctx := t.Context()

	rawLinkToken, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("generate link token: %v", err)
	}
	linkOwner, err := auth.ParseOwnerToken(rawLinkToken)
	if err != nil {
		t.Fatalf("parse link token: %v", err)
	}
	acctOwner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|claim-user"}

	// Create an active run and a completed run under linkOwner.
	if _, _, err := svc.CreateRun(ctx, linkOwner, CreateRunInput{
		ID: "run-active", TemplateID: "standup", ResolvedTemplateYAML: "title: Standup\n",
		StartedAt: clock, DurationMinutes: 15, InitialEventID: "e-act", InitialPath: "open/a",
	}); err != nil {
		t.Fatalf("create active run: %v", err)
	}
	if _, _, err := svc.CreateRun(ctx, linkOwner, CreateRunInput{
		ID: "run-done", TemplateID: "standup", ResolvedTemplateYAML: "title: Standup\n",
		StartedAt: clock, DurationMinutes: 15, InitialEventID: "e-done", InitialPath: "open/a",
	}); err != nil {
		t.Fatalf("create done run: %v", err)
	}
	if _, _, err := svc.FinishRun(ctx, linkOwner, FinishRunInput{RunID: "run-done"}); err != nil {
		t.Fatalf("finish done run: %v", err)
	}

	// ClaimOwnerLink MUST return immediately even while publisher is blocked, and succeed despite publish error.
	claimStart := time.Now()
	claimRes, err := svc.ClaimOwnerLink(ctx, rawLinkToken, acctOwner)
	if err != nil {
		t.Fatalf("ClaimOwnerLink failed: %v", err)
	}
	if time.Since(claimStart) > 200*time.Millisecond {
		t.Fatalf("ClaimOwnerLink blocked on publisher (%v)", time.Since(claimStart))
	}
	if claimRes.MovedRuns != 2 {
		t.Fatalf("expected 2 moved runs, got %+v", claimRes)
	}

	// DeleteRun MUST also return immediately while publisher is blocked and succeed despite publish error.
	delStart := time.Now()
	if err := svc.DeleteRun(ctx, acctOwner, "run-active"); err != nil {
		t.Fatalf("DeleteRun failed: %v", err)
	}
	if time.Since(delStart) > 200*time.Millisecond {
		t.Fatalf("DeleteRun blocked on publisher (%v)", time.Since(delStart))
	}

	// Unblock publisher and verify both claim (for active run only) and delete published strictly higher revisions.
	close(gate)
	svc.WaitPendingPublishes()

	changes := pub.snapshotChanges()
	var activeRevs []int64
	var doneClaimed bool
	for _, ch := range changes {
		if ch.runID == "run-active" {
			activeRevs = append(activeRevs, ch.revision)
		}
		if ch.runID == "run-done" && ch.revision > 2 {
			doneClaimed = true
		}
	}
	// Expect revisions for run-active: CreateRun (1), ClaimOwnerLink (2), DeleteRun (3).
	wantActive := []int64{1, 2, 3}
	if !slices.Equal(activeRevs, wantActive) {
		t.Fatalf("run-active published revisions = %v, want %v (all=%+v)", activeRevs, wantActive, changes)
	}
	if doneClaimed {
		t.Fatalf("completed run should not publish on claim: %+v", changes)
	}
}

func TestShareLinkReuseAndRotateService(t *testing.T) {
	clock := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)
	repo := newFakeRepo()
	svc := New(repo, func() time.Time { return clock })
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|share-svc"}
	ctx := t.Context()

	if _, _, err := svc.CreateRun(ctx, owner, CreateRunInput{
		ID: "run-sh", TemplateID: "t1", ResolvedTemplateYAML: "title: T1\n",
		StartedAt: clock, DurationMinutes: 15, InitialEventID: "e1", InitialPath: "open/a",
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	tok1, err := svc.CreateShareLink(ctx, owner, "run-sh")
	if err != nil || tok1 == "" {
		t.Fatalf("first CreateShareLink: %q err=%v", tok1, err)
	}
	tok2, err := svc.CreateShareLink(ctx, owner, "run-sh")
	if err != nil || tok2 != tok1 {
		t.Fatalf("second CreateShareLink = %q, want %q err=%v", tok2, tok1, err)
	}
	rot, err := svc.RotateShareLink(ctx, owner, "run-sh")
	if err != nil || rot == "" || rot == tok1 {
		t.Fatalf("RotateShareLink = %q (old=%q) err=%v", rot, tok1, err)
	}
	if _, err := svc.GetRunByShareToken(ctx, tok1, 0); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("old token after rotate err = %v, want ErrNotFound", err)
	}
	if snap, err := svc.GetRunByShareToken(ctx, rot, 0); err != nil || snap.Run.ID != "run-sh" {
		t.Fatalf("new rotated token lookup: %+v err=%v", snap, err)
	}
}

func TestLibraryPagingAndValidationService(t *testing.T) {
	clock := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	repo := newFakeRepo()
	svc := New(repo, func() time.Time { return clock })
	owner := model.Owner{Kind: model.OwnerKindAccount, ID: "https://issuer|page-svc"}
	ctx := t.Context()

	for i := range 4 {
		id := "type-" + string(rune('a'+i))
		if _, err := svc.SaveMeetingType(ctx, owner, SaveMeetingTypeInput{
			ID: id, YAMLContent: "title: " + id + "\n",
		}); err != nil {
			t.Fatalf("SaveMeetingType %s: %v", id, err)
		}
	}

	// Default omits limit/offset -> returns all 4 types.
	all, err := svc.ListMeetingTypes(ctx, owner, model.PageParams{})
	if err != nil || len(all) != 4 {
		t.Fatalf("default ListMeetingTypes len=%d err=%v", len(all), err)
	}
	// Bounded page limit=2 offset=1 -> type-b, type-c.
	paged, err := svc.ListMeetingTypes(ctx, owner, model.PageParams{Limit: 2, Offset: 1})
	if err != nil || len(paged) != 2 || paged[0].ID != "type-b" || paged[1].ID != "type-c" {
		t.Fatalf("paged ListMeetingTypes = %+v err=%v", paged, err)
	}
	// Invalid limits/offsets -> ErrInvalidInput.
	for _, bad := range []model.PageParams{
		{Limit: -1},
		{Limit: model.MaxPageLimit + 1},
		{Limit: 10, Offset: -1},
	} {
		if _, err := svc.ListMeetingTypes(ctx, owner, bad); !errors.Is(err, model.ErrInvalidInput) {
			t.Fatalf("ListMeetingTypes(%+v) err = %v, want ErrInvalidInput", bad, err)
		}
		if _, err := svc.GetLibrary(ctx, owner, bad); !errors.Is(err, model.ErrInvalidInput) {
			t.Fatalf("GetLibrary(%+v) err = %v, want ErrInvalidInput", bad, err)
		}
	}

	// Bad input validation checks (F23).
	if _, err := svc.SaveMeetingType(ctx, owner, SaveMeetingTypeInput{ID: "bad", YAMLContent: "title: [broken"}); !errors.Is(err, model.ErrInvalidInput) {
		t.Fatalf("bad YAML err = %v, want ErrInvalidInput", err)
	}
	if _, err := svc.SaveMeetingType(ctx, owner, SaveMeetingTypeInput{ID: "nul\x00id", YAMLContent: "title: Ok\n"}); !errors.Is(err, model.ErrInvalidInput) {
		t.Fatalf("NUL id err = %v, want ErrInvalidInput", err)
	}
	if _, _, err := svc.CreateRun(ctx, owner, CreateRunInput{
		ID: "ov", TemplateID: "type-a", ResolvedTemplateYAML: "title: Ok\n",
		StartedAt: clock, DurationMinutes: 99999999, InitialEventID: "e1", InitialPath: "s/a",
	}); !errors.Is(err, model.ErrInvalidInput) {
		t.Fatalf("overflow duration err = %v, want ErrInvalidInput", err)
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
