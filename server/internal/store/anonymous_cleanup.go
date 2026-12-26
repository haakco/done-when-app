package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/model"
)

// DefaultMeetingLinkIdleExpiry is the default idle retention window for anonymous
// browser-link meetings (owner_kind = 'link'). Account-owned meetings never expire.
const DefaultMeetingLinkIdleExpiry = 90 * 24 * time.Hour

// AnonymousMeetingCleanupResult reports how many anonymous meeting records were
// removed (or would be removed during a dry run).
type AnonymousMeetingCleanupResult struct {
	DeletedRuns     int64
	DeletedTypes    int64
	DeletedSessions int64
}

// PruneAnonymousMeetingsOptions selects anonymous link-owned meetings for operator cleanup.
// Account-owned meetings (owner_kind = 'account') are never eligible.
type PruneAnonymousMeetingsOptions struct {
	TitlePrefix string
	OlderThan   *time.Duration
	DryRun      bool
}

// ExpireIdleAnonymousMeetings deletes anonymous (owner_kind = 'link') meeting types,
// runs, and session states whose latest activity across all three tables is at or before cutoff.
// Account-owned meeting data is never touched.
func (s *Store) ExpireIdleAnonymousMeetings(ctx context.Context, cutoff time.Time) (AnonymousMeetingCleanupResult, error) {
	return s.expireIdleAnonymousMeetings(ctx, cutoff.UTC(), false)
}

// PruneAnonymousMeetings removes anonymous (owner_kind = 'link') meetings matching the
// supplied title prefix and/or age cutoff. At least one selector is required.
// Account-owned meeting data is never touched.
func (s *Store) PruneAnonymousMeetings(
	ctx context.Context,
	now time.Time,
	opts PruneAnonymousMeetingsOptions,
) (AnonymousMeetingCleanupResult, error) {
	prefix := strings.TrimSpace(opts.TitlePrefix)
	if prefix == "" && opts.OlderThan == nil {
		return AnonymousMeetingCleanupResult{}, errors.New("store: prune requires --title-prefix or --older-than")
	}
	if opts.OlderThan != nil && *opts.OlderThan < 0 {
		return AnonymousMeetingCleanupResult{}, errors.New("store: --older-than must be non-negative")
	}
	if prefix == "" {
		return s.expireIdleAnonymousMeetings(ctx, now.UTC().Add(-*opts.OlderThan), opts.DryRun)
	}
	return s.pruneAnonymousMeetingsByTitlePrefix(ctx, now.UTC(), prefix, opts.OlderThan, opts.DryRun)
}

func (s *Store) expireIdleAnonymousMeetings(
	ctx context.Context,
	cutoff time.Time,
	dryRun bool,
) (AnonymousMeetingCleanupResult, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return AnonymousMeetingCleanupResult{}, fmt.Errorf("store: begin expire anonymous meetings tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ownerIDs, err := findIdleAnonymousMeetingOwnersTx(ctx, tx, cutoff)
	if err != nil {
		return AnonymousMeetingCleanupResult{}, err
	}
	if len(ownerIDs) == 0 {
		return AnonymousMeetingCleanupResult{}, nil
	}

	res, err := deleteAnonymousOwnersTx(ctx, tx, ownerIDs)
	if err != nil {
		return AnonymousMeetingCleanupResult{}, err
	}
	if dryRun {
		return res, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return AnonymousMeetingCleanupResult{}, fmt.Errorf("store: commit expire anonymous meetings tx: %w", err)
	}
	return res, nil
}

func findIdleAnonymousMeetingOwnersTx(ctx context.Context, tx pgx.Tx, cutoff time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `
		WITH link_activity AS (
			SELECT owner_id, MAX(updated_at) AS last_at
			FROM meeting_types
			WHERE owner_kind = $1
			GROUP BY owner_id
			UNION ALL
			SELECT owner_id, MAX(updated_at) AS last_at
			FROM meeting_runs
			WHERE owner_kind = $1
			GROUP BY owner_id
			UNION ALL
			SELECT owner_id, MAX(updated_at) AS last_at
			FROM meeting_session_state
			WHERE owner_kind = $1
			GROUP BY owner_id
		)
		SELECT owner_id
		FROM link_activity
		GROUP BY owner_id
		HAVING MAX(last_at) <= $2`,
		model.OwnerKindLink, cutoff,
	)
	if err != nil {
		return nil, fmt.Errorf("store: find idle anonymous meeting owners: %w", err)
	}
	defer rows.Close()

	var ownerIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan idle anonymous owner: %w", err)
		}
		ownerIDs = append(ownerIDs, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate idle anonymous owners: %w", err)
	}
	return ownerIDs, nil
}

