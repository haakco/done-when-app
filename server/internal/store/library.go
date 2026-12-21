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

// LoadLibraryData fetches latest_run_id, meeting types, and runs scoped strictly to owner.
func (s *Store) LoadLibraryData(ctx context.Context, owner model.Owner) (service.LibraryData, error) {
	var data service.LibraryData
	var latestRunID *string
	err := s.pool.QueryRow(ctx, `
		SELECT latest_run_id
		FROM meeting_session_state
		WHERE owner_kind = $1 AND owner_id = $2`,
		owner.Kind, owner.ID,
	).Scan(&latestRunID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return service.LibraryData{}, fmt.Errorf("store: load session state: %w", err)
	}
	data.LatestRunID = latestRunID

	types, err := s.loadAllOwnerTypes(ctx, owner)
	if err != nil {
		return service.LibraryData{}, err
	}
	data.Types = types

	runs, err := s.loadAllOwnerRuns(ctx, owner)
	if err != nil {
		return service.LibraryData{}, err
	}
	data.Runs = runs
	return data, nil
}

func (s *Store) loadAllOwnerTypes(ctx context.Context, owner model.Owner) ([]model.MeetingType, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2
		ORDER BY id ASC`,
		owner.Kind, owner.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: load library meeting types: %w", err)
	}
	defer rows.Close()

	out := []model.MeetingType{}
	for rows.Next() {
		var mt model.MeetingType
		if err := rows.Scan(&mt.ID, &mt.Title, &mt.YAMLContent, &mt.ContentHash, &mt.Version, &mt.CreatedAt, &mt.UpdatedAt, &mt.DeletedAt); err != nil {
			return nil, fmt.Errorf("store: scan library meeting type: %w", err)
		}
		out = append(out, mt)
	}
	return out, rows.Err()
}

func (s *Store) loadAllOwnerRuns(ctx context.Context, owner model.Owner) ([]model.MeetingRun, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+runColumns+`
		FROM meeting_runs
		WHERE owner_kind = $1 AND owner_id = $2
		ORDER BY started_at DESC`,
		owner.Kind, owner.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: load library runs: %w", err)
	}
	defer rows.Close()

	out := []model.MeetingRun{}
	for rows.Next() {
		var run model.MeetingRun
		var rawSummary []byte
		if err := rows.Scan(
			&run.ID, &run.TemplateID, &run.TemplateHash, &run.ResolvedTemplateYAML,
			&run.StartedAt, &run.DurationMinutes, &run.ActivePath, &run.CompletedAt,
			&run.ChangeSeq, &rawSummary, &run.CreatedAt, &run.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("store: scan library run: %w", err)
		}
		if len(rawSummary) > 0 {
			var summary model.FinishSummary
			if err := json.Unmarshal(rawSummary, &summary); err != nil {
				return nil, fmt.Errorf("store: unmarshal library finish summary: %w", err)
			}
			run.FinishSummary = &summary
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// ClaimOwnerLink atomically moves all link-owned meeting data to accountOwner.
func (s *Store) ClaimOwnerLink(ctx context.Context, linkOwner, accountOwner model.Owner, now time.Time) (model.ClaimResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.ClaimResult{}, fmt.Errorf("store: begin claim owner link: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var result model.ClaimResult
	movedTypes, skippedTypes, err := claimMeetingTypesTx(ctx, tx, linkOwner, accountOwner, now)
	if err != nil {
		return model.ClaimResult{}, err
	}
	result.MovedTypes = movedTypes
	result.SkippedConflictTypes = skippedTypes

	runTag, err := tx.Exec(ctx, `
		UPDATE meeting_runs
		SET owner_kind = $3, owner_id = $4, updated_at = $5
		WHERE owner_kind = $1 AND owner_id = $2`,
		linkOwner.Kind, linkOwner.ID, accountOwner.Kind, accountOwner.ID, now,
	)
	if err != nil {
		return model.ClaimResult{}, fmt.Errorf("store: claim runs: %w", err)
	}
	result.MovedRuns = int(runTag.RowsAffected())

	updatedSession, err := claimSessionStateTx(ctx, tx, linkOwner, accountOwner, now)
	if err != nil {
		return model.ClaimResult{}, err
	}
	result.UpdatedSessionState = updatedSession

	if err := tx.Commit(ctx); err != nil {
		return model.ClaimResult{}, fmt.Errorf("store: commit claim owner link: %w", err)
	}
	return result, nil
}

func claimMeetingTypesTx(ctx context.Context, tx pgx.Tx, linkOwner, accountOwner model.Owner, now time.Time) (int, int, error) {
	var total int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM meeting_types WHERE owner_kind = $1 AND owner_id = $2`,
		linkOwner.Kind, linkOwner.ID,
	).Scan(&total); err != nil {
		return 0, 0, fmt.Errorf("store: count link types: %w", err)
	}
	moveIDs, err := findClaimableTypeIDs(ctx, tx, linkOwner, accountOwner)
	if err != nil {
		return 0, 0, err
	}
	if len(moveIDs) > 0 {
		if err := copyClaimedTypesAndVersions(ctx, tx, linkOwner, accountOwner, moveIDs, now); err != nil {
			return 0, 0, err
		}
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM meeting_types WHERE owner_kind = $1 AND owner_id = $2`,
		linkOwner.Kind, linkOwner.ID,
	); err != nil {
		return 0, 0, fmt.Errorf("store: delete claimed link types: %w", err)
	}
	return len(moveIDs), total - len(moveIDs), nil
}

func findClaimableTypeIDs(ctx context.Context, tx pgx.Tx, linkOwner, accountOwner model.Owner) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT l.id
		FROM meeting_types l
		WHERE l.owner_kind = $1 AND l.owner_id = $2
		  AND NOT EXISTS (
		      SELECT 1 FROM meeting_types a
		      WHERE a.owner_kind = $3 AND a.owner_id = $4 AND a.id = l.id
		  )`,
		linkOwner.Kind, linkOwner.ID, accountOwner.Kind, accountOwner.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: query claimable type ids: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan claimable type id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func copyClaimedTypesAndVersions(ctx context.Context, tx pgx.Tx, linkOwner, accountOwner model.Owner, ids []string, now time.Time) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO meeting_types (owner_kind, owner_id, id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at)
		SELECT $3, $4, id, title, yaml_content, content_hash, version, created_at, $5, deleted_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2 AND id = ANY($6)`,
		linkOwner.Kind, linkOwner.ID, accountOwner.Kind, accountOwner.ID, now, ids,
	); err != nil {
		return fmt.Errorf("store: copy claimed types: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO meeting_type_versions (owner_kind, owner_id, type_id, version, yaml_content, content_hash, created_at)
		SELECT $3, $4, type_id, version, yaml_content, content_hash, created_at
		FROM meeting_type_versions
		WHERE owner_kind = $1 AND owner_id = $2 AND type_id = ANY($5)`,
		linkOwner.Kind, linkOwner.ID, accountOwner.Kind, accountOwner.ID, ids,
	); err != nil {
		return fmt.Errorf("store: copy claimed type versions: %w", err)
	}
	return nil
}

