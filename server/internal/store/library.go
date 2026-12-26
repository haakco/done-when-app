package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
)

// LoadLibraryData fetches latest_run_id, current run, and bounded pages of meeting types and runs scoped strictly to owner.
func (s *Store) LoadLibraryData(ctx context.Context, owner model.Owner, page model.PageParams) (service.LibraryData, error) {
	if err := s.checkActiveLinkOwnerRead(ctx, owner); err != nil {
		return service.LibraryData{}, err
	}
	limit := page.Limit
	if limit <= 0 {
		limit = model.DefaultPageLimit
	}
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

	if latestRunID != nil {
		cur, err := s.loadOwnerRunByID(ctx, owner, *latestRunID)
		if err != nil {
			return service.LibraryData{}, err
		}
		data.CurrentRun = cur
	}

	types, err := s.loadPagedOwnerTypes(ctx, owner, limit, page.Offset)
	if err != nil {
		return service.LibraryData{}, err
	}
	data.Types = types

	unfinished, err := s.loadPagedOwnerRuns(ctx, owner, false, limit, page.Offset)
	if err != nil {
		return service.LibraryData{}, err
	}
	completed, err := s.loadPagedOwnerRuns(ctx, owner, true, limit, page.Offset)
	if err != nil {
		return service.LibraryData{}, err
	}
	data.Runs = append(unfinished, completed...)
	return data, nil
}

func (s *Store) loadOwnerRunByID(ctx context.Context, owner model.Owner, runID string) (*model.MeetingRun, error) {
	run, err := scanRun(s.pool.QueryRow(ctx, `
		SELECT `+runColumns+`
		FROM meeting_runs
		WHERE id = $1 AND owner_kind = $2 AND owner_id = $3`,
		runID, owner.Kind, owner.ID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: load current run: %w", err)
	}
	return &run, nil
}

func (s *Store) loadPagedOwnerTypes(ctx context.Context, owner model.Owner, limit, offset int) ([]model.MeetingType, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
		FROM meeting_types mt
		WHERE mt.owner_kind = $1 AND mt.owner_id = $2
		  AND (
		      mt.deleted_at IS NULL
		      OR EXISTS (
		          SELECT 1 FROM meeting_runs r
		          WHERE r.owner_kind = mt.owner_kind
		            AND r.owner_id = mt.owner_id
		            AND r.template_id = mt.id
		      )
		  )
		ORDER BY mt.id ASC
		LIMIT $3 OFFSET $4`,
		owner.Kind, owner.ID, limit, offset,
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

func (s *Store) loadPagedOwnerRuns(ctx context.Context, owner model.Owner, completed bool, limit, offset int) ([]model.MeetingRun, error) {
	query := `
		SELECT ` + runColumns + `
		FROM meeting_runs
		WHERE owner_kind = $1 AND owner_id = $2 AND completed_at IS NULL
		ORDER BY started_at DESC, id ASC
		LIMIT $3 OFFSET $4`
	if completed {
		query = `
			SELECT ` + runColumns + `
			FROM meeting_runs
			WHERE owner_kind = $1 AND owner_id = $2 AND completed_at IS NOT NULL
			ORDER BY completed_at DESC, started_at DESC, id ASC
			LIMIT $3 OFFSET $4`
	}
	rows, err := s.pool.Query(ctx, query, owner.Kind, owner.ID, limit, offset)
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

type claimedTypeMapping struct {
	oldID   string
	newID   string
	renamed bool
}

// ClaimOwnerLink atomically revokes linkOwner and moves all link-owned meeting data to accountOwner.
// Clashing meeting type IDs are preserved under unique renamed IDs and claimed runs are repointed.
func (s *Store) ClaimOwnerLink(ctx context.Context, linkOwner, accountOwner model.Owner, now time.Time) (service.ClaimOutcome, error) {
	if err := s.ensureClaimedOwnerLinksTable(ctx); err != nil {
		return service.ClaimOutcome{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return service.ClaimOutcome{}, fmt.Errorf("store: begin claim owner link: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAndRevokeLinkOwnerForClaimTx(ctx, tx, linkOwner, accountOwner, now); err != nil {
		return service.ClaimOutcome{}, err
	}
	movedTypes, renamedTypes, renames, err := claimMeetingTypesTx(ctx, tx, linkOwner, accountOwner, now)
	if err != nil {
		return service.ClaimOutcome{}, err
	}
	if err := repointRenamedLinkRunsTx(ctx, tx, linkOwner, renames, now); err != nil {
		return service.ClaimOutcome{}, err
	}
	movedRuns, activeRuns, err := claimRunsTx(ctx, tx, linkOwner, accountOwner, now)
	if err != nil {
		return service.ClaimOutcome{}, err
	}
	updatedSession, err := claimSessionStateTx(ctx, tx, linkOwner, accountOwner, now)
	if err != nil {
		return service.ClaimOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return service.ClaimOutcome{}, fmt.Errorf("store: commit claim owner link: %w", err)
	}
	return service.ClaimOutcome{
		Result: model.ClaimResult{
			MovedTypes:           movedTypes,
			RenamedConflictTypes: renamedTypes,
			SkippedConflictTypes: 0,
			MovedRuns:            movedRuns,
			UpdatedSessionState:  updatedSession,
		},
		ActiveRuns: activeRuns,
	}, nil
}

func claimMeetingTypesTx(
	ctx context.Context,
	tx pgx.Tx,
	linkOwner, accountOwner model.Owner,
	now time.Time,
) (int, int, map[string]string, error) {
	accountIDs, err := loadOwnerTypeIDSetTx(ctx, tx, accountOwner)
	if err != nil {
		return 0, 0, nil, err
	}
	linkIDs, err := loadOwnerTypeIDsTx(ctx, tx, linkOwner)
	if err != nil {
		return 0, 0, nil, err
	}
	mappings, renamedCount, renames, err := planTypeClaimMappings(linkIDs, accountIDs)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, m := range mappings {
		if err := copyClaimedTypeAndVersionsTx(ctx, tx, linkOwner, accountOwner, m.oldID, m.newID, now); err != nil {
			return 0, 0, nil, err
		}
	}
	if len(linkIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM meeting_types WHERE owner_kind = $1 AND owner_id = $2`,
			linkOwner.Kind, linkOwner.ID,
		); err != nil {
			return 0, 0, nil, fmt.Errorf("store: delete claimed link types: %w", err)
		}
	}
	return len(mappings), renamedCount, renames, nil
}