func deleteAnonymousOwnersTx(ctx context.Context, tx pgx.Tx, ownerIDs []string) (AnonymousMeetingCleanupResult, error) {
	var res AnonymousMeetingCleanupResult
	tag, err := tx.Exec(ctx, `
		DELETE FROM meeting_runs
		WHERE owner_kind = $1 AND owner_id = ANY($2)`,
		model.OwnerKindLink, ownerIDs,
	)
	if err != nil {
		return res, fmt.Errorf("store: delete idle anonymous runs: %w", err)
	}
	res.DeletedRuns = tag.RowsAffected()

	tag, err = tx.Exec(ctx, `
		DELETE FROM meeting_types
		WHERE owner_kind = $1 AND owner_id = ANY($2)`,
		model.OwnerKindLink, ownerIDs,
	)
	if err != nil {
		return res, fmt.Errorf("store: delete idle anonymous types: %w", err)
	}
	res.DeletedTypes = tag.RowsAffected()

	tag, err = tx.Exec(ctx, `
		DELETE FROM meeting_session_state
		WHERE owner_kind = $1 AND owner_id = ANY($2)`,
		model.OwnerKindLink, ownerIDs,
	)
	if err != nil {
		return res, fmt.Errorf("store: delete idle anonymous sessions: %w", err)
	}
	res.DeletedSessions = tag.RowsAffected()
	return res, nil
}

func (s *Store) pruneAnonymousMeetingsByTitlePrefix(
	ctx context.Context,
	now time.Time,
	prefix string,
	olderThan *time.Duration,
	dryRun bool,
) (AnonymousMeetingCleanupResult, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return AnonymousMeetingCleanupResult{}, fmt.Errorf("store: begin prune anonymous meetings tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	pattern := escapeLikePrefix(prefix) + "%"
	var cutoff *time.Time
	if olderThan != nil {
		c := now.Add(-*olderThan)
		cutoff = &c
	}

	res, err := deleteMatchingAnonymousTypesTx(ctx, tx, pattern, cutoff)
	if err != nil {
		return AnonymousMeetingCleanupResult{}, err
	}
	if dryRun {
		return res, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return AnonymousMeetingCleanupResult{}, fmt.Errorf("store: commit prune anonymous meetings tx: %w", err)
	}
	return res, nil
}

type anonymousTypeKey struct {
	ownerID string
	typeID  string
}

func deleteMatchingAnonymousTypesTx(
	ctx context.Context,
	tx pgx.Tx,
	pattern string,
	cutoff *time.Time,
) (AnonymousMeetingCleanupResult, error) {
	rows, err := tx.Query(ctx, `
		SELECT owner_id, id
		FROM meeting_types
		WHERE owner_kind = $1
		  AND title LIKE $2 ESCAPE '\'
		  AND ($3::timestamptz IS NULL OR updated_at <= $3)`,
		model.OwnerKindLink, pattern, cutoff,
	)
	if err != nil {
		return AnonymousMeetingCleanupResult{}, fmt.Errorf("store: query matching anonymous types: %w", err)
	}
	defer rows.Close()

	var matched []anonymousTypeKey
	ownerSet := make(map[string]struct{})
	for rows.Next() {
		var k anonymousTypeKey
		if err := rows.Scan(&k.ownerID, &k.typeID); err != nil {
			return AnonymousMeetingCleanupResult{}, fmt.Errorf("store: scan matching anonymous type: %w", err)
		}
		matched = append(matched, k)
		ownerSet[k.ownerID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return AnonymousMeetingCleanupResult{}, fmt.Errorf("store: iterate matching anonymous types: %w", err)
	}
	if len(matched) == 0 {
		return AnonymousMeetingCleanupResult{}, nil
	}

	var res AnonymousMeetingCleanupResult
	for _, k := range matched {
		rTag, err := tx.Exec(ctx, `
			DELETE FROM meeting_runs
			WHERE owner_kind = $1 AND owner_id = $2 AND template_id = $3`,
			model.OwnerKindLink, k.ownerID, k.typeID,
		)
		if err != nil {
			return res, fmt.Errorf("store: delete matched anonymous runs: %w", err)
		}
		res.DeletedRuns += rTag.RowsAffected()

		tTag, err := tx.Exec(ctx, `
			DELETE FROM meeting_types
			WHERE owner_kind = $1 AND owner_id = $2 AND id = $3`,
			model.OwnerKindLink, k.ownerID, k.typeID,
		)
		if err != nil {
			return res, fmt.Errorf("store: delete matched anonymous type: %w", err)
		}
		res.DeletedTypes += tTag.RowsAffected()
	}

	ownerIDs := make([]string, 0, len(ownerSet))
	for ownerID := range ownerSet {
		ownerIDs = append(ownerIDs, ownerID)
	}
	sTag, err := tx.Exec(ctx, `
		DELETE FROM meeting_session_state s
		WHERE s.owner_kind = $1
		  AND s.owner_id = ANY($2)
		  AND NOT EXISTS (
			  SELECT 1 FROM meeting_types t
			  WHERE t.owner_kind = s.owner_kind AND t.owner_id = s.owner_id
		  )
		  AND NOT EXISTS (
			  SELECT 1 FROM meeting_runs r
			  WHERE r.owner_kind = s.owner_kind AND r.owner_id = s.owner_id
		  )`,
		model.OwnerKindLink, ownerIDs,
	)
	if err != nil {
		return res, fmt.Errorf("store: delete orphaned anonymous sessions: %w", err)
	}
	res.DeletedSessions = sTag.RowsAffected()
	return res, nil
}

func escapeLikePrefix(raw string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(raw)
}