func claimSessionStateTx(ctx context.Context, tx pgx.Tx, linkOwner, accountOwner model.Owner, now time.Time) (bool, error) {
	var linkLatest *string
	err := tx.QueryRow(ctx, `
		SELECT latest_run_id FROM meeting_session_state WHERE owner_kind = $1 AND owner_id = $2`,
		linkOwner.Kind, linkOwner.ID,
	).Scan(&linkLatest)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read link session state: %w", err)
	}
	updated := false
	if linkLatest != nil {
		tag, err := tx.Exec(ctx, `
			INSERT INTO meeting_session_state (owner_kind, owner_id, latest_run_id, updated_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (owner_kind, owner_id)
			DO UPDATE SET latest_run_id = EXCLUDED.latest_run_id, updated_at = EXCLUDED.updated_at
			WHERE meeting_session_state.latest_run_id IS NULL`,
			accountOwner.Kind, accountOwner.ID, *linkLatest, now,
		)
		if err != nil {
			return false, fmt.Errorf("store: merge session state: %w", err)
		}
		updated = tag.RowsAffected() == 1
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM meeting_session_state WHERE owner_kind = $1 AND owner_id = $2`,
		linkOwner.Kind, linkOwner.ID,
	); err != nil {
		return false, fmt.Errorf("store: delete link session state: %w", err)
	}
	return updated, nil
}
