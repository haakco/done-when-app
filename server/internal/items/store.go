package items

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	tokenRandomBytes = 32
	deadlockDetected = "40P01" // PostgreSQL error code
)

// Store provides PostgreSQL persistence for Done When items.
type Store struct {
	pool                  *pgxpool.Pool
	allowInsecureWebhooks bool
	webhookResolver       WebhookIPResolver
}

// NewStore constructs a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// AllowInsecureWebhooksForTest permits http:// and loopback webhook endpoints in tests only.
func (s *Store) AllowInsecureWebhooksForTest(allow bool) {
	s.allowInsecureWebhooks = allow
}

// SetWebhookResolverForTest overrides DNS resolution during webhook endpoint validation in tests.
func (s *Store) SetWebhookResolverForTest(resolver WebhookIPResolver) {
	s.webhookResolver = resolver
}

// GenerateToken returns a cryptographically random base64url capability token.
func GenerateToken() (string, error) {
	buf := make([]byte, tokenRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("items: generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashToken returns the lowercase SHA-256 hex digest of a raw capability token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ItemRecord holds a loaded dw_items row.
// ExpiresAt is nil for account-owned items, which stay until explicitly deleted.
type ItemRecord struct {
	ID                int64
	UUID              string
	Kind              string
	OwnerPrincipalID  *string
	Name              *string
	Revision          int64
	IdleExpirySeconds int
	CreatedAt         time.Time
	UpdatedAt         time.Time
	ExpiresAt         *time.Time
}

func formatExpiresAt(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// LinkRecord holds a loaded dw_item_links row joined with its item.
type LinkRecord struct {
	ID         int64
	UUID       string
	ItemID     int64
	ItemUUID   string
	ItemKind   string
	LinkRole   string
	TokenHash  string
	ShareToken *string
	CreatedAt  time.Time
}

// CreateItemResult holds the persisted item and freshly minted raw tokens.
type CreateItemResult struct {
	Item       ItemRecord
	OwnerToken string
	ShareToken string
}

// CreateItem inserts a dw_items row, its owner+share links, and kind-specific child rows.
func (s *Store) CreateItem(ctx context.Context, req CreateItemRequest, ownerPrincipalID *string, now time.Time) (CreateItemResult, error) {
	expiry := DefaultIdleExpirySeconds
	if req.IdleExpirySeconds != nil {
		expiry = *req.IdleExpirySeconds
	}
	ownerTok, err := GenerateToken()
	if err != nil {
		return CreateItemResult{}, err
	}
	shareTok, err := GenerateToken()
	if err != nil {
		return CreateItemResult{}, err
	}
	itemUUID := uuid.NewString()
	itemName := deriveInitialName(req)
	var expiresAt *time.Time
	if ownerPrincipalID == nil || *ownerPrincipalID == "" {
		t := now.Add(time.Duration(expiry) * time.Second)
		expiresAt = &t
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CreateItemResult{}, fmt.Errorf("begin create item: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var item ItemRecord
	err = tx.QueryRow(ctx, `
		INSERT INTO dw_items (uuid, kind, owner_principal_id, name, revision, idle_expiry_seconds, created_at, updated_at, expires_at)
		VALUES ($1, $2, $3, $4, 1, $5, $6, $6, $7)
		RETURNING id, uuid::text, kind, owner_principal_id, name, revision, idle_expiry_seconds, created_at, updated_at, expires_at
	`, itemUUID, req.Kind, ownerPrincipalID, itemName, expiry, now, expiresAt).Scan(
		&item.ID, &item.UUID, &item.Kind, &item.OwnerPrincipalID, &item.Name,
		&item.Revision, &item.IdleExpirySeconds, &item.CreatedAt, &item.UpdatedAt, &item.ExpiresAt,
	)
	if err != nil {
		return CreateItemResult{}, fmt.Errorf("insert dw_items: %w", err)
	}
	if err := insertInitialLinks(ctx, tx, item.ID, ownerTok, shareTok, now); err != nil {
		return CreateItemResult{}, err
	}
	if err := insertKindDefaults(ctx, tx, item, req, now); err != nil {
		return CreateItemResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CreateItemResult{}, fmt.Errorf("commit create item: %w", err)
	}
	return CreateItemResult{Item: item, OwnerToken: ownerTok, ShareToken: shareTok}, nil
}

func deriveInitialName(req CreateItemRequest) *string {
	var raw string
	switch req.Kind {
	case KindMeasurementProject:
		if req.MeasurementProject != nil {
			raw = req.MeasurementProject.Name
		}
	case KindUncertaintyModel:
		if req.UncertaintyModel != nil {
			raw = req.UncertaintyModel.Name
		}
	default:
		raw = req.Name
	}
	if raw == "" {
		return nil
	}
	return &raw
}

func insertInitialLinks(ctx context.Context, tx pgx.Tx, itemID int64, ownerTok, shareTok string, now time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO dw_item_links (uuid, item_id, link_role, token_hash, share_token, created_at)
		VALUES ($1, $2, 'owner', $3, NULL, $4),
		       ($5, $2, 'share', $6, $7, $4)
	`, uuid.NewString(), itemID, HashToken(ownerTok), now, uuid.NewString(), HashToken(shareTok), shareTok)
	if err != nil {
		return fmt.Errorf("insert initial links: %w", err)
	}
	return nil
}

func insertKindDefaults(ctx context.Context, tx pgx.Tx, item ItemRecord, req CreateItemRequest, now time.Time) error {
	switch item.Kind {
	case KindMeasurementProject:
		return insertMeasurementProjectTx(ctx, tx, item.ID, req.MeasurementProject, now)
	case KindPlan:
		_, err := tx.Exec(ctx, `
			INSERT INTO dw_plans (uuid, item_id, name, revision, created_at, updated_at)
			VALUES ($1, $2, $3, 1, $4, $4)
		`, uuid.NewString(), item.ID, req.Name, now)
		if err != nil {
			return fmt.Errorf("insert dw_plans: %w", err)
		}
		return nil
	case KindUncertaintyModel:
		return insertUncertaintyModelTx(ctx, tx, item.ID, req.UncertaintyModel, now)
	default:
		return nil
	}
}

// GetItemByUUID returns a live dw_items row (account-owned or expires_at > now).
func (s *Store) GetItemByUUID(ctx context.Context, itemUUID string, now time.Time) (ItemRecord, error) {
	if err := validateUUID(itemUUID, "item"); err != nil {
		return ItemRecord{}, err
	}
	return s.scanItem(ctx, `
		SELECT id, uuid::text, kind, owner_principal_id, name, revision, idle_expiry_seconds, created_at, updated_at, expires_at
		FROM dw_items WHERE uuid = $1::uuid AND (expires_at IS NULL OR expires_at > $2)
	`, itemUUID, now)
}

// GetItemByID returns a live dw_items row by internal ID.
func (s *Store) GetItemByID(ctx context.Context, itemID int64, now time.Time) (ItemRecord, error) {
	return s.scanItem(ctx, `
		SELECT id, uuid::text, kind, owner_principal_id, name, revision, idle_expiry_seconds, created_at, updated_at, expires_at
		FROM dw_items WHERE id = $1 AND (expires_at IS NULL OR expires_at > $2)
	`, itemID, now)
}

func (s *Store) scanItem(ctx context.Context, query string, args ...any) (ItemRecord, error) {
	var rec ItemRecord
	err := s.pool.QueryRow(ctx, query, args...).Scan(
		&rec.ID, &rec.UUID, &rec.Kind, &rec.OwnerPrincipalID, &rec.Name,
		&rec.Revision, &rec.IdleExpirySeconds, &rec.CreatedAt, &rec.UpdatedAt, &rec.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ItemRecord{}, newProblem(404, CodeNotFound, "Not found", "This item is not available or has expired.")
	}
	if err != nil {
		return ItemRecord{}, fmt.Errorf("query item: %w", err)
	}
	return rec, nil
}

// GetLinkByTokenHash resolves a raw token's SHA-256 hash to a live item link.
func (s *Store) GetLinkByTokenHash(ctx context.Context, tokenHash string, now time.Time) (LinkRecord, ItemRecord, error) {
	var link LinkRecord
	var item ItemRecord
	err := s.pool.QueryRow(ctx, `
		SELECT l.id, l.uuid::text, l.item_id, i.uuid::text, i.kind, l.link_role, l.token_hash, l.share_token, l.created_at,
		       i.id, i.uuid::text, i.kind, i.owner_principal_id, i.name, i.revision, i.idle_expiry_seconds, i.created_at, i.updated_at, i.expires_at
		FROM dw_item_links l
		JOIN dw_items i ON i.id = l.item_id
		WHERE l.token_hash = $1 AND (i.expires_at IS NULL OR i.expires_at > $2)
	`, tokenHash, now).Scan(
		&link.ID, &link.UUID, &link.ItemID, &link.ItemUUID, &link.ItemKind, &link.LinkRole, &link.TokenHash, &link.ShareToken, &link.CreatedAt,
		&item.ID, &item.UUID, &item.Kind, &item.OwnerPrincipalID, &item.Name, &item.Revision, &item.IdleExpirySeconds, &item.CreatedAt, &item.UpdatedAt, &item.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return LinkRecord{}, ItemRecord{}, newProblem(404, CodeLinkRefused, "Link refused", "This link no longer works or the item has expired.")
	}
	if err != nil {
		return LinkRecord{}, ItemRecord{}, fmt.Errorf("lookup link token: %w", err)
	}
	return link, item, nil
}

// ListLinks returns all links for an item ordered by creation time.
func (s *Store) ListLinks(ctx context.Context, itemID int64) ([]ItemLinkDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT uuid::text, link_role, share_token, created_at
		FROM dw_item_links
		WHERE item_id = $1
		ORDER BY created_at ASC, id ASC
	`, itemID)
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	defer rows.Close()

	out := make([]ItemLinkDTO, 0)
	for rows.Next() {
		var dto ItemLinkDTO
		var shareTok *string
		var createdAt time.Time
		if err := rows.Scan(&dto.LinkUUID, &dto.Role, &shareTok, &createdAt); err != nil {
			return nil, fmt.Errorf("scan link: %w", err)
		}
		if dto.Role == RoleShare && shareTok != nil {
			dto.ShareToken = *shareTok
		}
		dto.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		out = append(out, dto)
	}
	return out, rows.Err()
}

// RotateLink creates a brand-new link row with a new token and deletes the old link row,
// revoking access for dashboards, plans, and models that referenced the old link row.
func (s *Store) RotateLink(ctx context.Context, itemID int64, linkUUID string, now time.Time) (ItemLinkRotatedDTO, error) {
	if err := validateUUID(linkUUID, "linkUuid"); err != nil {
		return ItemLinkRotatedDTO{}, err
	}
	rawToken, err := GenerateToken()
	if err != nil {
		return ItemLinkRotatedDTO{}, err
	}
	newHash := HashToken(rawToken)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ItemLinkRotatedDTO{}, fmt.Errorf("begin rotate link: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var oldID int64
	var role string
	err = tx.QueryRow(ctx, `
		SELECT id, link_role
		FROM dw_item_links
		WHERE item_id = $1 AND uuid = $2::uuid
		FOR UPDATE
	`, itemID, linkUUID).Scan(&oldID, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ItemLinkRotatedDTO{}, newProblem(404, CodeNotFound, "Not found", "Link not found for this item.")
	}
	if err != nil {
		return ItemLinkRotatedDTO{}, fmt.Errorf("lock link for rotate: %w", err)
	}

	var shareTok *string
	if role == RoleShare {
		tok := rawToken
		shareTok = &tok
	}
	newLinkUUID := uuid.NewString()
	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO dw_item_links (uuid, item_id, link_role, token_hash, share_token, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6)
		RETURNING created_at
	`, newLinkUUID, itemID, role, newHash, shareTok, now).Scan(&createdAt)
	if err != nil {
		return ItemLinkRotatedDTO{}, fmt.Errorf("insert rotated link: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM dw_item_links WHERE id = $1`, oldID); err != nil {
		return ItemLinkRotatedDTO{}, fmt.Errorf("delete old rotated link: %w", err)
	}
	if err := touchItemTx(ctx, tx, itemID, now); err != nil {
		return ItemLinkRotatedDTO{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ItemLinkRotatedDTO{}, fmt.Errorf("commit rotate link: %w", err)
	}

	dto := ItemLinkDTO{
		LinkUUID:  newLinkUUID,
		Role:      role,
		CreatedAt: createdAt.UTC().Format(time.RFC3339Nano),
	}
	if role == RoleShare {
		dto.ShareToken = rawToken
	}
	return ItemLinkRotatedDTO{Link: dto, Token: rawToken}, nil
}

// DeleteItem deletes an item of any kind; ON DELETE CASCADE removes all child rows.
func (s *Store) DeleteItem(ctx context.Context, itemID int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM dw_items WHERE id = $1`, itemID)
	if err != nil {
		return fmt.Errorf("delete item: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return newProblem(404, CodeNotFound, "Not found", "This item is not available or has expired.")
	}
	return nil
}

// DeleteLink removes a link belonging to itemID.
func (s *Store) DeleteLink(ctx context.Context, itemID int64, linkUUID string, now time.Time) error {
	if err := validateUUID(linkUUID, "linkUuid"); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		var lastWayIn bool
		if err := tx.QueryRow(ctx, `
			SELECT i.owner_principal_id IS NULL
			   AND EXISTS (SELECT 1 FROM dw_item_links WHERE item_id = $1 AND uuid = $2::uuid AND link_role = $3)
			   AND NOT EXISTS (SELECT 1 FROM dw_item_links WHERE item_id = $1 AND uuid <> $2::uuid AND link_role = $3)
			FROM dw_items i WHERE i.id = $1
		`, itemID, linkUUID, RoleOwner).Scan(&lastWayIn); err != nil {
			return fmt.Errorf("check last owner link: %w", err)
		}
		if lastWayIn {
			return newProblem(409, CodeConflict, "Last owner link", "Nobody could edit this item without its last owner link. Rotate the link, or claim or delete the item.")
		}
		tag, err := tx.Exec(ctx, `DELETE FROM dw_item_links WHERE item_id = $1 AND uuid = $2::uuid`, itemID, linkUUID)
		if err != nil {
			return fmt.Errorf("delete link: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return newProblem(404, CodeNotFound, "Not found", "Link not found for this item.")
		}
		return touchItemTx(ctx, tx, itemID, now)
	})
}

// ClaimItem assigns an unowned item to principalID; repeat by same principal succeeds.
func (s *Store) ClaimItem(ctx context.Context, itemID int64, principalID string, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin claim: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentOwner *string
	err = tx.QueryRow(ctx, `
		SELECT owner_principal_id FROM dw_items WHERE id = $1 AND (expires_at IS NULL OR expires_at > $2) FOR UPDATE
	`, itemID, now).Scan(&currentOwner)
	if errors.Is(err, pgx.ErrNoRows) {
		return newProblem(404, CodeNotFound, "Not found", "This item is not available or has expired.")
	}
	if err != nil {
		return fmt.Errorf("lock item for claim: %w", err)
	}
	if currentOwner != nil && *currentOwner != "" && *currentOwner != principalID {
		return newProblem(409, CodeClaimed, "Already claimed", "Someone else already owns this item.")
	}
	if currentOwner == nil || *currentOwner == "" {
		_, err = tx.Exec(ctx, `
			UPDATE dw_items
			SET owner_principal_id = $2, revision = revision + 1, updated_at = $3::timestamptz,
			    expires_at = NULL
			WHERE id = $1
		`, itemID, principalID, now)
		if err != nil {
			return fmt.Errorf("update item owner: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// ListOwnedItems returns the caller's live items, newest updated first.
func (s *Store) ListOwnedItems(ctx context.Context, principalID string, now time.Time) ([]ItemSummaryDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT i.uuid::text, i.kind, i.revision, i.idle_expiry_seconds, i.updated_at, i.expires_at,
		       COALESCE(mp.name, um.name, p.name, i.name, ''),
		       COALESCE(mp.status, ''),
		       COALESCE((SELECT ms.series_code FROM dw_measurement_series ms WHERE ms.project_id = mp.id ORDER BY ms.id ASC LIMIT 1), '')
		FROM dw_items i
		LEFT JOIN dw_measurement_projects mp ON mp.item_id = i.id
		LEFT JOIN dw_uncertainty_models um ON um.item_id = i.id
		LEFT JOIN dw_plans p ON p.item_id = i.id
		WHERE i.owner_principal_id = $1 AND (i.expires_at IS NULL OR i.expires_at > $2)
		ORDER BY i.updated_at DESC, i.id DESC
		LIMIT $3
	`, principalID, now, MaxMyItemsList)
	if err != nil {
		return nil, fmt.Errorf("list owned items: %w", err)
	}
	defer rows.Close()

	out := make([]ItemSummaryDTO, 0)
	for rows.Next() {
		var sItem ItemSummaryDTO
		var updatedAt time.Time
		var expiresAt *time.Time
		if err := rows.Scan(
			&sItem.ItemUUID, &sItem.Kind, &sItem.Version, &sItem.IdleExpirySeconds,
			&updatedAt, &expiresAt, &sItem.Name, &sItem.Status, &sItem.SeriesCode,
		); err != nil {
			return nil, fmt.Errorf("scan owned item: %w", err)
		}
		sItem.Role = RoleOwner
		sItem.Ownership = OwnershipYours
		sItem.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
		sItem.ExpiresAt = formatExpiresAt(expiresAt)
		out = append(out, sItem)
	}
	return out, rows.Err()
}

// UpdateItemSettings updates top-level name and/or idleExpirySeconds and optional project settings,
// and returns how many alert deliveries the change recorded.
func (s *Store) UpdateItemSettings(ctx context.Context, itemID int64, kind string, req UpdateSettingsRequest, now time.Time) (int, error) {
	var recorded int
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		var err error
		recorded, err = updateItemSettingsTx(ctx, tx, itemID, kind, req, now)
		return err
	})
	return recorded, err
}

func updateItemSettingsTx(ctx context.Context, tx pgx.Tx, itemID int64, kind string, req UpdateSettingsRequest, now time.Time) (int, error) {
	recorded := 0
	if req.IdleExpirySeconds != nil {
		var isAnonymous bool
		var maxStaleDays int
		if err := tx.QueryRow(ctx, `
			SELECT NULLIF(i.owner_principal_id, '') IS NULL,
			       COALESCE((SELECT MAX(r.stale_days) FROM dw_item_alert_rules r WHERE r.item_id = i.id AND r.rule_type = $2), 0)
			FROM dw_items i
			WHERE i.id = $1
		`, itemID, AlertRuleEstimateStale).Scan(&isAnonymous, &maxStaleDays); err != nil {
			return 0, fmt.Errorf("check stale alert window: %w", err)
		}
		if isAnonymous && maxStaleDays > 0 && *req.IdleExpirySeconds <= maxStaleDays*86400 {
			return 0, newProblem(400, CodeInvalid, "Invalid idleExpirySeconds",
				fmt.Sprintf("idleExpirySeconds cannot be shorter than the %d-day estimate_stale alert window.", maxStaleDays))
		}
	}
	if req.Name != nil || req.IdleExpirySeconds != nil {
		_, err := tx.Exec(ctx, `
			UPDATE dw_items
			SET name = COALESCE($2, name),
			    idle_expiry_seconds = COALESCE($3, idle_expiry_seconds),
			    revision = revision + 1,
			    updated_at = $4::timestamptz,
			    expires_at = CASE
			        WHEN NULLIF(owner_principal_id, '') IS NULL
			            THEN $4::timestamptz + (COALESCE($3, idle_expiry_seconds) * INTERVAL '1 second')
			        ELSE NULL
			    END
			WHERE id = $1
		`, itemID, req.Name, req.IdleExpirySeconds, now)
		if err != nil {
			return 0, fmt.Errorf("update dw_items settings: %w", err)
		}
		if kind == KindPlan && req.Name != nil {
			if _, err := tx.Exec(ctx, `UPDATE dw_plans SET name = $2, updated_at = $3 WHERE item_id = $1`, itemID, *req.Name, now); err != nil {
				return 0, fmt.Errorf("update dw_plans name: %w", err)
			}
		}
		if kind == KindUncertaintyModel && req.Name != nil {
			if _, err := tx.Exec(ctx, `UPDATE dw_uncertainty_models SET name = $2, updated_at = $3 WHERE item_id = $1`, itemID, *req.Name, now); err != nil {
				return 0, fmt.Errorf("update dw_uncertainty_models name: %w", err)
			}
		}
	}
	if req.Project != nil {
		if kind != KindMeasurementProject {
			return 0, newProblem(400, CodeWrongKind, "Wrong item kind", "Project settings apply only to measurement projects.")
		}
		var err error
		if recorded, err = updateMeasurementProjectTx(ctx, tx, itemID, req.Project, now); err != nil {
			return 0, err
		}
	}
	if err := touchItemTx(ctx, tx, itemID, now); err != nil {
		return 0, err
	}
	return recorded, nil
}

// AddCollectionEntry appends a link reference to a link_collection item.
func (s *Store) AddCollectionEntry(ctx context.Context, collectionItemID, linkID int64, now time.Time) (LinkCollectionEntryDTO, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return LinkCollectionEntryDTO{}, fmt.Errorf("begin add entry: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var count int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM dw_link_collection_entries WHERE collection_item_id = $1`, collectionItemID).Scan(&count); err != nil {
		return LinkCollectionEntryDTO{}, fmt.Errorf("count collection entries: %w", err)
	}
	if count >= MaxCollectionEntries {
		return LinkCollectionEntryDTO{}, newProblem(422, CodeCollectionFull, "Dashboard full", "Remove an item before adding another.")
	}
	var dto LinkCollectionEntryDTO
	var shareTok *string
	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO dw_link_collection_entries (uuid, collection_item_id, link_id, entry_order, created_at)
		VALUES ($1, $2, $3, COALESCE((SELECT MAX(entry_order) + 1 FROM dw_link_collection_entries WHERE collection_item_id = $2), 0), $4)
		ON CONFLICT (collection_item_id, link_id) DO UPDATE SET created_at = dw_link_collection_entries.created_at
		RETURNING uuid::text, entry_order, created_at
	`, uuid.NewString(), collectionItemID, linkID, now).Scan(&dto.EntryUUID, &dto.Position, &createdAt)
	if err != nil {
		return LinkCollectionEntryDTO{}, fmt.Errorf("insert collection entry: %w", err)
	}
	err = tx.QueryRow(ctx, `
		SELECT i.uuid::text, i.kind, l.share_token
		FROM dw_item_links l JOIN dw_items i ON i.id = l.item_id
		WHERE l.id = $1
	`, linkID).Scan(&dto.ItemUUID, &dto.Kind, &shareTok)
	if err != nil {
		return LinkCollectionEntryDTO{}, fmt.Errorf("load collection entry target: %w", err)
	}
	if shareTok != nil {
		dto.ShareToken = *shareTok
	}
	dto.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
	if err := touchItemTx(ctx, tx, collectionItemID, now); err != nil {
		return LinkCollectionEntryDTO{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return LinkCollectionEntryDTO{}, fmt.Errorf("commit collection entry: %w", err)
	}
	return dto, nil
}

// DeleteCollectionEntry removes an entry belonging to collectionItemID.
func (s *Store) DeleteCollectionEntry(ctx context.Context, collectionItemID int64, entryUUID string, now time.Time) error {
	if err := validateUUID(entryUUID, "entryUuid"); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM dw_link_collection_entries
		WHERE collection_item_id = $1 AND uuid = $2::uuid
	`, collectionItemID, entryUUID)
	if err != nil {
		return fmt.Errorf("delete collection entry: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return newProblem(404, CodeNotFound, "Not found", "Entry not found in this dashboard.")
	}
	_ = s.touchItem(ctx, collectionItemID, now)
	return nil
}

// ListCollectionEntries lists live entries of a collection ordered by entry_order.
func (s *Store) ListCollectionEntries(ctx context.Context, collectionItemID int64, now time.Time) ([]LinkCollectionEntryDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT e.uuid::text, i.uuid::text, i.kind, e.entry_order, l.share_token, e.created_at
		FROM dw_link_collection_entries e
		JOIN dw_item_links l ON l.id = e.link_id
		JOIN dw_items i ON i.id = l.item_id
		WHERE e.collection_item_id = $1 AND (i.expires_at IS NULL OR i.expires_at > $2)
		ORDER BY e.entry_order ASC, e.id ASC
	`, collectionItemID, now)
	if err != nil {
		return nil, fmt.Errorf("list collection entries: %w", err)
	}
	defer rows.Close()

	out := make([]LinkCollectionEntryDTO, 0)
	for rows.Next() {
		var dto LinkCollectionEntryDTO
		var shareTok *string
		var createdAt time.Time
		if err := rows.Scan(&dto.EntryUUID, &dto.ItemUUID, &dto.Kind, &dto.Position, &shareTok, &createdAt); err != nil {
			return nil, fmt.Errorf("scan collection entry: %w", err)
		}
		if shareTok != nil {
			dto.ShareToken = *shareTok
		}
		dto.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		out = append(out, dto)
	}
	return out, rows.Err()
}

// CollectionContainsItem checks whether itemUUID is a live entry of collectionItemID.
func (s *Store) CollectionContainsItem(ctx context.Context, collectionItemID int64, itemUUID string, now time.Time) (ItemRecord, error) {
	if err := validateUUID(itemUUID, "item"); err != nil {
		return ItemRecord{}, err
	}
	var rec ItemRecord
	err := s.pool.QueryRow(ctx, `
		SELECT i.id, i.uuid::text, i.kind, i.owner_principal_id, i.name, i.revision, i.idle_expiry_seconds, i.created_at, i.updated_at, i.expires_at
		FROM dw_link_collection_entries e
		JOIN dw_item_links l ON l.id = e.link_id
		JOIN dw_items i ON i.id = l.item_id
		WHERE e.collection_item_id = $1 AND i.uuid = $2::uuid AND (i.expires_at IS NULL OR i.expires_at > $3)
		LIMIT 1
	`, collectionItemID, itemUUID, now).Scan(
		&rec.ID, &rec.UUID, &rec.Kind, &rec.OwnerPrincipalID, &rec.Name,
		&rec.Revision, &rec.IdleExpirySeconds, &rec.CreatedAt, &rec.UpdatedAt, &rec.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ItemRecord{}, newProblem(404, CodeNotFound, "Not found", "Item is not in this dashboard or has expired.")
	}
	if err != nil {
		return ItemRecord{}, fmt.Errorf("check collection membership: %w", err)
	}
	return rec, nil
}

// ItemThroughContainer returns a live item that a dashboard or plan includes, so its readers can open it.
// containerItemID names one container; ownerPrincipalID instead means any container that account owns.
// A plan part added through a link stops being readable once that link is revoked, even if the plan's owner owns it.
// viaPlan is true when the item was reached only through a plan (not a dashboard).
func (s *Store) ItemThroughContainer(ctx context.Context, containerItemID *int64, ownerPrincipalID *string, itemUUID string, now time.Time) (ItemRecord, bool, error) {
	if err := validateUUID(itemUUID, "item"); err != nil {
		return ItemRecord{}, false, err
	}
	var rec ItemRecord
	var inDashboard bool
	err := s.pool.QueryRow(ctx, `
		SELECT i.id, i.uuid::text, i.kind, i.owner_principal_id, i.name, i.revision, i.idle_expiry_seconds, i.created_at, i.updated_at, i.expires_at,
		       EXISTS (
		           SELECT 1
		           FROM dw_link_collection_entries e
		           JOIN dw_item_links l ON l.id = e.link_id
		           JOIN dw_items c ON c.id = e.collection_item_id
		           WHERE l.item_id = i.id AND (c.expires_at IS NULL OR c.expires_at > $2)
		             AND (c.id = $3::bigint OR c.owner_principal_id = $4::text)
		       ) AS in_dashboard
		FROM dw_items i
		WHERE i.uuid = $1::uuid AND (i.expires_at IS NULL OR i.expires_at > $2) AND (
			EXISTS (
				SELECT 1
				FROM dw_link_collection_entries e
				JOIN dw_item_links l ON l.id = e.link_id
				JOIN dw_items c ON c.id = e.collection_item_id
				WHERE l.item_id = i.id AND (c.expires_at IS NULL OR c.expires_at > $2)
					AND (c.id = $3::bigint OR c.owner_principal_id = $4::text)
			) OR EXISTS (
				SELECT 1
				FROM dw_plan_parts p
				JOIN dw_items c ON c.id = p.item_id
				LEFT JOIN dw_item_links l ON l.id = p.part_link_id
				WHERE p.part_item_uuid = i.uuid AND (c.expires_at IS NULL OR c.expires_at > $2)
					AND (c.id = $3::bigint OR c.owner_principal_id = $4::text)
					AND (l.item_id = i.id OR (NOT p.via_link AND NULLIF(i.owner_principal_id, '') = c.owner_principal_id))
			)
		)
	`, itemUUID, now, containerItemID, ownerPrincipalID).Scan(
		&rec.ID, &rec.UUID, &rec.Kind, &rec.OwnerPrincipalID, &rec.Name,
		&rec.Revision, &rec.IdleExpirySeconds, &rec.CreatedAt, &rec.UpdatedAt, &rec.ExpiresAt,
		&inDashboard,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ItemRecord{}, false, newProblem(404, CodeNotFound, "Not found", "Item is not part of this dashboard or plan, or has expired.")
	}
	if err != nil {
		return ItemRecord{}, false, fmt.Errorf("find item through its container: %w", err)
	}
	return rec, !inDashboard, nil
}

// ExpireIdle deletes anonymous items with expires_at <= now; account-owned items have NULL expires_at
// and are kept until deleted. ON DELETE CASCADE clears every child row.
func (s *Store) ExpireIdle(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM dw_items WHERE expires_at IS NOT NULL AND expires_at <= $1`, now.UTC())
	if err != nil {
		return 0, fmt.Errorf("expire idle items: %w", err)
	}
	return tag.RowsAffected(), nil
}

// PruneOldRuns deletes old forecast, plan-forecast, and model runs per item while always keeping
// the newest run (rn = 1) and up to maxKeepPerItem runs newer than now-maxAge.
func (s *Store) PruneOldRuns(ctx context.Context, now time.Time, maxKeepPerItem int, maxAge time.Duration) (PruneRunsResult, error) {
	if maxKeepPerItem < 1 {
		maxKeepPerItem = DefaultRetainRunsPerItem
	}
	if maxAge <= 0 {
		maxAge = DefaultRunRetentionAge
	}
	cutoff := now.UTC().Add(-maxAge)

	var res PruneRunsResult
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM dw_measurement_forecast_runs
		WHERE id IN (
			SELECT id FROM (
				SELECT id, created_at,
				       ROW_NUMBER() OVER (PARTITION BY item_id ORDER BY created_at DESC, id DESC) AS rn
				FROM dw_measurement_forecast_runs
			) ranked
			WHERE rn > 1 AND (rn > $2 OR created_at < $1)
		)
	`, cutoff, maxKeepPerItem)
	if err != nil {
		return res, fmt.Errorf("prune measurement forecast runs: %w", err)
	}
	res.ForecastRunsDeleted = tag.RowsAffected()

	tag, err = s.pool.Exec(ctx, `
		DELETE FROM dw_plan_forecast_runs
		WHERE id IN (
			SELECT id FROM (
				SELECT id, created_at,
				       ROW_NUMBER() OVER (PARTITION BY item_id ORDER BY revision DESC, id DESC) AS rn
				FROM dw_plan_forecast_runs
			) ranked
			WHERE rn > 1 AND (rn > $2 OR created_at < $1)
		)
	`, cutoff, maxKeepPerItem)
	if err != nil {
		return res, fmt.Errorf("prune plan forecast runs: %w", err)
	}
	res.PlanForecastRunsDeleted = tag.RowsAffected()

	tag, err = s.pool.Exec(ctx, `
		DELETE FROM dw_uncertainty_model_runs
		WHERE id IN (
			SELECT id FROM (
				SELECT id, created_at,
				       ROW_NUMBER() OVER (PARTITION BY item_id ORDER BY created_at DESC, id DESC) AS rn
				FROM dw_uncertainty_model_runs
			) ranked
			WHERE rn > 1 AND (rn > $2 OR created_at < $1)
		)
	`, cutoff, maxKeepPerItem)
	if err != nil {
		return res, fmt.Errorf("prune model runs: %w", err)
	}
	res.ModelRunsDeleted = tag.RowsAffected()
	return res, nil
}

// inTx runs fn in a transaction and retries once when PostgreSQL picked it as a deadlock victim.
func (s *Store) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.pool, fn)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == deadlockDetected {
		return pgx.BeginFunc(ctx, s.pool, fn)
	}
	return err
}

func (s *Store) touchItem(ctx context.Context, itemID int64, now time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE dw_items
		SET revision = revision + 1, updated_at = $2::timestamptz,
		    expires_at = CASE
		        WHEN NULLIF(owner_principal_id, '') IS NULL
		            THEN $2::timestamptz + (idle_expiry_seconds * INTERVAL '1 second')
		        ELSE NULL
		    END
		WHERE id = $1
	`, itemID, now)
	return err
}

// lockItemTx serializes changes to one item. Taking it before any child row keeps the lock order the
// same everywhere, so concurrent saves queue instead of deadlocking.
func lockItemTx(ctx context.Context, tx pgx.Tx, itemID int64) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM dw_items WHERE id = $1 FOR NO KEY UPDATE`, itemID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return newProblem(404, CodeNotFound, "Not found", "This item is not available or has expired.")
	}
	if err != nil {
		return fmt.Errorf("lock item: %w", err)
	}
	return nil
}

func touchItemTx(ctx context.Context, tx pgx.Tx, itemID int64, now time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE dw_items
		SET revision = revision + 1, updated_at = $2::timestamptz,
		    expires_at = CASE
		        WHEN NULLIF(owner_principal_id, '') IS NULL
		            THEN $2::timestamptz + (idle_expiry_seconds * INTERVAL '1 second')
		        ELSE NULL
		    END
		WHERE id = $1
	`, itemID, now)
	if err != nil {
		return fmt.Errorf("touch item: %w", err)
	}
	return nil
}
