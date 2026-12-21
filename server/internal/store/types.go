package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
)

// ListMeetingTypes returns all active (non-deleted) meeting types for owner.
func (s *Store) ListMeetingTypes(ctx context.Context, owner model.Owner) ([]model.MeetingTypeSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, title, content_hash, version, created_at, updated_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2 AND deleted_at IS NULL
		ORDER BY id ASC`,
		owner.Kind, owner.ID,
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

// SaveMeetingType inserts or updates a meeting type and records a version row atomically.
func (s *Store) SaveMeetingType(ctx context.Context, owner model.Owner, mt model.MeetingType, now time.Time) (model.MeetingType, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: begin save meeting type: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, found, err := loadMeetingTypeForUpdate(ctx, tx, owner, mt.ID)
	if err != nil {
		return model.MeetingType{}, err
	}
	if found && existing.DeletedAt == nil && existing.ContentHash == mt.ContentHash && existing.Title == mt.Title {
		return existing, nil
	}
	saved, err := upsertMeetingTypeTx(ctx, tx, owner, mt, existing, found, now)
	if err != nil {
		return model.MeetingType{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.MeetingType{}, fmt.Errorf("store: commit save meeting type: %w", err)
	}
	return saved, nil
}

func loadMeetingTypeForUpdate(ctx context.Context, tx pgx.Tx, owner model.Owner, id string) (model.MeetingType, bool, error) {
	var existing model.MeetingType
	err := tx.QueryRow(ctx, `
		SELECT id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
		FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = $2 AND id = $3
		FOR UPDATE`,
		owner.Kind, owner.ID, id,
	).Scan(&existing.ID, &existing.Title, &existing.YAMLContent, &existing.ContentHash, &existing.Version, &existing.CreatedAt, &existing.UpdatedAt, &existing.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MeetingType{}, false, nil
	}
	if err != nil {
		return model.MeetingType{}, false, fmt.Errorf("store: lock meeting type: %w", err)
	}
	return existing, true, nil
}

func upsertMeetingTypeTx(
	ctx context.Context,
	tx pgx.Tx,
	owner model.Owner,
	mt model.MeetingType,
	existing model.MeetingType,
	found bool,
	now time.Time,
) (model.MeetingType, error) {
	saved := mt
	saved.UpdatedAt = now
	saved.DeletedAt = nil
	if !found {
		saved.Version = 1
		saved.CreatedAt = now
		_, err := tx.Exec(ctx, `
			INSERT INTO meeting_types (owner_kind, owner_id, id, title, yaml_content, content_hash, version, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			owner.Kind, owner.ID, saved.ID, saved.Title, saved.YAMLContent, saved.ContentHash, saved.Version, saved.CreatedAt, saved.UpdatedAt,
		)
		if err != nil {
			return model.MeetingType{}, fmt.Errorf("store: insert meeting type: %w", err)
		}
	} else {
		saved.Version = existing.Version + 1
		saved.CreatedAt = existing.CreatedAt
		_, err := tx.Exec(ctx, `
			UPDATE meeting_types
			SET title = $4, yaml_content = $5, content_hash = $6, version = $7, updated_at = $8, deleted_at = NULL
			WHERE owner_kind = $1 AND owner_id = $2 AND id = $3`,
			owner.Kind, owner.ID, saved.ID, saved.Title, saved.YAMLContent, saved.ContentHash, saved.Version, saved.UpdatedAt,
		)
		if err != nil {
			return model.MeetingType{}, fmt.Errorf("store: update meeting type: %w", err)
		}
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO meeting_type_versions (owner_kind, owner_id, type_id, version, yaml_content, content_hash, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		owner.Kind, owner.ID, saved.ID, saved.Version, saved.YAMLContent, saved.ContentHash, now,
	)
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: insert meeting type version: %w", err)
	}
	return saved, nil
}

// DeleteMeetingType soft-deletes an active meeting type owned by owner.
func (s *Store) DeleteMeetingType(ctx context.Context, owner model.Owner, id string, now time.Time) error {
	tag, err := s.pool.Exec(ctx, `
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
	return nil
}
