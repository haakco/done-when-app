package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
)

// Every read of a run loads all of its events and notes, so both are bounded.
const (
	MaxEventsPerRun = 10000
	MaxNotesPerRun  = 1000
)

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// NoteConflictError reports that a note write did not use the stored revision plus one
// and carries the authoritative current note (revision 0 when no note is stored yet).
type NoteConflictError struct {
	Current   model.RunNote
	ChangeSeq int64
}

func (e *NoteConflictError) Error() string {
	return fmt.Sprintf("note revision conflict: current revision is %d", e.Current.Revision)
}

func (e *NoteConflictError) Unwrap() error {
	return model.ErrConflict
}

// RollCallConflictError reports that a roll-call write did not use the stored revision plus one
// and carries the authoritative current roll call (revision 0 when none is stored yet).
type RollCallConflictError struct {
	Current   model.RunRollCall
	ChangeSeq int64
}

func (e *RollCallConflictError) Error() string {
	return fmt.Sprintf("roll call revision conflict: current revision is %d", e.Current.Revision)
}

func (e *RollCallConflictError) Unwrap() error {
	return model.ErrConflict
}

// AppendEvents inserts new timing events atomically with monotonic server-assigned seqs.
// Existing event IDs on the same run are returned unchanged without duplicating rows.
func (s *Store) AppendEvents(ctx context.Context, owner model.Owner, runID string, events []service.EventBatchItem, now time.Time) ([]model.TimingEvent, int64, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return nil, 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("store: begin append events: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return nil, 0, err
	}
	changeSeq, err := lockOpenRun(ctx, tx, owner, runID)
	if err != nil {
		return nil, 0, err
	}
	existing, err := loadExistingEventsByID(ctx, tx, runID, eventIDs(events))
	if err != nil {
		return nil, 0, err
	}
	nextSeq, err := maxEventSeq(ctx, tx, runID)
	if err != nil {
		return nil, 0, err
	}
	result, wroteAny, err := insertBatchEvents(ctx, tx, runID, events, existing, nextSeq, now)
	if err != nil {
		return nil, 0, err
	}
	if wroteAny {
		activePath, hasEvents, err := deriveActivePath(ctx, tx, runID)
		if err != nil {
			return nil, 0, err
		}
		if hasEvents {
			changeSeq, err = bumpRunChangeSeqAndActivePath(ctx, tx, owner, runID, activePath, now)
		} else {
			changeSeq, err = bumpRunChangeSeq(ctx, tx, owner, runID, now)
		}
		if err != nil {
			return nil, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("store: commit append events: %w", err)
	}
	return result, changeSeq, nil
}

func eventIDs(items []service.EventBatchItem) []string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	return ids
}

func loadExistingEventsByID(ctx context.Context, tx pgx.Tx, runID string, ids []string) (map[string]model.TimingEvent, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, run_id, seq, path, event_type, timestamp, created_at
		FROM meeting_timing_events
		WHERE id = ANY($1)`,
		ids,
	)
	if err != nil {
		return nil, fmt.Errorf("store: query existing events: %w", err)
	}
	defer rows.Close()

	out := make(map[string]model.TimingEvent, len(ids))
	for rows.Next() {
		var ev model.TimingEvent
		if err := rows.Scan(&ev.ID, &ev.RunID, &ev.Seq, &ev.Path, &ev.EventType, &ev.Timestamp, &ev.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan existing event: %w", err)
		}
		if ev.RunID != runID {
			return nil, fmt.Errorf("%w: event id belongs to another run", model.ErrConflict)
		}
		out[ev.ID] = ev
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate existing events: %w", err)
	}
	return out, nil
}

func maxEventSeq(ctx context.Context, tx pgx.Tx, runID string) (int64, error) {
	var maxSeq int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(seq), 0) FROM meeting_timing_events WHERE run_id = $1`, runID).Scan(&maxSeq); err != nil {
		return 0, fmt.Errorf("store: read max event seq: %w", err)
	}
	return maxSeq, nil
}

