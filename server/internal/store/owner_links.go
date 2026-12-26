package store

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
)

// ErrOwnerLinkClaimed indicates an anonymous owner link has already been claimed
// into an account and can no longer be used for reads or writes.
var ErrOwnerLinkClaimed = errors.New("owner link has already been claimed")

const createClaimedOwnerLinksTableSQL = `
CREATE TABLE IF NOT EXISTS meeting_claimed_owner_links (
    owner_id            TEXT        PRIMARY KEY CHECK (owner_id <> ''),
    claimed_by_owner_id TEXT        NOT NULL CHECK (claimed_by_owner_id <> ''),
    claimed_at          TIMESTAMPTZ NOT NULL
)`

func (s *Store) ensureClaimedOwnerLinksTable(ctx context.Context) error {
	s.claimedLinksMu.Lock()
	if s.claimedLinksReady {
		s.claimedLinksMu.Unlock()
		return nil
	}
	defer s.claimedLinksMu.Unlock()

	if _, err := s.pool.Exec(ctx, createClaimedOwnerLinksTableSQL); err != nil {
		return fmt.Errorf("store: ensure claimed owner links table: %w", err)
	}
	s.claimedLinksReady = true
	return nil
}

func ownerLinkAdvisoryLockKey(ownerID string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("done-when:owner-link:"))
	_, _ = h.Write([]byte(ownerID))
	return int64(h.Sum64())
}

// IsOwnerLinkClaimed reports whether an anonymous link owner has been claimed and revoked.
func (s *Store) IsOwnerLinkClaimed(ctx context.Context, owner model.Owner) (bool, error) {
	if owner.Kind != model.OwnerKindLink {
		return false, nil
	}
	if err := s.ensureClaimedOwnerLinksTable(ctx); err != nil {
		return false, err
	}
	var claimed bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM meeting_claimed_owner_links WHERE owner_id = $1)`,
		owner.ID,
	).Scan(&claimed); err != nil {
		return false, fmt.Errorf("store: check claimed owner link: %w", err)
	}
	return claimed, nil
}

func (s *Store) checkActiveLinkOwnerRead(ctx context.Context, owner model.Owner) error {
	claimed, err := s.IsOwnerLinkClaimed(ctx, owner)
	if err != nil {
		return err
	}
	if claimed {
		return ErrOwnerLinkClaimed
	}
	return nil
}

func (s *Store) prepareLinkOwnerWrite(ctx context.Context, owner model.Owner) error {
	if owner.Kind != model.OwnerKindLink {
		return nil
	}
	return s.ensureClaimedOwnerLinksTable(ctx)
}

// lockActiveLinkOwnerForWriteTx acquires a shared transaction-scoped advisory lock on the
// anonymous owner link so ClaimOwnerLink's exclusive lock serializes cleanly against all
// in-flight writes, then fails with ErrOwnerLinkClaimed if the link has already been claimed.
func lockActiveLinkOwnerForWriteTx(ctx context.Context, tx pgx.Tx, owner model.Owner) error {
	if owner.Kind != model.OwnerKindLink {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, ownerLinkAdvisoryLockKey(owner.ID)); err != nil {
		return fmt.Errorf("store: lock owner link shared: %w", err)
	}
	var claimed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM meeting_claimed_owner_links WHERE owner_id = $1)`,
		owner.ID,
	).Scan(&claimed); err != nil {
		return fmt.Errorf("store: check claimed owner link in tx: %w", err)
	}
	if claimed {
		return ErrOwnerLinkClaimed
	}
	return nil
}

// lockAndRevokeLinkOwnerForClaimTx acquires an exclusive transaction-scoped advisory lock
// on linkOwner, waiting for any in-flight link writes to commit and blocking subsequent ones,
// then marks the link claimed by accountOwner inside the same transaction.
func lockAndRevokeLinkOwnerForClaimTx(
	ctx context.Context,
	tx pgx.Tx,
	linkOwner, accountOwner model.Owner,
	now time.Time,
) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, ownerLinkAdvisoryLockKey(linkOwner.ID)); err != nil {
		return fmt.Errorf("store: lock owner link exclusive: %w", err)
	}
	var existingClaimer string
	err := tx.QueryRow(ctx, `
		SELECT claimed_by_owner_id
		FROM meeting_claimed_owner_links
		WHERE owner_id = $1
		FOR UPDATE`,
		linkOwner.ID,
	).Scan(&existingClaimer)
	if err == nil {
		if existingClaimer != accountOwner.ID {
			return ErrOwnerLinkClaimed
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("store: lock claimed owner link row: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO meeting_claimed_owner_links (owner_id, claimed_by_owner_id, claimed_at)
		VALUES ($1, $2, $3)`,
		linkOwner.ID, accountOwner.ID, now,
	); err != nil {
		return fmt.Errorf("store: record claimed owner link: %w", err)
	}
	return nil
}
