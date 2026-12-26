package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
)

// ListMeetingTypes returns a bounded page of active (non-deleted) meeting types for owner.
func (s *Store) ListMeetingTypes(ctx context.Context, owner model.Owner, page model.PageParams) ([]model.MeetingTypeSummary, error) {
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
func (s *Store) SaveMeetingType(ctx context.Context, owner model.Owner, mt model.MeetingType, now time.Time) (model.MeetingType, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.MeetingType{}, fmt.Errorf("store: begin save meeting type: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var saved model.MeetingType
	err = tx.QueryRow(ctx, `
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
