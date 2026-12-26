package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
)

const runColumns = `id, template_id, template_hash, resolved_template_yaml, started_at, duration_minutes, active_path, completed_at, change_seq, finish_summary, created_at, updated_at`

// CreateRun inserts a new run, its initial activated event, and updates latest_run_id atomically.
// Retrying with the same run ID for the same owner returns the existing run and events.
func (s *Store) CreateRun(ctx context.Context, owner model.Owner, params service.CreateRunParams) (model.MeetingRun, []model.TimingEvent, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return model.MeetingRun{}, nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.MeetingRun{}, nil, fmt.Errorf("store: begin create run: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return model.MeetingRun{}, nil, err
	}
	inserted, err := insertRunIfAbsent(ctx, tx, owner, params.Run)
	if err != nil {
		return model.MeetingRun{}, nil, err
	}
	if !inserted {
		return loadExistingRunOnRetry(ctx, tx, owner, params.Run.ID)
	}
	if err := insertInitialRunState(ctx, tx, owner, params); err != nil {
		return model.MeetingRun{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.MeetingRun{}, nil, fmt.Errorf("store: commit create run: %w", err)
	}
	return params.Run, []model.TimingEvent{params.InitialEvent}, nil
}

func insertRunIfAbsent(ctx context.Context, tx pgx.Tx, owner model.Owner, run model.MeetingRun) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO meeting_runs (
			id, owner_kind, owner_id, template_id, template_hash, resolved_template_yaml,
			started_at, duration_minutes, active_path, change_seq, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (id) DO NOTHING`,
		run.ID, owner.Kind, owner.ID, run.TemplateID, run.TemplateHash, run.ResolvedTemplateYAML,
		run.StartedAt, run.DurationMinutes, run.ActivePath, run.ChangeSeq, run.CreatedAt, run.UpdatedAt,
	)
	if err != nil {
		return false, fmt.Errorf("store: insert run: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertInitialRunState(ctx context.Context, tx pgx.Tx, owner model.Owner, params service.CreateRunParams) error {
	ev := params.InitialEvent
	tag, err := tx.Exec(ctx, `
		INSERT INTO meeting_timing_events (id, run_id, seq, path, event_type, timestamp, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO NOTHING`,
		ev.ID, ev.RunID, ev.Seq, ev.Path, ev.EventType, ev.Timestamp, ev.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("store: insert initial event: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: initial event id already exists", model.ErrConflict)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO meeting_session_state (owner_kind, owner_id, latest_run_id, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (owner_kind, owner_id)
		DO UPDATE SET latest_run_id = EXCLUDED.latest_run_id, updated_at = EXCLUDED.updated_at`,
		owner.Kind, owner.ID, params.Run.ID, params.Run.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("store: upsert session state: %w", err)
	}
	return nil
}

func loadExistingRunOnRetry(ctx context.Context, tx pgx.Tx, owner model.Owner, runID string) (model.MeetingRun, []model.TimingEvent, error) {
	run, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM meeting_runs WHERE id = $1 AND owner_kind = $2 AND owner_id = $3`, runID, owner.Kind, owner.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MeetingRun{}, nil, fmt.Errorf("%w: run id already exists", model.ErrConflict)
	}
	if err != nil {
		return model.MeetingRun{}, nil, fmt.Errorf("store: load existing run: %w", err)
	}
	events, err := loadEvents(ctx, tx, run.ID, 0)
	if err != nil {
		return model.MeetingRun{}, nil, err
	}
	return run, events, nil
}

// GetRunSnapshot loads a complete owner-scoped run snapshot with events where seq > sinceSeq.
func (s *Store) GetRunSnapshot(ctx context.Context, owner model.Owner, runID string, sinceSeq int64) (model.RunSnapshot, error) {
	if err := s.checkActiveLinkOwnerRead(ctx, owner); err != nil {
		return model.RunSnapshot{}, err
	}
	run, err := scanRun(s.pool.QueryRow(ctx, `
		SELECT `+runColumns+`
		FROM meeting_runs
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3`,
		runID, owner.Kind, owner.ID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.RunSnapshot{}, model.ErrNotFound
	}
	if err != nil {
		return model.RunSnapshot{}, fmt.Errorf("store: get run: %w", err)
	}
	return s.loadSnapshotChildren(ctx, run, sinceSeq)
}

// GetRunByShareTokenHash loads a read-only run snapshot by share token hash without owner fields.
func (s *Store) GetRunByShareTokenHash(ctx context.Context, tokenHash string, sinceSeq int64) (model.RunSnapshot, error) {
	run, err := scanRun(s.pool.QueryRow(ctx, `
		SELECT `+runColumns+`
		FROM meeting_runs
		WHERE share_token_hash = $1`,
		tokenHash,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.RunSnapshot{}, model.ErrNotFound
	}
	if err != nil {
		return model.RunSnapshot{}, fmt.Errorf("store: get run by share token: %w", err)
	}
	return s.loadSnapshotChildren(ctx, run, sinceSeq)
}

func (s *Store) loadSnapshotChildren(ctx context.Context, run model.MeetingRun, sinceSeq int64) (model.RunSnapshot, error) {
	events, err := loadEvents(ctx, s.pool, run.ID, sinceSeq)
	if err != nil {
		return model.RunSnapshot{}, err
	}
	if sinceSeq == 0 {
		if len(events) > 0 {
			run.ActivePath = model.DeriveActivePath(events)
		}
	} else {
		activePath, hasEvents, err := deriveActivePath(ctx, s.pool, run.ID)
		if err != nil {
			return model.RunSnapshot{}, err
		}
		if hasEvents {
			run.ActivePath = activePath
		}
	}
	notes, err := loadNotes(ctx, s.pool, run.ID)
	if err != nil {
		return model.RunSnapshot{}, err
	}
	rollCall, err := loadRollCall(ctx, s.pool, run.ID)
	if err != nil {
		return model.RunSnapshot{}, err
	}
	ratings, err := loadRatings(ctx, s.pool, run.ID)
	if err != nil {
		return model.RunSnapshot{}, err
	}
	return model.RunSnapshot{
		Run:      run,
		Events:   events,
		Notes:    notes,
		RollCall: rollCall,
		Ratings:  ratings,
	}, nil
}

// UpdateRunBounds updates started_at and duration_minutes on an open run without editing events.
func (s *Store) UpdateRunBounds(ctx context.Context, owner model.Owner, params service.UpdateBoundsParams) (model.MeetingRun, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return model.MeetingRun{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.MeetingRun{}, fmt.Errorf("store: begin update bounds: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return model.MeetingRun{}, err
	}
	if _, err := lockOpenRun(ctx, tx, owner, params.RunID); err != nil {
		return model.MeetingRun{}, err
	}
	run, err := scanRun(tx.QueryRow(ctx, `
		UPDATE meeting_runs
		SET started_at = $4, duration_minutes = $5, change_seq = change_seq + 1, updated_at = $6
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
		RETURNING `+runColumns,
		params.RunID, owner.Kind, owner.ID, params.StartedAt, params.DurationMinutes, params.Now,
	))
	if err != nil {
		return model.MeetingRun{}, fmt.Errorf("store: update run bounds: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return model.MeetingRun{}, fmt.Errorf("store: commit update bounds: %w", err)
	}
	return run, nil
}

// FinishRun idempotently marks a run completed and saves finish_summary.
func (s *Store) FinishRun(ctx context.Context, owner model.Owner, params service.FinishRunParams) (model.MeetingRun, bool, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return model.MeetingRun{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.MeetingRun{}, false, fmt.Errorf("store: begin finish run: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return model.MeetingRun{}, false, err
	}
	existing, err := scanRun(tx.QueryRow(ctx, `
		SELECT `+runColumns+`
		FROM meeting_runs
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
		FOR UPDATE`,
		params.RunID, owner.Kind, owner.ID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MeetingRun{}, false, model.ErrNotFound
	}
	if err != nil {
		return model.MeetingRun{}, false, fmt.Errorf("store: lock run for finish: %w", err)
	}
	if existing.CompletedAt != nil {
		return existing, false, nil
	}
	rawSummary, err := json.Marshal(params.Summary)
	if err != nil {
		return model.MeetingRun{}, false, fmt.Errorf("store: marshal finish summary: %w", err)
	}
	updated, err := scanRun(tx.QueryRow(ctx, `
		UPDATE meeting_runs
		SET completed_at = $4, finish_summary = $5, change_seq = change_seq + 1, updated_at = $6
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
		RETURNING `+runColumns,
		params.RunID, owner.Kind, owner.ID, params.CompletedAt, rawSummary, params.Now,
	))
	if err != nil {
		return model.MeetingRun{}, false, fmt.Errorf("store: finish run update: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return model.MeetingRun{}, false, fmt.Errorf("store: commit finish run: %w", err)
	}
	return updated, true, nil
}

// EnsureShareToken returns an existing share token when rotate is false, or atomically stores
// and returns the newly generated token and hash when absent or when rotate is true.
func (s *Store) EnsureShareToken(ctx context.Context, owner model.Owner, runID, token, tokenHash string, rotate bool, now time.Time) (string, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("store: begin ensure share token: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return "", err
	}
	var stored string
	if rotate {
		err = tx.QueryRow(ctx, `
			UPDATE meeting_runs
			SET share_token_hash = $4, share_token = $5, updated_at = $6
			WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
			RETURNING share_token`,
			runID, owner.Kind, owner.ID, tokenHash, token, now,
		).Scan(&stored)
	} else {
		err = tx.QueryRow(ctx, `
			UPDATE meeting_runs
			SET share_token_hash = CASE WHEN share_token IS NOT NULL AND share_token <> '' THEN share_token_hash ELSE $4 END,
			    share_token      = CASE WHEN share_token IS NOT NULL AND share_token <> '' THEN share_token ELSE $5 END,
			    updated_at       = CASE WHEN share_token IS NOT NULL AND share_token <> '' THEN updated_at ELSE $6 END
			WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
			RETURNING share_token`,
			runID, owner.Kind, owner.ID, tokenHash, token, now,
		).Scan(&stored)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", model.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: ensure share token: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("store: commit ensure share token: %w", err)
	}
	return stored, nil
}

// DeleteRun removes a run and all child records in one transaction; latest_run_id becomes NULL via FK.
// Returns the next monotonic revision (deleted change_seq + 1) for realtime notifications.
func (s *Store) DeleteRun(ctx context.Context, owner model.Owner, runID string, now time.Time) (int64, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("store: begin delete run: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return 0, err
	}
	var prevChangeSeq int64
	err = tx.QueryRow(ctx, `
		DELETE FROM meeting_runs
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
		RETURNING change_seq`,
		runID, owner.Kind, owner.ID,
	).Scan(&prevChangeSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, model.ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("store: delete run: %w", err)
	}
	_, err = tx.Exec(ctx, `
		UPDATE meeting_session_state
		SET updated_at = $3
		WHERE owner_kind = $1 AND owner_id = $2 AND latest_run_id IS NULL`,
		owner.Kind, owner.ID, now,
	)
	if err != nil {
		return 0, fmt.Errorf("store: touch session state after delete: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("store: commit delete run: %w", err)
	}
	return prevChangeSeq + 1, nil
}

func lockOpenRun(ctx context.Context, tx pgx.Tx, owner model.Owner, runID string) (int64, error) {
	changeSeq, completedAt, err := lockRun(ctx, tx, owner, runID)
	if err != nil {
		return 0, err
	}
	if completedAt != nil {
		return 0, model.ErrRunFinished
	}
	return changeSeq, nil
}

// lockRun locks an open or finished run and returns its change sequence and finish time.
func lockRun(ctx context.Context, tx pgx.Tx, owner model.Owner, runID string) (int64, *time.Time, error) {
	var changeSeq int64
	var completedAt *time.Time
	err := tx.QueryRow(ctx, `
		SELECT change_seq, completed_at
		FROM meeting_runs
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3
		FOR UPDATE`,
		runID, owner.Kind, owner.ID,
	).Scan(&changeSeq, &completedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, model.ErrNotFound
	}
	if err != nil {
		return 0, nil, fmt.Errorf("store: lock run: %w", err)
	}
	return changeSeq, completedAt, nil
}

func scanRun(row pgx.Row) (model.MeetingRun, error) {
	var run model.MeetingRun
	var rawSummary []byte
	err := row.Scan(
		&run.ID, &run.TemplateID, &run.TemplateHash, &run.ResolvedTemplateYAML,
		&run.StartedAt, &run.DurationMinutes, &run.ActivePath, &run.CompletedAt,
		&run.ChangeSeq, &rawSummary, &run.CreatedAt, &run.UpdatedAt,
	)
	if err != nil {
		return model.MeetingRun{}, err
	}
	if len(rawSummary) > 0 {
		var summary model.FinishSummary
		if err := json.Unmarshal(rawSummary, &summary); err != nil {
			return model.MeetingRun{}, fmt.Errorf("store: unmarshal finish summary: %w", err)
		}
		run.FinishSummary = &summary
	}
	return run, nil
}
