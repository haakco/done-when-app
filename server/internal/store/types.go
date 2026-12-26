package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
)

// SaveMeetingTypeCondition holds optional optimistic concurrency guards enforced
// atomically inside Store.SaveMeetingType.
type SaveMeetingTypeCondition struct {
	ExpectedVersion   *int
	ExpectedUpdatedAt *time.Time
}

type saveMeetingTypeConditionKey struct{}

// WithSaveMeetingTypeCondition attaches an optimistic concurrency condition to ctx
// for Store.SaveMeetingType.
func WithSaveMeetingTypeCondition(ctx context.Context, cond SaveMeetingTypeCondition) context.Context {
	return context.WithValue(ctx, saveMeetingTypeConditionKey{}, cond)
}

func saveMeetingTypeConditionFromContext(ctx context.Context) (SaveMeetingTypeCondition, bool) {
	cond, ok := ctx.Value(saveMeetingTypeConditionKey{}).(SaveMeetingTypeCondition)
	return cond, ok && (cond.ExpectedVersion != nil || cond.ExpectedUpdatedAt != nil)
}

// MeetingTypeConflictError reports a failed optimistic concurrency check on SaveMeetingType
// and carries the current stored meeting type when present.
type MeetingTypeConflictError struct {
	Current *model.MeetingType
}

func (e *MeetingTypeConflictError) Error() string {
	if e.Current != nil {
		return fmt.Sprintf("meeting type conflict: current version is %d", e.Current.Version)
	}
	return "meeting type conflict: meeting type no longer exists"
}

func (e *MeetingTypeConflictError) Unwrap() error {
	return model.ErrConflict
}

// ListMeetingTypes returns a bounded page of active (non-deleted) meeting types for owner.
func (s *Store) ListMeetingTypes(ctx context.Context, owner model.Owner, page model.PageParams) ([]model.MeetingTypeSummary, error) {
	if err := s.checkActiveLinkOwnerRead(ctx, owner); err != nil {
		return nil, err
	}
	limit := page.Limit
	if limit <= 0 {
		limit = model.DefaultPageLimit
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, title, content_hash, version, created_at, updated_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2 AND deleted_at IS NULL
		ORDER BY id ASC
		LIMIT $3 OFFSET $4`,
		owner.Kind, owner.ID, limit, page.Offset,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list meeting types: %w", err)
	}
	defer rows.Close()

	out := []model.MeetingTypeSummary{}
	for rows.Next() {
		var item model.MeetingTypeSummary
		if err := rows.Scan(&item.ID, &item.Title, &item.ContentHash, &item.Version, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan meeting type summary: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate meeting types: %w", err)
	}
	return out, nil
}

// GetMeetingType returns one active (non-deleted) meeting type for owner.
func (s *Store) GetMeetingType(ctx context.Context, owner model.Owner, id string) (model.MeetingType, error) {
	if err := s.checkActiveLinkOwnerRead(ctx, owner); err != nil {
		return model.MeetingType{}, err
	}
	var mt model.MeetingType
	err := s.pool.QueryRow(ctx, `
		SELECT id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2 AND id = $3 AND deleted_at IS NULL`,
		owner.Kind, owner.ID, id,
	).Scan(&mt.ID, &mt.Title, &mt.YAMLContent, &mt.ContentHash, &mt.Version, &mt.CreatedAt, &mt.UpdatedAt, &mt.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MeetingType{}, model.ErrNotFound
	}
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: get meeting type: %w", err)
	}
	return mt, nil
}

// SaveMeetingType atomically inserts or updates a meeting type and records a version row.
// Concurrent saves for the same (owner, id) serialize on the primary key without duplicate-key errors.
// When SaveMeetingTypeCondition is attached to ctx, optimistic concurrency is enforced inside the transaction.
func (s *Store) SaveMeetingType(ctx context.Context, owner model.Owner, mt model.MeetingType, now time.Time) (model.MeetingType, error) {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return model.MeetingType{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: begin save meeting type: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return model.MeetingType{}, err
	}
	cond, hasCond := saveMeetingTypeConditionFromContext(ctx)
	expectAbsent := false
	if hasCond {
		absent, err := checkMeetingTypeConditionTx(ctx, tx, owner, mt.ID, cond)
		if err != nil {
			return model.MeetingType{}, err
		}
		expectAbsent = absent
	}

	var saved model.MeetingType
	if expectAbsent {
		saved, err = insertNewMeetingTypeOrConflictTx(ctx, tx, owner, mt, now)
		if err != nil {
			return model.MeetingType{}, err
		}
	} else {
		saved, err = upsertMeetingTypeTx(ctx, tx, owner, mt, now)
		if err != nil {
			return model.MeetingType{}, err
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO meeting_type_versions (owner_kind, owner_id, type_id, version, yaml_content, content_hash, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (owner_kind, owner_id, type_id, version) DO NOTHING`,
		owner.Kind, owner.ID, saved.ID, saved.Version, saved.YAMLContent, saved.ContentHash, now,
	)
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: insert meeting type version: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return model.MeetingType{}, fmt.Errorf("store: commit save meeting type: %w", err)
	}
	return saved, nil
}

