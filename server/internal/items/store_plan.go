package items

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type planRow struct {
	ID       int64
	UUID     string
	Name     string
	Revision int64
	Deadline *time.Time
}

func (s *Store) loadPlanRow(ctx context.Context, itemID int64) (planRow, error) {
	var p planRow
	err := s.pool.QueryRow(ctx, `
		SELECT id, uuid::text, name, revision, deadline
		FROM dw_plans WHERE item_id = $1
	`, itemID).Scan(&p.ID, &p.UUID, &p.Name, &p.Revision, &p.Deadline)
	if errors.Is(err, pgx.ErrNoRows) {
		return planRow{}, newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not a plan.")
	}
	if err != nil {
		return planRow{}, fmt.Errorf("load plan: %w", err)
	}
	return p, nil
}

func (s *Store) readPlanDTO(ctx context.Context, itemID int64) (*PlanDTO, error) {
	p, err := s.loadPlanRow(ctx, itemID)
	if err != nil {
		return nil, err
	}
	parts, err := s.loadPlanParts(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	deps, err := s.loadPlanDeps(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	for i := range parts {
		if d, ok := deps[parts[i].ItemUUID]; ok {
			parts[i].Prerequisites = d
		}
	}
	return &PlanDTO{Name: p.Name, Revision: p.Revision, Deadline: formatTimePtr(p.Deadline), Parts: parts}, nil
}

func (s *Store) loadPlanParts(ctx context.Context, planID int64) ([]PlanPartDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT part_item_uuid::text, required
		FROM dw_plan_parts WHERE plan_id = $1 ORDER BY part_order ASC, id ASC
	`, planID)
	if err != nil {
		return nil, fmt.Errorf("load plan parts: %w", err)
	}
	defer rows.Close()
	parts := make([]PlanPartDTO, 0)
	for rows.Next() {
		var pp PlanPartDTO
		if err := rows.Scan(&pp.ItemUUID, &pp.Required); err != nil {
			return nil, err
		}
		pp.Prerequisites = make([]string, 0)
		parts = append(parts, pp)
	}
	return parts, rows.Err()
}

func (s *Store) loadPlanDeps(ctx context.Context, planID int64) (map[string][]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT part_item_uuid::text, prerequisite_uuid::text
		FROM dw_plan_dependencies WHERE plan_id = $1 ORDER BY id ASC
	`, planID)
	if err != nil {
		return nil, fmt.Errorf("load plan dependencies: %w", err)
	}
	defer rows.Close()
	deps := make(map[string][]string)
	for rows.Next() {
		var partU, preU string
		if err := rows.Scan(&partU, &preU); err != nil {
			return nil, err
		}
		deps[partU] = append(deps[partU], preU)
	}
	return deps, rows.Err()
}

// UpdatePlan replaces plan parts/dependencies with optimistic concurrency on expectedRevision.
func (s *Store) UpdatePlan(ctx context.Context, itemID int64, req PlanUpdateRequest, now time.Time) error {
	deadline, err := parseOptionalForecastFrom(derefString(req.Deadline))
	if err != nil {
		return newProblem(400, CodeInvalid, "Invalid deadline", err.Error())
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin update plan: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	planID, err := lockAndCheckPlanRevTx(ctx, tx, itemID, req.ExpectedRevision)
	if err != nil {
		return err
	}
	if err := replacePlanPartsTx(ctx, tx, itemID, planID, req.Parts, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE dw_plans SET revision = revision + 1, deadline = $2, updated_at = $3 WHERE id = $1`, planID, deadline, now); err != nil {
		return fmt.Errorf("bump plan revision: %w", err)
	}
	if err := touchItemTx(ctx, tx, itemID, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockAndCheckPlanRevTx(ctx context.Context, tx pgx.Tx, itemID, expectedRev int64) (int64, error) {
	var planID, currentRev int64
	err := tx.QueryRow(ctx, `SELECT id, revision FROM dw_plans WHERE item_id = $1 FOR UPDATE`, itemID).Scan(&planID, &currentRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not a plan.")
	}
	if err != nil {
		return 0, fmt.Errorf("lock plan: %w", err)
	}
	if expectedRev > 0 && expectedRev != currentRev {
		return 0, newProblem(409, CodeConflict, "Plan changed", "Reload the plan and retry your update.")
	}
	return planID, nil
}

func replacePlanPartsTx(ctx context.Context, tx pgx.Tx, itemID, planID int64, parts []PlanUpdatePartRequest, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM dw_plan_dependencies WHERE plan_id = $1`, planID); err != nil {
		return fmt.Errorf("clear plan deps: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM dw_plan_parts WHERE plan_id = $1`, planID); err != nil {
		return fmt.Errorf("clear plan parts: %w", err)
	}
	for i, part := range parts {
		if err := insertPlanPartTx(ctx, tx, itemID, planID, part, i, now); err != nil {
			return err
		}
	}
	return nil
}

func insertPlanPartTx(ctx context.Context, tx pgx.Tx, itemID, planID int64, part PlanUpdatePartRequest, order int, now time.Time) error {
	var linkID *int64
	if part.LinkToken != "" {
		var lid int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_item_links WHERE token_hash = $1`, HashToken(part.LinkToken)).Scan(&lid); err == nil {
			linkID = &lid
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO dw_plan_parts (uuid, item_id, plan_id, part_item_uuid, part_link_id, required, part_order, created_at)
		VALUES ($1, $2, $3, $4::uuid, $5, $6, $7, $8)
	`, uuid.NewString(), itemID, planID, part.ItemUUID, linkID, part.Required, order, now); err != nil {
		return fmt.Errorf("insert plan part: %w", err)
	}
	for _, pre := range part.Prerequisites {
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_plan_dependencies (uuid, item_id, plan_id, part_item_uuid, prerequisite_uuid, created_at)
			VALUES ($1, $2, $3, $4::uuid, $5::uuid, $6)
			ON CONFLICT (plan_id, part_item_uuid, prerequisite_uuid) DO NOTHING
		`, uuid.NewString(), itemID, planID, part.ItemUUID, pre, now); err != nil {
			return fmt.Errorf("insert plan dependency: %w", err)
		}
	}
	return nil
}

// ComputeAndStorePlanForecast builds a summary forecast from live part statuses and stores it.
func (s *Store) ComputeAndStorePlanForecast(ctx context.Context, itemID int64, now time.Time) (PlanForecastDTO, error) {
	p, err := s.loadPlanRow(ctx, itemID)
	if err != nil {
		return PlanForecastDTO{}, err
	}
	dto, err := s.readPlanDTO(ctx, itemID)
	if err != nil {
		return PlanForecastDTO{}, err
	}
	required, completed, missing, err := s.tallyPlanParts(ctx, dto.Parts, now)
	if err != nil {
		return PlanForecastDTO{}, err
	}
	horizon := now.Add(90 * 24 * time.Hour)
	if p.Deadline != nil {
		horizon = *p.Deadline
	}
	out := PlanForecastDTO{
		Revision: p.Revision, AsOf: now.UTC().Format(time.RFC3339Nano), Horizon: horizon.UTC().Format(time.RFC3339Nano),
		Model: "plan_rollup", RequiredParts: required, CompletedParts: completed, MissingParts: missing,
		PreviousMedian:   s.loadPreviousPlanMedian(ctx, p.ID),
		ObservedProgress: []PlanProgressPointDTO{{At: now.UTC().Format(time.RFC3339Nano), Completed: completed}},
	}
	if required > 0 && completed == required {
		prob := 1.0
		out.DeadlineProbability = &prob
		out.Median = now.UTC().Format(time.RFC3339Nano)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return PlanForecastDTO{}, fmt.Errorf("marshal plan forecast: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO dw_plan_forecast_runs (uuid, item_id, plan_id, revision, as_of, result_json, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $5)
	`, uuid.NewString(), itemID, p.ID, p.Revision, now, raw); err != nil {
		return PlanForecastDTO{}, fmt.Errorf("insert plan forecast run: %w", err)
	}
	return out, nil
}

func (s *Store) tallyPlanParts(ctx context.Context, parts []PlanPartDTO, now time.Time) (int, int, []string, error) {
	required, completed := 0, 0
	missing := make([]string, 0)
	for _, part := range parts {
		if !part.Required {
			continue
		}
		required++
		var status string
		err := s.pool.QueryRow(ctx, `
			SELECT COALESCE(mp.status, 'active')
			FROM dw_items i LEFT JOIN dw_measurement_projects mp ON mp.item_id = i.id
			WHERE i.uuid = $1::uuid AND i.expires_at > $2
		`, part.ItemUUID, now).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			missing = append(missing, part.ItemUUID)
			continue
		}
		if err != nil {
			return 0, 0, nil, fmt.Errorf("check plan part status: %w", err)
		}
		if status == "completed" {
			completed++
		}
	}
	return required, completed, missing, nil
}

func (s *Store) loadPreviousPlanMedian(ctx context.Context, planID int64) string {
	var prevRaw []byte
	if err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_plan_forecast_runs
		WHERE plan_id = $1 ORDER BY revision DESC, id DESC LIMIT 1
	`, planID).Scan(&prevRaw); err != nil {
		return ""
	}
	var prev PlanForecastDTO
	if json.Unmarshal(prevRaw, &prev) == nil {
		return prev.Median
	}
	return ""
}
