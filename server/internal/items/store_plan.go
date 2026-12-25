package items

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/forecast"
)

type planRow struct {
	ID       int64
	UUID     string
	Name     string
	Revision int64
	Deadline *time.Time
}

type planPartRecord struct {
	ItemUUID      string
	Required      bool
	LinkID        *int64
	Prerequisites []string
}

type storedPlanForecast struct {
	PlanForecastDTO
	InputHash string `json:"_inputHash,omitempty"`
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
	recs, err := s.loadPlanPartRecords(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	parts := make([]PlanPartDTO, 0, len(recs))
	for _, r := range recs {
		parts = append(parts, PlanPartDTO{
			ItemUUID:      r.ItemUUID,
			Required:      r.Required,
			Prerequisites: r.Prerequisites,
		})
	}
	return &PlanDTO{Name: p.Name, Revision: p.Revision, Deadline: formatTimePtr(p.Deadline), Parts: parts}, nil
}

func (s *Store) loadPlanPartRecords(ctx context.Context, planID int64) ([]planPartRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT part_item_uuid::text, required, part_link_id
		FROM dw_plan_parts WHERE plan_id = $1 ORDER BY part_order ASC, id ASC
	`, planID)
	if err != nil {
		return nil, fmt.Errorf("load plan parts: %w", err)
	}
	defer rows.Close()
	parts := make([]planPartRecord, 0)
	for rows.Next() {
		var pp planPartRecord
		if err := rows.Scan(&pp.ItemUUID, &pp.Required, &pp.LinkID); err != nil {
			return nil, err
		}
		pp.Prerequisites = make([]string, 0)
		parts = append(parts, pp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	deps, err := s.loadPlanDeps(ctx, planID)
	if err != nil {
		return nil, err
	}
	for i := range parts {
		if d, ok := deps[parts[i].ItemUUID]; ok {
			parts[i].Prerequisites = d
		}
	}
	return parts, nil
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

// UpdatePlan validates part graph/access and replaces plan parts/dependencies with optimistic concurrency.
func (s *Store) UpdatePlan(ctx context.Context, access AccessContext, req PlanUpdateRequest, now time.Time) error {
	deadline, err := parseOptionalForecastFrom(derefString(req.Deadline))
	if err != nil {
		return newProblem(400, CodeInvalid, "Invalid deadline", err.Error())
	}
	if err := validatePlanUpdateGraph(req.Parts); err != nil {
		return err
	}
	verifiedLinks, err := s.verifyPlanPartAccessForUpdate(ctx, access, req.Parts, now)
	if err != nil {
		return err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin update plan: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	planID, err := lockAndCheckPlanRevTx(ctx, tx, access.ItemID, req.ExpectedRevision)
	if err != nil {
		return err
	}
	if err := replacePlanPartsTx(ctx, tx, access.ItemID, planID, req.Parts, verifiedLinks, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE dw_plans SET revision = revision + 1, deadline = $2, updated_at = $3 WHERE id = $1`, planID, deadline, now); err != nil {
		return fmt.Errorf("bump plan revision: %w", err)
	}
	if err := touchItemTx(ctx, tx, access.ItemID, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func validatePlanUpdateGraph(parts []PlanUpdatePartRequest) error {
	if len(parts) > 100 {
		return newProblem(400, CodeInvalid, "Too many plan parts", "A plan supports at most 100 parts.")
	}
	byID := make(map[string]PlanUpdatePartRequest, len(parts))
	for _, part := range parts {
		if err := validateUUID(part.ItemUUID, "part.itemUuid"); err != nil {
			return err
		}
		if _, dup := byID[part.ItemUUID]; dup {
			return newProblem(400, CodeInvalid, "Duplicate plan part", "Each item may appear only once in a plan.")
		}
		byID[part.ItemUUID] = part
	}
	for _, part := range parts {
		seen := make(map[string]bool, len(part.Prerequisites))
		for _, pre := range part.Prerequisites {
			if err := validateUUID(pre, "prerequisite"); err != nil {
				return err
			}
			if _, ok := byID[pre]; !ok {
				return newProblem(400, CodeInvalid, "Missing prerequisite", "Prerequisite must reference a part in the plan.")
			}
			if seen[pre] {
				return newProblem(400, CodeInvalid, "Duplicate prerequisite", "Prerequisite listed more than once.")
			}
			seen[pre] = true
		}
	}
	// Check acyclicity with DFS.
	state := make(map[string]uint8, len(parts))
	var visit func(id string) error
	visit = func(id string) error {
		switch state[id] {
		case 2:
			return nil
		case 1:
			return newProblem(400, CodeInvalid, "Plan dependency cycle", "Plan dependencies cannot contain a cycle.")
		}
		state[id] = 1
		for _, pre := range byID[id].Prerequisites {
			if err := visit(pre); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	for _, part := range parts {
		if err := visit(part.ItemUUID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) verifyPlanPartAccessForUpdate(ctx context.Context, access AccessContext, parts []PlanUpdatePartRequest, now time.Time) (map[string]*int64, error) {
	resolved := make(map[string]*int64, len(parts))
	for _, part := range parts {
		target, err := s.GetItemByUUID(ctx, part.ItemUUID, now)
		if err != nil {
			return nil, err
		}
		if part.LinkToken != "" {
			link, linkedItem, err := s.GetLinkByTokenHash(ctx, HashToken(part.LinkToken), now)
			if err != nil {
				return nil, newProblem(403, CodeLinkRefused, "Access refused", "Invalid link token for plan part.")
			}
			if linkedItem.ID != target.ID {
				return nil, newProblem(403, CodeLinkRefused, "Access refused", "Link token does not match plan part item.")
			}
			lid := link.ID
			resolved[part.ItemUUID] = &lid
			continue
		}
		if !callerOwnsTarget(access, target) {
			return nil, newProblem(403, CodeLinkRefused, "Access refused", "You do not have access to a linked plan part.")
		}
	}
	return resolved, nil
}

func callerOwnsTarget(access AccessContext, target ItemRecord) bool {
	if target.OwnerPrincipalID == nil || *target.OwnerPrincipalID == "" {
		return false
	}
	if access.Account != nil && access.Account.PrincipalID == *target.OwnerPrincipalID {
		return true
	}
	if access.OwnerUserID != nil && *access.OwnerUserID == *target.OwnerPrincipalID {
		return true
	}
	return false
}

func (s *Store) verifyLinkedItemAccess(ctx context.Context, access AccessContext, target ItemRecord, storedLinkID *int64) error {
	if callerOwnsTarget(access, target) {
		return nil
	}
	if storedLinkID != nil {
		var linkedItemID int64
		err := s.pool.QueryRow(ctx, `SELECT item_id FROM dw_item_links WHERE id = $1`, *storedLinkID).Scan(&linkedItemID)
		if err == nil && linkedItemID == target.ID {
			return nil
		}
	}
	return newProblem(403, CodeLinkRefused, "Access refused", "You do not have access to a linked item.")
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

func replacePlanPartsTx(ctx context.Context, tx pgx.Tx, itemID, planID int64, parts []PlanUpdatePartRequest, verifiedLinks map[string]*int64, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM dw_plan_dependencies WHERE plan_id = $1`, planID); err != nil {
		return fmt.Errorf("clear plan deps: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM dw_plan_parts WHERE plan_id = $1`, planID); err != nil {
		return fmt.Errorf("clear plan parts: %w", err)
	}
	for i, part := range parts {
		if err := insertPlanPartTx(ctx, tx, itemID, planID, part, verifiedLinks[part.ItemUUID], i, now); err != nil {
			return err
		}
	}
	return nil
}

func insertPlanPartTx(ctx context.Context, tx pgx.Tx, itemID, planID int64, part PlanUpdatePartRequest, linkID *int64, order int, now time.Time) error {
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

// ComputeAndStorePlanForecast verifies part access, runs real forecast.RunPlanForecast,
// and stores a new forecast run only when inputs changed (returning cached otherwise).
func (s *Store) ComputeAndStorePlanForecast(ctx context.Context, access AccessContext, now time.Time) (PlanForecastDTO, error) {
	p, err := s.loadPlanRow(ctx, access.ItemID)
	if err != nil {
		return PlanForecastDTO{}, err
	}
	records, err := s.loadPlanPartRecords(ctx, p.ID)
	if err != nil {
		return PlanForecastDTO{}, err
	}

	parts, hashBuilder, err := s.buildForecastPlanParts(ctx, access, p, records, now)
	if err != nil {
		return PlanForecastDTO{}, err
	}
	inputHash := hashBuilder()

	prev, hasPrev := s.loadLatestStoredPlanForecast(ctx, p.ID)
	if hasPrev && prev.Revision == p.Revision && prev.InputHash == inputHash {
		return prev.PlanForecastDTO, nil
	}

	horizon := now.UTC().AddDate(0, 0, forecast.MaxHorizonDays)
	if p.Deadline != nil && p.Deadline.After(horizon) {
		horizon = p.Deadline.UTC()
	}
	res, err := forecast.RunPlanForecast(forecast.PlanInput{
		AsOf:        now.UTC(),
		Horizon:     horizon,
		Deadline:    p.Deadline,
		Seed:        p.Revision,
		Simulations: forecast.DefaultSimulations,
		Parts:       parts,
	})
	if err != nil {
		return PlanForecastDTO{}, translateForecastErr(err)
	}

	prevMedian := ""
	if hasPrev {
		prevMedian = prev.Median
	}
	out := buildPlanForecastDTO(p.Revision, res, prevMedian)
	raw, err := json.Marshal(storedPlanForecast{PlanForecastDTO: out, InputHash: inputHash})
	if err != nil {
		return PlanForecastDTO{}, fmt.Errorf("marshal plan forecast: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO dw_plan_forecast_runs (uuid, item_id, plan_id, revision, as_of, result_json, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $5)
	`, uuid.NewString(), access.ItemID, p.ID, p.Revision, now.UTC(), raw); err != nil {
		return PlanForecastDTO{}, fmt.Errorf("insert plan forecast run: %w", err)
	}
	return out, nil
}

func (s *Store) buildForecastPlanParts(
	ctx context.Context, access AccessContext, p planRow, records []planPartRecord, now time.Time,
) ([]forecast.PlanPart, func() string, error) {
	parts := make([]forecast.PlanPart, 0, len(records))
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "rev=%d|deadline=%s|", p.Revision, formatTimePtr(p.Deadline))

	for _, rec := range records {
		target, err := s.GetItemByUUID(ctx, rec.ItemUUID, now)
		if err != nil {
			return nil, nil, err
		}
		if err := s.verifyLinkedItemAccess(ctx, access, target, rec.LinkID); err != nil {
			return nil, nil, err
		}
		part, sig, err := s.resolvePlanPartInput(ctx, rec, target, now)
		if err != nil {
			return nil, nil, err
		}
		parts = append(parts, part)
		_, _ = fmt.Fprintf(h, "part=%s|req=%t|prereqs=%v|itemRev=%d|%s|", rec.ItemUUID, rec.Required, rec.Prerequisites, target.Revision, sig)
	}
	return parts, func() string { return hex.EncodeToString(h.Sum(nil)) }, nil
}

func (s *Store) resolvePlanPartInput(ctx context.Context, rec planPartRecord, target ItemRecord, now time.Time) (forecast.PlanPart, string, error) {
	part := forecast.PlanPart{
		UUID:          rec.ItemUUID,
		Name:          derefString(target.Name),
		Required:      rec.Required,
		Prerequisites: rec.Prerequisites,
	}
	switch target.Kind {
	case KindMeasurementProject:
		return s.resolveMeasurementPlanPart(ctx, part, target.ID, now)
	case KindPlan:
		return s.resolveSubPlanPart(ctx, part, target.ID, now)
	default:
		return part, "kind=" + target.Kind, nil
	}
}

func (s *Store) resolveMeasurementPlanPart(ctx context.Context, part forecast.PlanPart, itemID int64, now time.Time) (forecast.PlanPart, string, error) {
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return part, "", err
	}
	if proj.Status == "completed" {
		doneAt := proj.UpdatedAt.UTC()
		if proj.CompletedAt != nil {
			doneAt = proj.CompletedAt.UTC()
		}
		if doneAt.After(now.UTC()) {
			doneAt = now.UTC()
		}
		part.CompletedAt = &doneAt
		return part, "done=" + doneAt.Format(time.RFC3339Nano), nil
	}

	if run, err := s.GetLatestForecastRun(ctx, itemID); err == nil {
		if run.Status == forecast.StatusCompleted {
			doneAt := now.UTC()
			if t, perr := parseTimeRFC3339(run.GeneratedAt); perr == nil && !t.After(now.UTC()) {
				doneAt = t
			}
			part.CompletedAt = &doneAt
			return part, "fcDone=" + run.ForecastRunUUID, nil
		}
		if dur, ok := durationRangeFromForecastRun(run, now); ok {
			part.DurationDays = &dur
			return part, fmt.Sprintf("fc=%s:%.4f:%.4f:%.4f", run.ForecastRunUUID, dur.Min, dur.Mode, dur.Max), nil
		}
		return part, "fcEmpty=" + run.ForecastRunUUID, nil
	}

	var estUUID string
	var lowDate, highDate time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT uuid::text, low_date, high_date
		FROM dw_measurement_estimates
		WHERE project_id = $1
		ORDER BY estimated_at DESC, id DESC LIMIT 1
	`, proj.ID).Scan(&estUUID, &lowDate, &highDate)
	if err == nil {
		minDays := max(0.0, lowDate.UTC().Sub(now.UTC()).Hours()/24)
		maxDays := max(minDays, highDate.UTC().Sub(now.UTC()).Hours()/24)
		part.DurationDays = &forecast.DurationRange{Min: minDays, Mode: (minDays + maxDays) / 2, Max: maxDays}
		return part, fmt.Sprintf("est=%s:%.4f:%.4f", estUUID, minDays, maxDays), nil
	}
	return part, "none", nil
}

func durationRangeFromForecastRun(run ForecastRunDTO, now time.Time) (forecast.DurationRange, bool) {
	p50Raw := run.Percentiles["p50"]
	if p50Raw == "" {
		return forecast.DurationRange{}, false
	}
	p50, err := parseTimeRFC3339(p50Raw)
	if err != nil {
		return forecast.DurationRange{}, false
	}
	low, high := p50, p50
	if len(run.Counter) > 0 {
		var counter ForecastCounterDTO
		if json.Unmarshal(run.Counter, &counter) == nil && counter.CompletionInterval != nil {
			low = counter.CompletionInterval.Lower.UTC()
			high = counter.CompletionInterval.Upper.UTC()
		}
	}
	if low.Equal(p50) {
		if p10, err := parseTimeRFC3339(run.Percentiles["p10"]); err == nil {
			low = p10
		}
	}
	if high.Equal(p50) {
		if p90, err := parseTimeRFC3339(run.Percentiles["p90"]); err == nil {
			high = p90
		} else if p95, err := parseTimeRFC3339(run.Percentiles["p95"]); err == nil {
			high = p95
		}
	}
	minDays := max(0.0, low.Sub(now.UTC()).Hours()/24)
	modeDays := max(minDays, p50.Sub(now.UTC()).Hours()/24)
	maxDays := max(modeDays, high.Sub(now.UTC()).Hours()/24)
	return forecast.DurationRange{Min: minDays, Mode: modeDays, Max: maxDays}, true
}

func (s *Store) resolveSubPlanPart(ctx context.Context, part forecast.PlanPart, itemID int64, now time.Time) (forecast.PlanPart, string, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_plan_forecast_runs
		WHERE item_id = $1 ORDER BY revision DESC, id DESC LIMIT 1
	`, itemID).Scan(&raw)
	if err != nil {
		return part, "subplan=none", nil
	}
	var dto PlanForecastDTO
	if json.Unmarshal(raw, &dto) != nil || dto.Median == "" {
		return part, "subplan=empty", nil
	}
	p50, err := parseTimeRFC3339(dto.Median)
	if err != nil {
		return part, "subplan=bad", nil
	}
	low, high := p50, p50
	if l, err := parseTimeRFC3339(dto.Lower); err == nil {
		low = l
	}
	if u, err := parseTimeRFC3339(dto.Upper); err == nil {
		high = u
	}
	minDays := max(0.0, low.Sub(now.UTC()).Hours()/24)
	modeDays := max(minDays, p50.Sub(now.UTC()).Hours()/24)
	maxDays := max(modeDays, high.Sub(now.UTC()).Hours()/24)
	part.DurationDays = &forecast.DurationRange{Min: minDays, Mode: modeDays, Max: maxDays}
	return part, fmt.Sprintf("subplan=%d:%.4f:%.4f:%.4f", dto.Revision, minDays, modeDays, maxDays), nil
}

func buildPlanForecastDTO(revision int64, res forecast.PlanForecastResult, prevMedian string) PlanForecastDTO {
	miss := res.HorizonMissFraction
	out := PlanForecastDTO{
		Revision:            revision,
		AsOf:                res.AsOf.UTC().Format(time.RFC3339Nano),
		Horizon:             res.Horizon.UTC().Format(time.RFC3339Nano),
		Model:               "plan_monte_carlo",
		RequiredParts:       res.RequiredParts,
		CompletedParts:      res.CompletedParts,
		MissingParts:        res.MissingParts,
		DeadlineProbability: res.DeadlineProbability,
		Median:              formatTimePtr(res.Percentiles.P50),
		PreviousMedian:      prevMedian,
		HorizonMissFraction: &miss,
		ObservedProgress:    make([]PlanProgressPointDTO, 0, len(res.ObservedProgress)),
		ProjectedProgress:   make([]PlanProgressBandDTO, 0, len(res.ProjectedProgress)),
	}
	if res.CompletionInterval != nil {
		out.Lower = res.CompletionInterval.Lower.UTC().Format(time.RFC3339Nano)
		out.Upper = res.CompletionInterval.Upper.UTC().Format(time.RFC3339Nano)
	} else {
		out.Lower = formatTimePtr(res.Percentiles.P10)
		out.Upper = formatTimePtr(res.Percentiles.P90)
	}
	for _, pt := range res.ObservedProgress {
		out.ObservedProgress = append(out.ObservedProgress, PlanProgressPointDTO{
			At:        pt.At.UTC().Format(time.RFC3339Nano),
			Completed: pt.Completed,
		})
	}
	for _, b := range res.ProjectedProgress {
		out.ProjectedProgress = append(out.ProjectedProgress, PlanProgressBandDTO{
			At:     b.At.UTC().Format(time.RFC3339Nano),
			Lower:  float64(b.Lower),
			Median: float64(b.Median),
			Upper:  float64(b.Upper),
		})
	}
	return out
}

func (s *Store) loadLatestStoredPlanForecast(ctx context.Context, planID int64) (storedPlanForecast, bool) {
	var raw []byte
	if err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_plan_forecast_runs
		WHERE plan_id = $1 ORDER BY revision DESC, id DESC LIMIT 1
	`, planID).Scan(&raw); err != nil {
		return storedPlanForecast{}, false
	}
	var prev storedPlanForecast
	if json.Unmarshal(raw, &prev) != nil {
		return storedPlanForecast{}, false
	}
	return prev, true
}