func checkMeetingTypeConditionTx(
	ctx context.Context,
	tx pgx.Tx,
	owner model.Owner,
	id string,
	cond SaveMeetingTypeCondition,
) (bool, error) {
	var existing model.MeetingType
	err := tx.QueryRow(ctx, `
		SELECT id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2 AND id = $3
		FOR UPDATE`,
		owner.Kind, owner.ID, id,
	).Scan(
		&existing.ID, &existing.Title, &existing.YAMLContent, &existing.ContentHash,
		&existing.Version, &existing.CreatedAt, &existing.UpdatedAt, &existing.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		if (cond.ExpectedVersion != nil && *cond.ExpectedVersion > 0) || cond.ExpectedUpdatedAt != nil {
			return false, &MeetingTypeConflictError{}
		}
		return cond.ExpectedVersion != nil && *cond.ExpectedVersion == 0, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: lock meeting type for condition: %w", err)
	}
	if existing.DeletedAt != nil {
		if (cond.ExpectedVersion != nil && *cond.ExpectedVersion > 0) || cond.ExpectedUpdatedAt != nil {
			return false, &MeetingTypeConflictError{}
		}
		return false, nil
	}
	if cond.ExpectedVersion != nil && existing.Version != *cond.ExpectedVersion {
		cur := existing
		return false, &MeetingTypeConflictError{Current: &cur}
	}
	if cond.ExpectedUpdatedAt != nil {
		wantTS := cond.ExpectedUpdatedAt.UTC().Truncate(time.Microsecond)
		gotTS := existing.UpdatedAt.UTC().Truncate(time.Microsecond)
		if !gotTS.Equal(wantTS) {
			cur := existing
			return false, &MeetingTypeConflictError{Current: &cur}
		}
	}
	return false, nil
}

func insertNewMeetingTypeOrConflictTx(
	ctx context.Context,
	tx pgx.Tx,
	owner model.Owner,
	mt model.MeetingType,
	now time.Time,
) (model.MeetingType, error) {
	var saved model.MeetingType
	err := tx.QueryRow(ctx, `
		INSERT INTO meeting_types (
			owner_kind, owner_id, id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
		) VALUES ($1, $2, $3, $4, $5, $6, 1, $7, $7, NULL)
		ON CONFLICT (owner_kind, owner_id, id) DO NOTHING
		RETURNING id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at`,
		owner.Kind, owner.ID, mt.ID, mt.Title, mt.YAMLContent, mt.ContentHash, now,
	).Scan(
		&saved.ID, &saved.Title, &saved.YAMLContent, &saved.ContentHash,
		&saved.Version, &saved.CreatedAt, &saved.UpdatedAt, &saved.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		var winner model.MeetingType
		loadErr := tx.QueryRow(ctx, `
			SELECT id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
			FROM meeting_types
			WHERE owner_kind = $1 AND owner_id = $2 AND id = $3`,
			owner.Kind, owner.ID, mt.ID,
		).Scan(
			&winner.ID, &winner.Title, &winner.YAMLContent, &winner.ContentHash,
			&winner.Version, &winner.CreatedAt, &winner.UpdatedAt, &winner.DeletedAt,
		)
		if loadErr != nil {
			return model.MeetingType{}, fmt.Errorf("store: reload conflicting meeting type: %w", loadErr)
		}
		return model.MeetingType{}, &MeetingTypeConflictError{Current: &winner}
	}
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: insert new meeting type: %w", err)
	}
	return saved, nil
}

func upsertMeetingTypeTx(
	ctx context.Context,
	tx pgx.Tx,
	owner model.Owner,
	mt model.MeetingType,
	now time.Time,
) (model.MeetingType, error) {
	var saved model.MeetingType
	err := tx.QueryRow(ctx, `
		INSERT INTO meeting_types (
			owner_kind, owner_id, id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
		) VALUES ($1, $2, $3, $4, $5, $6, 1, $7, $7, NULL)
		ON CONFLICT (owner_kind, owner_id, id) DO UPDATE
		SET title        = EXCLUDED.title,
		    yaml_content = EXCLUDED.yaml_content,
		    content_hash = EXCLUDED.content_hash,
		    version      = CASE
		                       WHEN meeting_types.deleted_at IS NULL
		                        AND meeting_types.content_hash = EXCLUDED.content_hash
		                        AND meeting_types.title = EXCLUDED.title
		                       THEN meeting_types.version
		                       ELSE meeting_types.version + 1
		                   END,
		    updated_at   = CASE
		                       WHEN meeting_types.deleted_at IS NULL
		                        AND meeting_types.content_hash = EXCLUDED.content_hash
		                        AND meeting_types.title = EXCLUDED.title
		                       THEN meeting_types.updated_at
		                       ELSE EXCLUDED.updated_at
		                   END,
		    deleted_at   = NULL
		RETURNING id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at`,
		owner.Kind, owner.ID, mt.ID, mt.Title, mt.YAMLContent, mt.ContentHash, now,
	).Scan(
		&saved.ID, &saved.Title, &saved.YAMLContent, &saved.ContentHash,
		&saved.Version, &saved.CreatedAt, &saved.UpdatedAt, &saved.DeletedAt,
	)
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: upsert meeting type: %w", err)
	}
	return saved, nil
}

// DeleteMeetingType soft-deletes an active meeting type owned by owner.
func (s *Store) DeleteMeetingType(ctx context.Context, owner model.Owner, id string, now time.Time) error {
	if err := s.prepareLinkOwnerWrite(ctx, owner); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin delete meeting type: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockActiveLinkOwnerForWriteTx(ctx, tx, owner); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE meeting_types
		SET deleted_at = $4, updated_at = $4
		WHERE owner_kind = $1 AND owner_id = $2 AND id = $3 AND deleted_at IS NULL`,
		owner.Kind, owner.ID, id, now,
	)
	if err != nil {
		return fmt.Errorf("store: delete meeting type: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit delete meeting type: %w", err)
	}
	return nil
}