func insertBatchEvents(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	items []service.EventBatchItem,
	existing map[string]model.TimingEvent,
	maxSeq int64,
	now time.Time,
) ([]model.TimingEvent, bool, error) {
	out := make([]model.TimingEvent, 0, len(items))
	nextSeq := maxSeq
	wroteAny := false
	for _, item := range items {
		if prev, ok := existing[item.ID]; ok {
			out = append(out, prev)
			continue
		}
		if nextSeq >= MaxEventsPerRun {
			return nil, false, fmt.Errorf("%w: a meeting run keeps at most %d events", model.ErrLimitReached, MaxEventsPerRun)
		}
		nextSeq++
		ev := model.TimingEvent{
			ID:        item.ID,
			RunID:     runID,
			Seq:       nextSeq,
			Path:      item.Path,
			EventType: item.EventType,
			Timestamp: item.Timestamp,
			CreatedAt: now,
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO meeting_timing_events (id, run_id, seq, path, event_type, timestamp, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (id) DO NOTHING`,
			ev.ID, ev.RunID, ev.Seq, ev.Path, ev.EventType, ev.Timestamp, ev.CreatedAt,
		)
		if err != nil {
			return nil, false, fmt.Errorf("store: insert timing event: %w", err)
		}
		if tag.RowsAffected() == 0 {
			nextSeq--
			prev, err := loadEventByID(ctx, tx, ev.ID)
			if err != nil {
				return nil, false, err
			}
			if prev.RunID != runID {
				return nil, false, fmt.Errorf("%w: event id belongs to another run", model.ErrConflict)
			}
			existing[prev.ID] = prev
			out = append(out, prev)
			continue
		}
		existing[ev.ID] = ev
		out = append(out, ev)
		wroteAny = true
	}
	return out, wroteAny, nil
}

func loadEventByID(ctx context.Context, tx pgx.Tx, id string) (model.TimingEvent, error) {
	var ev model.TimingEvent
	err := tx.QueryRow(ctx, `
		SELECT id, run_id, seq, path, event_type, timestamp, created_at
		FROM meeting_timing_events
		WHERE id = $1`,
		id,
	).Scan(&ev.ID, &ev.RunID, &ev.Seq, &ev.Path, &ev.EventType, &ev.Timestamp, &ev.CreatedAt)
	if err != nil {
		return model.TimingEvent{}, fmt.Errorf("store: load conflicting event: %w", err)
	}
	return ev, nil
}

// UpsertNote saves a note only when params.Revision is the stored revision plus one (1 for a new note).
// Content identical to the stored note is a safe retry and returns it unchanged at any revision.
// Every other write returns *NoteConflictError with the authoritative current note.
func (s *Store) UpsertNote(ctx context.Context, owner model.Owner, params service.UpsertNoteParams) (model.RunNote, int64, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return model.RunNote{}, 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.RunNote{}, 0, fmt.Errorf("store: begin upsert note: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return model.RunNote{}, 0, err
	}
	changeSeq, err := lockOpenRun(ctx, tx, owner, params.RunID)
	if err != nil {
		return model.RunNote{}, 0, err
	}
	note, wrote, err := upsertNoteTx(ctx, tx, params)
	if err != nil {
		var conflictErr *NoteConflictError
		if errors.As(err, &conflictErr) {
			conflictErr.ChangeSeq = changeSeq
		}
		return model.RunNote{}, 0, err
	}
	if wrote {
		changeSeq, err = bumpRunChangeSeq(ctx, tx, owner, params.RunID, params.Now)
		if err != nil {
			return model.RunNote{}, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.RunNote{}, 0, fmt.Errorf("store: commit upsert note: %w", err)
	}
	return note, changeSeq, nil
}

func upsertNoteTx(ctx context.Context, tx pgx.Tx, params service.UpsertNoteParams) (model.RunNote, bool, error) {
	var existing model.RunNote
	err := tx.QueryRow(ctx, `
		SELECT id, run_id, path, kind, body, revision, created_at, updated_at
		FROM meeting_run_notes
		WHERE run_id = $1 AND id = $2
		FOR UPDATE`,
		params.RunID, params.ID,
	).Scan(&existing.ID, &existing.RunID, &existing.Path, &existing.Kind, &existing.Body, &existing.Revision, &existing.CreatedAt, &existing.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return insertNoteTx(ctx, tx, params)
	}
	if err != nil {
		return model.RunNote{}, false, fmt.Errorf("store: lock note: %w", err)
	}
	if sameNoteContent(existing, params) {
		return existing, false, nil
	}
	if params.Revision != existing.Revision+1 {
		return existing, false, &NoteConflictError{Current: existing}
	}
	var updated model.RunNote
	err = tx.QueryRow(ctx, `
		UPDATE meeting_run_notes
		SET path = $3, kind = $4, body = $5, revision = $6, updated_at = $7
		WHERE run_id = $1 AND id = $2
		RETURNING id, run_id, path, kind, body, revision, created_at, updated_at`,
		params.RunID, params.ID, params.Path, params.Kind, params.Body, params.Revision, params.Now,
	).Scan(&updated.ID, &updated.RunID, &updated.Path, &updated.Kind, &updated.Body, &updated.Revision, &updated.CreatedAt, &updated.UpdatedAt)
	if err != nil {
		return model.RunNote{}, false, fmt.Errorf("store: update note: %w", err)
	}
	return updated, true, nil
}

func sameNoteContent(existing model.RunNote, params service.UpsertNoteParams) bool {
	samePath := existing.Path == nil && params.Path == nil ||
		existing.Path != nil && params.Path != nil && *existing.Path == *params.Path
	return samePath && existing.Kind == params.Kind && existing.Body == params.Body
}

// insertNoteTx relies on the caller holding the run row lock, so no other writer can add the same note.
func insertNoteTx(ctx context.Context, tx pgx.Tx, params service.UpsertNoteParams) (model.RunNote, bool, error) {
	if params.Revision != 1 {
		none := model.RunNote{ID: params.ID, RunID: params.RunID, Path: params.Path, Kind: params.Kind}
		return none, false, &NoteConflictError{Current: none}
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM meeting_run_notes WHERE run_id = $1`, params.RunID).Scan(&count); err != nil {
		return model.RunNote{}, false, fmt.Errorf("store: count notes: %w", err)
	}
	if count >= MaxNotesPerRun {
		return model.RunNote{}, false, fmt.Errorf("%w: a meeting run keeps at most %d notes", model.ErrLimitReached, MaxNotesPerRun)
	}
	var note model.RunNote
	err := tx.QueryRow(ctx, `
		INSERT INTO meeting_run_notes (id, run_id, path, kind, body, revision, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
		RETURNING id, run_id, path, kind, body, revision, created_at, updated_at`,
		params.ID, params.RunID, params.Path, params.Kind, params.Body, params.Revision, params.Now,
	).Scan(&note.ID, &note.RunID, &note.Path, &note.Kind, &note.Body, &note.Revision, &note.CreatedAt, &note.UpdatedAt)
	if err != nil {
		return model.RunNote{}, false, fmt.Errorf("store: insert note: %w", err)
	}
	return note, true, nil
}

// UpsertRollCall saves roll call data only when params.Revision is the stored revision plus one (1 for the first).
// Data identical to the stored roll call is a safe retry and returns it unchanged at any revision.
// Every other write returns *RollCallConflictError with the authoritative current roll call.
func (s *Store) UpsertRollCall(ctx context.Context, owner model.Owner, params service.UpsertRollCallParams) (model.RunRollCall, int64, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return model.RunRollCall{}, 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.RunRollCall{}, 0, fmt.Errorf("store: begin upsert roll call: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return model.RunRollCall{}, 0, err
	}
	changeSeq, err := lockOpenRun(ctx, tx, owner, params.RunID)
	if err != nil {
		return model.RunRollCall{}, 0, err
	}
	rc, wrote, err := upsertRollCallTx(ctx, tx, params)
	if err != nil {
		var conflictErr *RollCallConflictError
		if errors.As(err, &conflictErr) {
			conflictErr.ChangeSeq = changeSeq
		}
		return model.RunRollCall{}, 0, err
	}
	if wrote {
		changeSeq, err = bumpRunChangeSeq(ctx, tx, owner, params.RunID, params.Now)
		if err != nil {
			return model.RunRollCall{}, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.RunRollCall{}, 0, fmt.Errorf("store: commit upsert roll call: %w", err)
	}
	return rc, changeSeq, nil
}

func upsertRollCallTx(ctx context.Context, tx pgx.Tx, params service.UpsertRollCallParams) (model.RunRollCall, bool, error) {
	existing, found, err := loadRollCallForUpdate(ctx, tx, params.RunID)
	if err != nil {
		return model.RunRollCall{}, false, err
	}
	if found && sameRollCallData(existing.Data, params.Data) {
		return existing, false, nil
	}
	if params.Revision != existing.Revision+1 {
		return existing, false, &RollCallConflictError{Current: existing}
	}
	raw, err := json.Marshal(params.Data)
	if err != nil {
		return model.RunRollCall{}, false, fmt.Errorf("store: marshal roll call: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO meeting_run_roll_calls (run_id, data, revision, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (run_id)
		DO UPDATE SET data = EXCLUDED.data, revision = EXCLUDED.revision, updated_at = EXCLUDED.updated_at`,
		params.RunID, raw, params.Revision, params.Now,
	)
	if err != nil {
		return model.RunRollCall{}, false, fmt.Errorf("store: upsert roll call: %w", err)
	}
	return model.RunRollCall{
		RunID:     params.RunID,
		Data:      params.Data,
		Revision:  params.Revision,
		UpdatedAt: params.Now,
	}, true, nil
}

func sameRollCallData(a, b model.RollCallData) bool {
	return slices.Equal(a.Original, b.Original) &&
		slices.Equal(a.Present, b.Present) &&
		slices.Equal(a.Additional, b.Additional)
}

func loadRollCallForUpdate(ctx context.Context, tx pgx.Tx, runID string) (model.RunRollCall, bool, error) {
	var rc model.RunRollCall
	var raw []byte
	err := tx.QueryRow(ctx, `
		SELECT run_id, data, revision, updated_at
		FROM meeting_run_roll_calls
		WHERE run_id = $1
		FOR UPDATE`,
		runID,
	).Scan(&rc.RunID, &raw, &rc.Revision, &rc.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		none := model.RollCallData{Original: []string{}, Present: []string{}, Additional: []string{}}
		return model.RunRollCall{RunID: runID, Data: none}, false, nil
	}
	if err != nil {
		return model.RunRollCall{}, false, fmt.Errorf("store: lock roll call: %w", err)
	}
	if err := json.Unmarshal(raw, &rc.Data); err != nil {
		return model.RunRollCall{}, false, fmt.Errorf("store: unmarshal roll call: %w", err)
	}
	return rc, true, nil
}

// UpdateRatings upserts scores (1..10) and deletes entries where Score is nil atomically.
func (s *Store) UpdateRatings(ctx context.Context, owner model.Owner, runID string, updates []model.RatingUpdate, now time.Time) ([]model.RunRating, int64, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return nil, 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("store: begin update ratings: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return nil, 0, err
	}
	if _, err := lockOpenRun(ctx, tx, owner, runID); err != nil {
		return nil, 0, err
	}
	if err := applyRatingUpdates(ctx, tx, runID, updates, now); err != nil {
		return nil, 0, err
	}
	changeSeq, err := bumpRunChangeSeq(ctx, tx, owner, runID, now)
	if err != nil {
		return nil, 0, err
	}
	ratings, err := loadRatings(ctx, tx, runID)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("store: commit update ratings: %w", err)
	}
	return ratings, changeSeq, nil
}

func applyRatingUpdates(ctx context.Context, tx pgx.Tx, runID string, updates []model.RatingUpdate, now time.Time) error {
	for _, u := range updates {
		if u.Score == nil {
			if _, err := tx.Exec(ctx, `
				DELETE FROM meeting_run_ratings
				WHERE run_id = $1 AND path = $2 AND participant = $3`,
				runID, u.Path, u.Participant,
			); err != nil {
				return fmt.Errorf("store: delete rating: %w", err)
			}
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO meeting_run_ratings (run_id, path, participant, score, updated_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (run_id, path, participant)
			DO UPDATE SET score = EXCLUDED.score, updated_at = EXCLUDED.updated_at`,
			runID, u.Path, u.Participant, *u.Score, now,
		); err != nil {
			return fmt.Errorf("store: upsert rating: %w", err)
		}
	}
	return nil
}

func bumpRunChangeSeq(ctx context.Context, tx pgx.Tx, owner model.Owner, runID string, now time.Time) (int64, error) {
	var changeSeq int64
	err := tx.QueryRow(ctx, `
		UPDATE meeting_runs
		SET change_seq = change_seq + 1, updated_at = $4
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
		RETURNING change_seq`,
		runID, owner.Kind, owner.ID, now,
	).Scan(&changeSeq)
	if err != nil {
		return 0, fmt.Errorf("store: bump change_seq: %w", err)
	}
	return changeSeq, nil
}

func bumpRunChangeSeqAndActivePath(ctx context.Context, tx pgx.Tx, owner model.Owner, runID string, activePath *string, now time.Time) (int64, error) {
	var changeSeq int64
	err := tx.QueryRow(ctx, `
		UPDATE meeting_runs
		SET active_path = $4, change_seq = change_seq + 1, updated_at = $5
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
		RETURNING change_seq`,
		runID, owner.Kind, owner.ID, activePath, now,
	).Scan(&changeSeq)
	if err != nil {
		return 0, fmt.Errorf("store: bump change_seq and active_path: %w", err)
	}
	return changeSeq, nil
}

func deriveActivePath(ctx context.Context, q querier, runID string) (*string, bool, error) {
	rows, err := q.Query(ctx, `
		SELECT path, event_type
		FROM meeting_timing_events
		WHERE run_id = $1
		ORDER BY seq ASC`,
		runID,
	)
	if err != nil {
		return nil, false, fmt.Errorf("store: load events for active path: %w", err)
	}
	defer rows.Close()

	var events []model.TimingEvent
	for rows.Next() {
		var ev model.TimingEvent
		if err := rows.Scan(&ev.Path, &ev.EventType); err != nil {
			return nil, false, fmt.Errorf("store: scan event for active path: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("store: iterate events for active path: %w", err)
	}
	return model.DeriveActivePath(events), len(events) > 0, nil
}

func loadEvents(ctx context.Context, q querier, runID string, sinceSeq int64) ([]model.TimingEvent, error) {
	rows, err := q.Query(ctx, `
		SELECT id, run_id, seq, path, event_type, timestamp, created_at
		FROM meeting_timing_events
		WHERE run_id = $1 AND seq > $2
		ORDER BY seq ASC`,
		runID, sinceSeq,
	)
	if err != nil {
		return nil, fmt.Errorf("store: load events: %w", err)
	}
	defer rows.Close()

	out := []model.TimingEvent{}
	for rows.Next() {
		var ev model.TimingEvent
		if err := rows.Scan(&ev.ID, &ev.RunID, &ev.Seq, &ev.Path, &ev.EventType, &ev.Timestamp, &ev.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan event: %w", err)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func loadNotes(ctx context.Context, q querier, runID string) ([]model.RunNote, error) {
	rows, err := q.Query(ctx, `
		SELECT id, run_id, path, kind, body, revision, created_at, updated_at
		FROM meeting_run_notes
		WHERE run_id = $1
		ORDER BY created_at ASC, id ASC`,
		runID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: load notes: %w", err)
	}
	defer rows.Close()

	out := []model.RunNote{}
	for rows.Next() {
		var note model.RunNote
		if err := rows.Scan(&note.ID, &note.RunID, &note.Path, &note.Kind, &note.Body, &note.Revision, &note.CreatedAt, &note.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan note: %w", err)
		}
		out = append(out, note)
	}
	return out, rows.Err()
}

func loadRollCall(ctx context.Context, q querier, runID string) (*model.RunRollCall, error) {
	var rc model.RunRollCall
	var raw []byte
	err := q.QueryRow(ctx, `
		SELECT run_id, data, revision, updated_at
		FROM meeting_run_roll_calls
		WHERE run_id = $1`,
		runID,
	).Scan(&rc.RunID, &raw, &rc.Revision, &rc.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: load roll call: %w", err)
	}
	if err := json.Unmarshal(raw, &rc.Data); err != nil {
		return nil, fmt.Errorf("store: unmarshal roll call: %w", err)
	}
	return &rc, nil
}

func loadRatings(ctx context.Context, q querier, runID string) ([]model.RunRating, error) {
	rows, err := q.Query(ctx, `
		SELECT run_id, path, participant, score, updated_at
		FROM meeting_run_ratings
		WHERE run_id = $1
		ORDER BY path ASC, participant ASC`,
		runID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: load ratings: %w", err)
	}
	defer rows.Close()

	out := []model.RunRating{}
	for rows.Next() {
		var r model.RunRating
		if err := rows.Scan(&r.RunID, &r.Path, &r.Participant, &r.Score, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan rating: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