func loadOwnerTypeIDSetTx(ctx context.Context, tx pgx.Tx, owner model.Owner) (map[string]struct{}, error) {
	ids, err := loadOwnerTypeIDsTx(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set, nil
}

func loadOwnerTypeIDsTx(ctx context.Context, tx pgx.Tx, owner model.Owner) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT id
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2
		ORDER BY id ASC
		FOR UPDATE`,
		owner.Kind, owner.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: query owner type ids: %w", err)
	}
	defer rows.Close()

	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan owner type id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func planTypeClaimMappings(linkIDs []string, accountIDs map[string]struct{}) ([]claimedTypeMapping, int, map[string]string, error) {
	mappings := make([]claimedTypeMapping, 0, len(linkIDs))
	renames := map[string]string{}
	renamedCount := 0
	for _, oldID := range linkIDs {
		if _, exists := accountIDs[oldID]; !exists {
			accountIDs[oldID] = struct{}{}
			mappings = append(mappings, claimedTypeMapping{oldID: oldID, newID: oldID})
			continue
		}
		newID, err := uniqueImportedTypeID(oldID, accountIDs)
		if err != nil {
			return nil, 0, nil, err
		}
		accountIDs[newID] = struct{}{}
		renames[oldID] = newID
		renamedCount++
		mappings = append(mappings, claimedTypeMapping{oldID: oldID, newID: newID, renamed: true})
	}
	return mappings, renamedCount, renames, nil
}

func uniqueImportedTypeID(baseID string, existing map[string]struct{}) (string, error) {
	for range 16 {
		var buf [4]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("store: generate imported type suffix: %w", err)
		}
		candidate := baseID + "-imported-" + hex.EncodeToString(buf[:])
		if _, taken := existing[candidate]; !taken {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("store: unable to allocate unique imported type id for %q", baseID)
}

func copyClaimedTypeAndVersionsTx(
	ctx context.Context,
	tx pgx.Tx,
	linkOwner, accountOwner model.Owner,
	oldID, newID string,
	now time.Time,
) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO meeting_types (owner_kind, owner_id, id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at)
		SELECT $3, $4, $7, title, yaml_content, content_hash, version, created_at, $5, deleted_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2 AND id = $6`,
		linkOwner.Kind, linkOwner.ID, accountOwner.Kind, accountOwner.ID, now, oldID, newID,
	); err != nil {
		return fmt.Errorf("store: copy claimed type %q -> %q: %w", oldID, newID, err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO meeting_type_versions (owner_kind, owner_id, type_id, version, yaml_content, content_hash, created_at)
		SELECT $3, $4, $6, version, yaml_content, content_hash, created_at
		FROM meeting_type_versions
		WHERE owner_kind = $1 AND owner_id = $2 AND type_id = $5`,
		linkOwner.Kind, linkOwner.ID, accountOwner.Kind, accountOwner.ID, oldID, newID,
	); err != nil {
		return fmt.Errorf("store: copy claimed type versions %q -> %q: %w", oldID, newID, err)
	}
	return nil
}

func repointRenamedLinkRunsTx(ctx context.Context, tx pgx.Tx, linkOwner model.Owner, renames map[string]string, now time.Time) error {
	for oldID, newID := range renames {
		if _, err := tx.Exec(ctx, `
			UPDATE meeting_runs
			SET template_id = $4, updated_at = $5
			WHERE owner_kind = $1 AND owner_id = $2 AND template_id = $3`,
			linkOwner.Kind, linkOwner.ID, oldID, newID, now,
		); err != nil {
			return fmt.Errorf("store: repoint claimed runs from %q to %q: %w", oldID, newID, err)
		}
	}
	return nil
}

func claimRunsTx(ctx context.Context, tx pgx.Tx, linkOwner, accountOwner model.Owner, now time.Time) (int, []service.ClaimedRunChange, error) {
	rows, err := tx.Query(ctx, `
		UPDATE meeting_runs
		SET owner_kind = $3, owner_id = $4, change_seq = change_seq + 1, updated_at = $5
		WHERE owner_kind = $1 AND owner_id = $2
		RETURNING id, change_seq, completed_at`,
		linkOwner.Kind, linkOwner.ID, accountOwner.Kind, accountOwner.ID, now,
	)
	if err != nil {
		return 0, nil, fmt.Errorf("store: claim runs: %w", err)
	}
	defer rows.Close()

	movedRuns := 0
	var activeRuns []service.ClaimedRunChange
	for rows.Next() {
		var id string
		var changeSeq int64
		var completedAt *time.Time
		if err := rows.Scan(&id, &changeSeq, &completedAt); err != nil {
			return 0, nil, fmt.Errorf("store: scan claimed run: %w", err)
		}
		movedRuns++
		if completedAt == nil {
			activeRuns = append(activeRuns, service.ClaimedRunChange{RunID: id, ChangeSeq: changeSeq})
		}
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("store: iterate claimed runs: %w", err)
	}
	return movedRuns, activeRuns, nil
}

func claimSessionStateTx(ctx context.Context, tx pgx.Tx, linkOwner, accountOwner model.Owner, now time.Time) (bool, error) {
	var linkLatest *string
	err := tx.QueryRow(ctx, `
		SELECT latest_run_id FROM meeting_session_state WHERE owner_kind = $1 AND owner_id = $2 FOR UPDATE`,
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
