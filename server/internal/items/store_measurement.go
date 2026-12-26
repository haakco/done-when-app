package items

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/haakco/done-when-app/server/internal/forecast"
)

type measurementProjectRow struct {
	ID                 int64
	UUID               string
	ItemID             int64
	ProjectCode        string
	Kind               string
	Status             string
	Name               string
	Description        string
	DefinitionOfDone   string
	DeliveryTargetDate *time.Time
	CompletedAt        *time.Time
	SeriesRootUUID     *string
	RunSimilar         bool
	ForecastMethod     string
	StartValue         *float64
	StartedAt          *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type activeRunRow struct {
	ID         int64
	UUID       string
	StartValue *float64
	StartedAt  *time.Time
	CreatedAt  time.Time
}

func validateMeasurementNumber(v float64, field string) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return newProblem(400, CodeInvalid, "Invalid "+field, field+" must be a finite number.")
	}
	if math.Abs(v) > MaxMeasurementAbsValue {
		return newProblem(400, CodeInvalid, "Invalid "+field, fmt.Sprintf("%s must be within [-%.0e, %.0e].", field, MaxMeasurementAbsValue, MaxMeasurementAbsValue))
	}
	return nil
}

func validateMeasurementTime(t time.Time, field string) error {
	u := t.UTC()
	if u.Before(forecast.MinObservationTime) || u.After(forecast.MaxObservationTime) {
		return newProblem(400, CodeInvalid, "Invalid "+field, field+" must be between 1970-01-01 and 2100-01-01.")
	}
	return nil
}

func insertMeasurementProjectTx(ctx context.Context, tx pgx.Tx, itemID int64, req *CreateMeasurementRequest, now time.Time) error {
	if req == nil || strings.TrimSpace(req.Name) == "" {
		return newProblem(400, CodeInvalid, "Invalid measurement project", "measurementProject.name is required.")
	}
	projKind := req.Kind
	if projKind == "" {
		projKind = "deadline_forecast"
	}
	if projKind != forecast.KindDeadlineForecast && projKind != forecast.KindRunwayForecast {
		return newProblem(400, CodeInvalid, "Invalid project kind", "project kind must be deadline_forecast or runway_forecast.")
	}
	if err := validateMeasurementNumber(req.Target.TargetValue, "targetValue"); err != nil {
		return err
	}
	if req.StartValue != nil {
		if err := validateMeasurementNumber(*req.StartValue, "startValue"); err != nil {
			return err
		}
	}
	var startedAt *time.Time
	if strings.TrimSpace(req.StartedAt) != "" {
		t, err := parseTimeRFC3339(req.StartedAt)
		if err != nil {
			return newProblem(400, CodeInvalid, "Invalid startedAt", err.Error())
		}
		if err := validateMeasurementTime(t, "startedAt"); err != nil {
			return err
		}
		startedAt = &t
	}
	projUUID := uuid.NewString()
	projCode := "p-" + projUUID[:8]
	var targetDate *time.Time
	if req.Target.TargetDate != "" {
		t, err := parseTimeRFC3339(req.Target.TargetDate)
		if err != nil {
			return newProblem(400, CodeInvalid, "Invalid targetDate", err.Error())
		}
		targetDate = &t
	}
	var projID int64
	err := tx.QueryRow(ctx, `
		INSERT INTO dw_measurement_projects (
			uuid, item_id, project_code, kind, status, name, description,
			delivery_target_date, forecast_method, start_value, started_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'active', $5, $6, $7, $8, $9, $10, $11, $11)
		RETURNING id
	`, projUUID, itemID, projCode, projKind, req.Name, req.Description, targetDate, ForecastMethodBayesian, req.StartValue, startedAt, now).Scan(&projID)
	if err != nil {
		return fmt.Errorf("insert measurement project: %w", err)
	}
	if err := insertInitialSeriesTx(ctx, tx, itemID, projID, req.Series, now); err != nil {
		return err
	}
	if err := insertInitialTargetTx(ctx, tx, itemID, projID, req.Target, targetDate, now); err != nil {
		return err
	}
	runStartedAt := now
	if startedAt != nil {
		runStartedAt = *startedAt
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO dw_measurement_runs (uuid, item_id, project_id, project_code, name, status, target_date, start_value, started_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, 'active', $6, $7, $8, $9, $9)
	`, uuid.NewString(), itemID, projID, projCode, req.Name, targetDate, req.StartValue, runStartedAt, now)
	if err != nil {
		return fmt.Errorf("insert initial measurement run: %w", err)
	}
	return nil
}

func insertInitialSeriesTx(ctx context.Context, tx pgx.Tx, itemID, projID int64, list []CreateSeriesRequest, now time.Time) error {
	if len(list) == 0 {
		return newProblem(400, CodeInvalid, "Series required", "At least one measurement series is required.")
	}
	seenCodes := make(map[string]bool, len(list))
	for _, sr := range list {
		if strings.TrimSpace(sr.SeriesCode) == "" || strings.TrimSpace(sr.Name) == "" || strings.TrimSpace(sr.UnitSlug) == "" {
			return newProblem(400, CodeInvalid, "Invalid series", "seriesCode, name, and unitSlug are required.")
		}
		if seenCodes[sr.SeriesCode] {
			return newProblem(400, CodeInvalid, "Duplicate seriesCode", "Each series must have a unique seriesCode.")
		}
		seenCodes[sr.SeriesCode] = true
		dir := sr.CompletionDirection
		if dir == "" {
			dir = forecast.DirectionIncrease
		}
		if dir != forecast.DirectionIncrease && dir != forecast.DirectionDecrease {
			return newProblem(400, CodeInvalid, "Invalid completionDirection", "completionDirection must be increase or decrease.")
		}
		src := sr.Source
		if src == "" {
			src = "manual"
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_series (
				uuid, item_id, project_id, series_code, name, unit_slug, unit_label,
				completion_direction, source, created_at
			) VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9, $10)
		`, uuid.NewString(), itemID, projID, sr.SeriesCode, sr.Name, sr.UnitSlug, sr.UnitLabel, dir, src, now)
		if err != nil {
			return fmt.Errorf("insert measurement series: %w", err)
		}
	}
	return nil
}

func insertInitialTargetTx(ctx context.Context, tx pgx.Tx, itemID, projID int64, tgt CreateTargetRequest, targetDate *time.Time, now time.Time) error {
	if tgt.TargetCode == "" {
		tgt.TargetCode = "done"
	}
	if tgt.State == "" {
		tgt.State = "active"
	}
	if !isValidProjectStatus(tgt.State) {
		return newProblem(400, CodeInvalid, "Invalid target state", "target state must be active, completed, or canceled.")
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO dw_measurement_targets (
			uuid, item_id, project_id, target_code, name, target_value, target_date,
			state, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9)
	`, uuid.NewString(), itemID, projID, tgt.TargetCode, tgt.Name, tgt.TargetValue, targetDate, tgt.State, now)
	if err != nil {
		return fmt.Errorf("insert measurement target: %w", err)
	}
	return nil
}

// Lifecycle statuses of a measurement project, its runs, and its targets.
const (
	projectActive    = "active"
	projectCompleted = "completed"
	projectCanceled  = "canceled"
)

func isValidProjectStatus(s string) bool {
	return s == projectActive || s == projectCompleted || s == projectCanceled
}

func isValidForecastMethod(m string) bool {
	switch m {
	case "", ForecastMethodBootstrap, ForecastMethodBayesian, ForecastMethodSeasonal7,
		forecast.MethodBootstrapRate, forecast.MethodMonteCarlo, forecast.MethodStorageRunway, forecast.MethodBetaBinomial:
		return true
	default:
		return false
	}
}

func updateMeasurementProjectTx(ctx context.Context, tx pgx.Tx, itemID int64, req *UpdateProjectRequest, now time.Time) (int, error) {
	if req.Status != nil && !isValidProjectStatus(*req.Status) {
		return 0, newProblem(400, CodeInvalid, "Invalid status", "status must be active, completed, or canceled.")
	}
	if req.ForecastMethod != nil && !isValidForecastMethod(*req.ForecastMethod) {
		return 0, newProblem(400, CodeInvalid, "Invalid forecastMethod", "unsupported forecast method.")
	}
	if req.StartValue != nil {
		if err := validateMeasurementNumber(*req.StartValue, "startValue"); err != nil {
			return 0, err
		}
	}
	updateStartedAt := req.StartedAt != nil
	var startedAt *time.Time
	if req.StartedAt != nil && strings.TrimSpace(*req.StartedAt) != "" {
		t, err := parseTimeRFC3339(*req.StartedAt)
		if err != nil {
			return 0, newProblem(400, CodeInvalid, "Invalid startedAt", err.Error())
		}
		if err := validateMeasurementTime(t, "startedAt"); err != nil {
			return 0, err
		}
		startedAt = &t
	}
	updateDeliveryDate := req.DeliveryTargetDate != nil
	var deliveryTarget *time.Time
	if req.DeliveryTargetDate != nil && strings.TrimSpace(*req.DeliveryTargetDate) != "" {
		t, err := parseTimeRFC3339(*req.DeliveryTargetDate)
		if err != nil {
			return 0, newProblem(400, CodeInvalid, "Invalid deliveryTargetDate", err.Error())
		}
		deliveryTarget = &t
	}
	tag, err := tx.Exec(ctx, `
		UPDATE dw_measurement_projects
		SET name = COALESCE($2, name),
		    description = COALESCE($3, description),
		    definition_of_done = COALESCE($4, definition_of_done),
		    delivery_target_date = CASE WHEN $5 THEN $6 ELSE delivery_target_date END,
		    forecast_method = COALESCE($7, forecast_method),
		    run_similar = COALESCE($8, run_similar),
		    start_value = COALESCE($9, start_value),
		    started_at = CASE WHEN $10 THEN $11 ELSE started_at END,
		    updated_at = $12
		WHERE item_id = $1
	`, itemID, req.Name, req.Description, req.DefinitionOfDone, updateDeliveryDate, deliveryTarget, req.ForecastMethod, req.RunSimilar, req.StartValue, updateStartedAt, startedAt, now)
	if err != nil {
		return 0, fmt.Errorf("update measurement project: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, newProblem(404, CodeNotFound, "Not found", "Measurement project not found.")
	}
	if req.StartValue != nil || updateStartedAt {
		if _, err := tx.Exec(ctx, `
			UPDATE dw_measurement_runs
			SET start_value = COALESCE($2, start_value),
			    started_at = CASE WHEN $3 THEN $4 ELSE started_at END,
			    updated_at = $5
			WHERE id = (
				SELECT id FROM dw_measurement_runs WHERE item_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1
			)
		`, itemID, req.StartValue, updateStartedAt, startedAt, now); err != nil {
			return 0, fmt.Errorf("sync run start: %w", err)
		}
	}
	if updateDeliveryDate {
		if _, err := tx.Exec(ctx, `
			UPDATE dw_measurement_targets SET target_date = $2, updated_at = $3 WHERE item_id = $1
		`, itemID, deliveryTarget, now); err != nil {
			return 0, fmt.Errorf("sync target date: %w", err)
		}
	}
	if req.Name != nil {
		if _, err := tx.Exec(ctx, `UPDATE dw_items SET name = $2 WHERE id = $1`, itemID, *req.Name); err != nil {
			return 0, fmt.Errorf("sync item name: %w", err)
		}
	}
	if req.Status == nil {
		return 0, nil
	}
	var current string
	if err := tx.QueryRow(ctx, `SELECT status FROM dw_measurement_projects WHERE item_id = $1`, itemID).Scan(&current); err != nil {
		return 0, fmt.Errorf("load project status: %w", err)
	}
	if current == *req.Status {
		return 0, nil
	}
	var completedAt *time.Time
	if *req.Status == projectCompleted {
		completedAt = &now
	}
	return setCompletionTx(ctx, tx, itemID, *req.Status, completedAt, now)
}

func (s *Store) loadMeasurementProject(ctx context.Context, itemID int64) (measurementProjectRow, error) {
	var row measurementProjectRow
	err := s.pool.QueryRow(ctx, `
		SELECT id, uuid::text, item_id, project_code, kind, status, name, description,
		       definition_of_done, delivery_target_date, completed_at, series_root_uuid::text,
		       run_similar, forecast_method, start_value, started_at, created_at, updated_at
		FROM dw_measurement_projects WHERE item_id = $1
	`, itemID).Scan(
		&row.ID, &row.UUID, &row.ItemID, &row.ProjectCode, &row.Kind, &row.Status, &row.Name, &row.Description,
		&row.DefinitionOfDone, &row.DeliveryTargetDate, &row.CompletedAt, &row.SeriesRootUUID,
		&row.RunSimilar, &row.ForecastMethod, &row.StartValue, &row.StartedAt, &row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return measurementProjectRow{}, newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not a measurement project.")
	}
	if err != nil {
		return measurementProjectRow{}, fmt.Errorf("load measurement project: %w", err)
	}
	return row, nil
}

func (r *activeRunRow) idOrNil() *int64 {
	if r == nil {
		return nil
	}
	return &r.ID
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadActiveRun(ctx context.Context, q rowQuerier, projectID int64) (*activeRunRow, error) {
	var r activeRunRow
	err := q.QueryRow(ctx, `
		SELECT id, uuid::text, start_value, started_at, created_at
		FROM dw_measurement_runs
		WHERE project_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, projectID).Scan(&r.ID, &r.UUID, &r.StartValue, &r.StartedAt, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load active run: %w", err)
	}
	return &r, nil
}

func (s *Store) readMeasurementView(ctx context.Context, itemID int64, now time.Time) (*MeasurementProjectDTO, *ProjectEstimateListDTO, *ItemRunPageDTO, *CounterProgressDTO, error) {
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	series, err := s.loadSeries(ctx, proj.ID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	target, err := s.loadTarget(ctx, proj.ID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	estimates, err := s.loadEstimates(ctx, proj.ID, proj.DeliveryTargetDate, now)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	runs, err := s.ListRuns(ctx, itemID, "", 50)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	activeRun, err := loadActiveRun(ctx, s.pool, proj.ID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	progress, startVal, startedAt, err := s.loadCounterProgress(ctx, proj, target, activeRun)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	var progressPct *float64
	if progress != nil {
		progressPct = progress.ProgressPercent
	}
	dto := &MeasurementProjectDTO{
		ProjectUUID:     proj.UUID,
		ProjectCode:     proj.ProjectCode,
		Kind:            proj.Kind,
		Status:          proj.Status,
		Name:            proj.Name,
		Description:     proj.Description,
		StartValue:      startVal,
		StartedAt:       formatTimePtr(startedAt),
		ProgressPercent: progressPct,
		Series:          series,
		Target:          target,
		Delivery: MeasurementDeliveryDTO{
			DefinitionOfDone: proj.DefinitionOfDone,
			TargetDate:       formatTimePtr(proj.DeliveryTargetDate),
			CompletedAt:      formatTimePtr(proj.CompletedAt),
		},
		Run: MeasurementRunMetaDTO{
			SeriesRootUUID: derefString(proj.SeriesRootUUID),
			Similar:        proj.RunSimilar,
			ForecastMethod: proj.ForecastMethod,
		},
		CreatedAt: proj.CreatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt: proj.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
	return dto, estimates, &runs, progress, nil
}

func (s *Store) loadSeries(ctx context.Context, projectID int64) ([]MeasurementSeriesDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT uuid::text, series_code, name, unit_slug, COALESCE(unit_label, ''), completion_direction, source
		FROM dw_measurement_series WHERE project_id = $1 ORDER BY id ASC
	`, projectID)
	if err != nil {
		return nil, fmt.Errorf("load series: %w", err)
	}
	defer rows.Close()
	out := make([]MeasurementSeriesDTO, 0)
	for rows.Next() {
		var sr MeasurementSeriesDTO
		if err := rows.Scan(&sr.SeriesUUID, &sr.SeriesCode, &sr.Name, &sr.UnitSlug, &sr.UnitLabel, &sr.CompletionDirection, &sr.Source); err != nil {
			return nil, fmt.Errorf("scan series: %w", err)
		}
		out = append(out, sr)
	}
	return out, rows.Err()
}

func (s *Store) loadTarget(ctx context.Context, projectID int64) (*MeasurementTargetDTO, error) {
	var t MeasurementTargetDTO
	var targetDate, completedAt *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT uuid::text, target_code, name, target_value, target_date, state, completed_at
		FROM dw_measurement_targets WHERE project_id = $1 ORDER BY id ASC LIMIT 1
	`, projectID).Scan(&t.TargetUUID, &t.TargetCode, &t.Name, &t.TargetValue, &targetDate, &t.State, &completedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load target: %w", err)
	}
	t.TargetDate = formatTimePtr(targetDate)
	t.CompletedAt = formatTimePtr(completedAt)
	return &t, nil
}

func (s *Store) loadEstimates(ctx context.Context, projectID int64, deliveryTarget *time.Time, now time.Time) (*ProjectEstimateListDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT uuid::text, estimated_at, low_date, high_date, note
		FROM dw_measurement_estimates
		WHERE project_id = $1
		ORDER BY estimated_at ASC, id ASC
	`, projectID)
	if err != nil {
		return nil, fmt.Errorf("load estimates: %w", err)
	}
	defer rows.Close()

	list := &ProjectEstimateListDTO{
		DeliveryTargetDate: formatTimePtr(deliveryTarget),
		Estimates:          make([]ProjectEstimateDTO, 0),
	}
	var parsed [][3]time.Time
	for rows.Next() {
		var e ProjectEstimateDTO
		var estAt, low, high time.Time
		if err := rows.Scan(&e.EstimateUUID, &estAt, &low, &high, &e.Note); err != nil {
			return nil, fmt.Errorf("scan estimate: %w", err)
		}
		e.EstimatedAt = estAt.UTC().Format(time.RFC3339Nano)
		e.LowDate = low.UTC().Format(time.RFC3339Nano)
		e.HighDate = high.UTC().Format(time.RFC3339Nano)
		list.Estimates = append(list.Estimates, e)
		parsed = append(parsed, [3]time.Time{estAt, low, high})
	}
	list.Latest = buildLatestEstimateSummary(list.Estimates, parsed, deliveryTarget, now)
	return list, rows.Err()
}

func buildLatestEstimateSummary(estimates []ProjectEstimateDTO, parsed [][3]time.Time, deliveryTarget *time.Time, now time.Time) *LatestEstimateSummaryDTO {
	if len(estimates) == 0 {
		return nil
	}
	lastIdx := len(estimates) - 1
	last := parsed[lastIdx]
	summary := &LatestEstimateSummaryDTO{
		Estimate: estimates[lastIdx],
		AgeDays:  max(0, int(now.Sub(last[0]).Hours()/24)),
	}
	if lastIdx > 0 {
		prev := parsed[lastIdx-1]
		prevMid := prev[1].Add(prev[2].Sub(prev[1]) / 2)
		mid := last[1].Add(last[2].Sub(last[1]) / 2)
		diff := int(math.Round(mid.Sub(prevMid).Hours() / 24))
		summary.MovementDays = &diff
	}
	if deliveryTarget != nil {
		p := uniformChanceByTarget(last[1], last[2], *deliveryTarget)
		summary.ChanceByDeliveryTarget = &p
	}
	return summary
}

func uniformChanceByTarget(low, high, target time.Time) float64 {
	if !target.After(low) {
		return 0
	}
	if !target.Before(high) {
		return 1
	}
	span := high.Sub(low).Seconds()
	if span <= 0 {
		return 1
	}
	return target.Sub(low).Seconds() / span
}

func computeProgressPercent(start, current, target float64) float64 {
	span := target - start
	if span == 0 {
		return 100
	}
	frac := (current - start) / span
	if frac < 0 {
		frac = 0
	} else if frac > 1 {
		frac = 1
	}
	return frac * 100
}

func (s *Store) loadCounterProgress(ctx context.Context, proj measurementProjectRow, target *MeasurementTargetDTO, activeRun *activeRunRow) (*CounterProgressDTO, *float64, *time.Time, error) {
	var runFilter *int64
	if activeRun != nil {
		id := activeRun.ID
		runFilter = &id
	}
	var latestVal *float64
	err := s.pool.QueryRow(ctx, `
		SELECT value FROM dw_measurement_observations
		WHERE project_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
		ORDER BY observed_at DESC, id DESC LIMIT 1
	`, proj.ID, runFilter).Scan(&latestVal)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil, fmt.Errorf("load latest observation: %w", err)
	}

	var firstVal *float64
	var firstAt *time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT value, observed_at FROM dw_measurement_observations
		WHERE project_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
		ORDER BY observed_at ASC, id ASC LIMIT 1
	`, proj.ID, runFilter).Scan(&firstVal, &firstAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil, fmt.Errorf("load first observation: %w", err)
	}

	var startVal *float64
	var startedAt *time.Time
	if start := startValue(proj, activeRun); start != nil {
		v := *start
		startVal = &v
	} else if firstVal != nil {
		v := *firstVal
		startVal = &v
	}
	if activeRun != nil && activeRun.StartedAt != nil {
		t := activeRun.StartedAt.UTC()
		startedAt = &t
	} else if proj.StartedAt != nil {
		t := proj.StartedAt.UTC()
		startedAt = &t
	} else if firstAt != nil {
		t := firstAt.UTC()
		startedAt = &t
	}

	var p50 string
	var resRaw []byte
	err = s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_measurement_forecast_runs
		WHERE project_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
		ORDER BY created_at DESC, id DESC LIMIT 1
	`, proj.ID, runFilter).Scan(&resRaw)
	if err == nil {
		var run ForecastRunDTO
		if json.Unmarshal(resRaw, &run) == nil {
			p50 = run.Percentiles["p50"]
		}
	}

	currentVal := latestVal
	if currentVal == nil && startVal != nil {
		v := *startVal
		currentVal = &v
	}
	if currentVal == nil && p50 == "" {
		return nil, startVal, startedAt, nil
	}
	prog := &CounterProgressDTO{Start: startVal, Current: currentVal, ForecastP50: p50}
	if target != nil {
		tVal := target.TargetValue
		prog.Target = &tVal
	}
	if currentVal != nil && target != nil {
		sVal := 0.0
		if startVal != nil {
			sVal = *startVal
		}
		pct := computeProgressPercent(sVal, *currentVal, target.TargetValue)
		prog.Percent = &pct
		prog.ProgressPercent = &pct
	}
	return prog, startVal, startedAt, nil
}

type validatedObservationRow struct {
	idx      int
	seriesID int64
	obsUUID  string
	idemp    *string
	obsAt    time.Time
	value    float64
}

// AddMeasurements validates every row before saving, inserts idempotently, and completes the project when a
// new reading reaches the target. The alerts of that completion are saved in the same transaction.
func (s *Store) AddMeasurements(ctx context.Context, itemID int64, rows []MeasurementRowRequest, now time.Time) (MeasurementBulkResponseDTO, error) {
	if len(rows) > MaxMeasurementsPerBatch {
		return MeasurementBulkResponseDTO{}, newProblem(400, CodeMeasurementLimit, "Too many measurements", "At most 1000 rows per request.")
	}
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return MeasurementBulkResponseDTO{}, err
	}
	var resp MeasurementBulkResponseDTO
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		seriesMap, defaultSeriesID, err := loadSeriesIDMapTx(ctx, tx, proj.ID)
		if err != nil {
			return err
		}
		validated, err := validateBatchObservations(rows, seriesMap, defaultSeriesID)
		if err != nil {
			return err
		}
		latestRunID, err := latestRunIDTx(ctx, tx, proj.ID)
		if err != nil {
			return err
		}
		var added []float64
		resp, added, err = insertBatchObservationsTx(ctx, tx, itemID, proj.ID, latestRunID, validated, now)
		if err != nil {
			return err
		}
		if len(added) > 0 {
			resp.CompletedTargetUUID, err = completeReachedTargetTx(ctx, tx, itemID, proj.ID, latestRunID, added, now)
			if err != nil {
				return err
			}
		}
		if resp.Accepted > 0 {
			return touchItemTx(ctx, tx, itemID, now)
		}
		return nil
	})
	if err != nil {
		return MeasurementBulkResponseDTO{}, err
	}
	return resp, nil
}

func validateBatchObservations(rows []MeasurementRowRequest, seriesMap map[string]int64, defaultSeriesID int64) ([]validatedObservationRow, error) {
	out := make([]validatedObservationRow, 0, len(rows))
	for i, row := range rows {
		if err := validateMeasurementNumber(row.Value, "value"); err != nil {
			return nil, newProblem(400, CodeInvalid, "Invalid measurement row", fmt.Sprintf("row %d: %s", i, err.Error()))
		}
		obsAt, err := parseTimeRFC3339(row.ObservedAt)
		if err != nil {
			return nil, newProblem(400, CodeInvalid, "Invalid measurement row", fmt.Sprintf("row %d: %s", i, err.Error()))
		}
		if err := validateMeasurementTime(obsAt, "observedAt"); err != nil {
			return nil, newProblem(400, CodeInvalid, "Invalid measurement row", fmt.Sprintf("row %d: %s", i, err.Error()))
		}
		seriesID := defaultSeriesID
		if row.SeriesUUID != "" {
			found, ok := seriesMap[row.SeriesUUID]
			if !ok {
				return nil, newProblem(400, CodeInvalid, "Invalid measurement row", fmt.Sprintf("row %d: unknown seriesUuid", i))
			}
			seriesID = found
		}
		obsUUID := strings.TrimSpace(row.ObservationUUID)
		if obsUUID == "" {
			obsUUID = uuid.NewString()
		} else if _, err := uuid.Parse(obsUUID); err != nil {
			return nil, newProblem(400, CodeInvalid, "Invalid measurement row", fmt.Sprintf("row %d: observationUuid must be a valid UUID", i))
		}
		if err := validateTexts(textField{"idempotencyKey", row.IdempotencyKey, maxCodeBytes}); err != nil {
			return nil, newProblem(400, CodeInvalid, "Invalid measurement row", fmt.Sprintf("row %d: %s", i, err.Error()))
		}
		var idemp *string
		if row.IdempotencyKey != "" {
			k := row.IdempotencyKey
			idemp = &k
		}
		out = append(out, validatedObservationRow{
			idx:      i,
			seriesID: seriesID,
			obsUUID:  obsUUID,
			idemp:    idemp,
			obsAt:    obsAt,
			value:    row.Value,
		})
	}
	return out, nil
}

func latestRunIDTx(ctx context.Context, tx pgx.Tx, projectID int64) (*int64, error) {
	var runID int64
	err := tx.QueryRow(ctx, `SELECT id FROM dw_measurement_runs WHERE project_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, projectID).Scan(&runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load latest run: %w", err)
	}
	return &runID, nil
}

// insertBatchObservationsTx stores rows and returns the values that are new. Repeats are accepted but
// not returned, so resending an old measurement never completes a later run.
func insertBatchObservationsTx(
	ctx context.Context, tx pgx.Tx, itemID, projID int64, runID *int64,
	rows []validatedObservationRow, now time.Time,
) (MeasurementBulkResponseDTO, []float64, error) {
	resp := MeasurementBulkResponseDTO{ImportID: uuid.NewString(), Results: make([]MeasurementResultDTO, 0, len(rows))}
	var added []float64
	for _, row := range rows {
		res, isNew, err := insertOneObservationTx(ctx, tx, itemID, projID, runID, row, now)
		if err != nil {
			return MeasurementBulkResponseDTO{}, nil, err
		}
		resp.Results = append(resp.Results, res)
		resp.Accepted++
		if isNew {
			added = append(added, row.value)
		}
	}
	return resp, added, nil
}

func loadSeriesIDMapTx(ctx context.Context, tx pgx.Tx, projectID int64) (map[string]int64, int64, error) {
	rows, err := tx.Query(ctx, `SELECT id, uuid::text FROM dw_measurement_series WHERE project_id = $1 ORDER BY id ASC`, projectID)
	if err != nil {
		return nil, 0, fmt.Errorf("load series map: %w", err)
	}
	defer rows.Close()
	m := make(map[string]int64)
	var first int64
	for rows.Next() {
		var id int64
		var u string
		if err := rows.Scan(&id, &u); err != nil {
			return nil, 0, err
		}
		m[u] = id
		if first == 0 {
			first = id
		}
	}
	if first == 0 {
		return nil, 0, newProblem(400, CodeInvalid, "Series required", "Project has no series.")
	}
	return m, first, rows.Err()
}

// insertOneObservationTx stores row and reports whether it is new. A repeat of a saved row succeeds
// without storing anything; reusing its key for different content is a conflict.
func insertOneObservationTx(
	ctx context.Context, tx pgx.Tx, itemID, projID int64, runID *int64,
	row validatedObservationRow, now time.Time,
) (MeasurementResultDTO, bool, error) {
	var savedUUID string
	err := tx.QueryRow(ctx, `
		INSERT INTO dw_measurement_observations (uuid, item_id, project_id, series_id, run_id, idempotency_key, observed_at, value, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT DO NOTHING
		RETURNING uuid::text
	`, row.obsUUID, itemID, projID, row.seriesID, runID, row.idemp, row.obsAt, row.value, now).Scan(&savedUUID)
	if err == nil {
		return MeasurementResultDTO{RowIndex: row.idx, Success: true, ObservationUUID: savedUUID}, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return MeasurementResultDTO{}, false, fmt.Errorf("insert observation row %d: %w", row.idx, err)
	}
	var same bool
	err = tx.QueryRow(ctx, `
		SELECT uuid::text, series_id = $4 AND observed_at = $5 AND value = $6
		FROM dw_measurement_observations
		WHERE project_id = $1 AND (uuid = $2::uuid OR idempotency_key = $3)
		ORDER BY (idempotency_key = $3) DESC NULLS LAST
		LIMIT 1
	`, projID, row.obsUUID, row.idemp, row.seriesID, row.obsAt, row.value).Scan(&savedUUID, &same)
	if err != nil {
		return MeasurementResultDTO{}, false, fmt.Errorf("load saved observation for row %d: %w", row.idx, err)
	}
	if !same {
		return MeasurementResultDTO{}, false, newProblem(409, CodeConflict, "Observation conflict",
			fmt.Sprintf("row %d: this observationUuid or idempotencyKey is already saved with a different time or value.", row.idx))
	}
	return MeasurementResultDTO{RowIndex: row.idx, Success: true, ObservationUUID: savedUUID}, false, nil
}

// DeleteMeasurement deletes one observation belonging to itemID and returns when it was saved.
// If it was the only value that reached the target, the current run becomes active again.
func (s *Store) DeleteMeasurement(ctx context.Context, itemID int64, obsUUID string, now time.Time) (time.Time, error) {
	if err := validateUUID(obsUUID, "observationUuid"); err != nil {
		return time.Time{}, err
	}
	var savedAt time.Time
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		var projectID int64
		if err := tx.QueryRow(ctx, `
			SELECT project_id FROM dw_measurement_observations WHERE item_id = $1 AND uuid = $2::uuid
		`, itemID, obsUUID).Scan(&projectID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return newProblem(404, CodeNotFound, "Not found", "Measurement not found for this item.")
			}
			return fmt.Errorf("load measurement to delete: %w", err)
		}
		runID, err := latestRunIDTx(ctx, tx, projectID)
		if err != nil {
			return err
		}
		completion, err := loadCompletedTargetTx(ctx, tx, projectID, runID)
		if err != nil {
			return err
		}
		var value float64
		var inCurrentRun bool
		if err := tx.QueryRow(ctx, `
			DELETE FROM dw_measurement_observations
			WHERE project_id = $1 AND uuid = $2::uuid
			RETURNING created_at, value, ($3::bigint IS NULL OR run_id IS NULL OR run_id = $3)
		`, projectID, obsUUID, runID).Scan(&savedAt, &value, &inCurrentRun); err != nil {
			return fmt.Errorf("delete measurement: %w", err)
		}
		if completion != nil && inCurrentRun && reachesTarget(completion.direction, value, completion.targetValue) {
			if err := reopenUnlessStillReachedTx(ctx, tx, itemID, projectID, runID, *completion, now); err != nil {
				return err
			}
		}
		return touchItemTx(ctx, tx, itemID, now)
	})
	if err != nil {
		return time.Time{}, err
	}
	return savedAt, nil
}

type completedTarget struct {
	targetValue float64
	direction   string
}

// loadCompletedTargetTx returns the project's target when it is completed, or nil.
func loadCompletedTargetTx(ctx context.Context, tx pgx.Tx, projectID int64, runID *int64) (*completedTarget, error) {
	var out completedTarget
	err := tx.QueryRow(ctx, `
		SELECT t.target_value
		FROM dw_measurement_targets t
		JOIN dw_measurement_projects p ON p.id = t.project_id
		WHERE t.project_id = $1 AND t.state = 'completed' AND p.status = 'completed'
		ORDER BY t.id ASC LIMIT 1
	`, projectID).Scan(&out.targetValue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load completed target: %w", err)
	}
	out.direction, err = loadCompletionDirection(ctx, tx, projectID, runID, out.targetValue)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func reopenUnlessStillReachedTx(ctx context.Context, tx pgx.Tx, itemID, projectID int64, runID *int64, done completedTarget, now time.Time) error {
	var stillReached bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM dw_measurement_observations
			WHERE project_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
			  AND CASE WHEN $4 THEN value <= $3 ELSE value >= $3 END
		)
	`, projectID, runID, done.targetValue, done.direction == forecast.DirectionDecrease).Scan(&stillReached); err != nil {
		return fmt.Errorf("check remaining measurements: %w", err)
	}
	if stillReached {
		return nil
	}
	_, err := setCompletionTx(ctx, tx, itemID, projectActive, nil, now)
	return err
}

// setCompletionTx is the one place that moves a project, its targets, and its current run between statuses,
// so completing always raises the target alert and reopening always arms it again.
func setCompletionTx(ctx context.Context, tx pgx.Tx, itemID int64, status string, completedAt *time.Time, now time.Time) (int, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE dw_measurement_projects SET status = $2, completed_at = $3, updated_at = $4 WHERE item_id = $1
	`, itemID, status, completedAt, now)
	if err != nil {
		return 0, fmt.Errorf("update project status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not a measurement project.")
	}
	if _, err := tx.Exec(ctx, `
		UPDATE dw_measurement_runs SET status = $2, updated_at = $3
		WHERE id = (SELECT id FROM dw_measurement_runs WHERE item_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1)
	`, itemID, status, now); err != nil {
		return 0, fmt.Errorf("update run status: %w", err)
	}
	if status == projectCanceled {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE dw_measurement_targets SET state = $2, completed_at = $3, updated_at = $4 WHERE item_id = $1
	`, itemID, status, completedAt, now); err != nil {
		return 0, fmt.Errorf("update target state: %w", err)
	}
	if status == projectActive {
		return 0, resetTargetReachedAlertsTx(ctx, tx, itemID, now)
	}
	return evaluateAlertsTx(ctx, tx, itemID, AlertEvent{TargetReached: true}, now)
}

// completeReachedTargetTx completes the active target when any of values reaches it, and returns its UUID.
func completeReachedTargetTx(ctx context.Context, tx pgx.Tx, itemID, projectID int64, runID *int64, values []float64, now time.Time) (string, error) {
	var targetUUID string
	var targetVal float64
	err := tx.QueryRow(ctx, `
		SELECT uuid::text, target_value
		FROM dw_measurement_targets
		WHERE project_id = $1 AND state = 'active'
		ORDER BY id ASC LIMIT 1
	`, projectID).Scan(&targetUUID, &targetVal)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load active target: %w", err)
	}
	direction, err := loadCompletionDirection(ctx, tx, projectID, runID, targetVal)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(values, func(v float64) bool { return reachesTarget(direction, v, targetVal) }) {
		return "", nil
	}
	_, err = setCompletionTx(ctx, tx, itemID, projectCompleted, &now, now)
	return targetUUID, err
}

// loadCompletionDirection reports whether the project's current run counts up or down to targetVal.
// A declared decrease always wins. Otherwise the current run's start value decides, then the
// project's, and only a run with no recorded start falls back to its first measurement.
func loadCompletionDirection(ctx context.Context, q rowQuerier, projectID int64, runID *int64, targetVal float64) (string, error) {
	var kind, declared string
	var startVal, firstVal *float64
	err := q.QueryRow(ctx, `
		SELECT p.kind,
		       COALESCE((SELECT completion_direction FROM dw_measurement_series WHERE project_id = p.id ORDER BY id ASC LIMIT 1), ''),
		       COALESCE((SELECT start_value FROM dw_measurement_runs WHERE id = $2), p.start_value),
		       (SELECT value FROM dw_measurement_observations
		        WHERE project_id = p.id AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
		        ORDER BY observed_at ASC, id ASC LIMIT 1)
		FROM dw_measurement_projects p WHERE p.id = $1
	`, projectID, runID).Scan(&kind, &declared, &startVal, &firstVal)
	if err != nil {
		return "", fmt.Errorf("load completion direction: %w", err)
	}
	if declared == forecast.DirectionDecrease || kind == forecast.KindRunwayForecast {
		return forecast.DirectionDecrease, nil
	}
	from := startVal
	if from == nil {
		from = firstVal
	}
	if from != nil && targetVal < *from {
		return forecast.DirectionDecrease, nil
	}
	return forecast.DirectionIncrease, nil
}

func reachesTarget(direction string, value, target float64) bool {
	if direction == forecast.DirectionDecrease {
		return value <= target
	}
	return value >= target
}

// startValue returns the start of the current run, or of the project when the run has none.
func startValue(proj measurementProjectRow, run *activeRunRow) *float64 {
	if run != nil && run.StartValue != nil {
		return run.StartValue
	}
	return proj.StartValue
}

// ListMeasurements pages recorded observations oldest first using a stable (observed_at, uuid) cursor.
func (s *Store) ListMeasurements(ctx context.Context, itemID int64, runUUID, after string, limit int) (ItemMeasurementPageDTO, error) {
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return ItemMeasurementPageDTO{}, err
	}
	limit = clampLimit(limit)
	selectedRunUUID, runFilter, includeNullRun, err := s.resolveRunFilter(ctx, proj, runUUID)
	if err != nil {
		return ItemMeasurementPageDTO{}, err
	}
	afterTime, afterUUID, err := parseMeasurementCursor(after)
	if err != nil {
		return ItemMeasurementPageDTO{}, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT o.uuid::text, s.uuid::text, o.observed_at, o.value
		FROM dw_measurement_observations o
		JOIN dw_measurement_series s ON s.id = o.series_id
		WHERE o.project_id = $1
		  AND ($2::bigint IS NULL OR o.run_id = $2 OR ($3::boolean AND o.run_id IS NULL))
		  AND ($4::timestamptz IS NULL OR (o.observed_at, o.uuid) > ($4::timestamptz, $5::uuid))
		ORDER BY o.observed_at ASC, o.uuid ASC
		LIMIT $6
	`, proj.ID, runFilter, includeNullRun, afterTime, afterUUID, limit+1)
	if err != nil {
		return ItemMeasurementPageDTO{}, fmt.Errorf("list measurements: %w", err)
	}
	defer rows.Close()

	return scanMeasurementPage(rows, selectedRunUUID, limit)
}

func parseMeasurementCursor(after string) (*time.Time, *string, error) {
	trimmed := strings.TrimSpace(after)
	if trimmed == "" {
		return nil, nil, nil
	}
	tsRaw, idRaw, ok := strings.Cut(trimmed, "|")
	if !ok {
		return nil, nil, newProblem(400, CodeInvalid, "Invalid cursor", "after cursor must have format <timestamp>|<uuid>.")
	}
	ts, err := parseTimeRFC3339(tsRaw)
	if err != nil {
		return nil, nil, newProblem(400, CodeInvalid, "Invalid cursor", err.Error())
	}
	if err := validateUUID(idRaw, "after"); err != nil {
		return nil, nil, err
	}
	return &ts, &idRaw, nil
}

func (s *Store) resolveRunFilter(ctx context.Context, proj measurementProjectRow, runUUID string) (string, *int64, bool, error) {
	if runUUID == "" {
		activeRun, err := loadActiveRun(ctx, s.pool, proj.ID)
		if err != nil {
			return "", nil, false, err
		}
		if activeRun != nil {
			id := activeRun.ID
			return activeRun.UUID, &id, true, nil
		}
		return proj.UUID, nil, true, nil
	}
	if err := validateUUID(runUUID, "run"); err != nil {
		return "", nil, false, err
	}
	var rid int64
	err := s.pool.QueryRow(ctx, `SELECT id FROM dw_measurement_runs WHERE project_id = $1 AND uuid = $2::uuid`, proj.ID, runUUID).Scan(&rid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, newProblem(404, CodeNotFound, "Not found", "Run not found.")
	}
	if err != nil {
		return "", nil, false, fmt.Errorf("lookup run: %w", err)
	}
	return runUUID, &rid, false, nil
}

func scanMeasurementPage(rows pgx.Rows, runUUID string, limit int) (ItemMeasurementPageDTO, error) {
	page := ItemMeasurementPageDTO{RunUUID: runUUID, Rows: make([]ItemMeasurementDTO, 0)}
	var lastAt time.Time
	var lastUUID string
	for rows.Next() {
		var m ItemMeasurementDTO
		var obsAt time.Time
		if err := rows.Scan(&m.ObservationUUID, &m.SeriesUUID, &obsAt, &m.Value); err != nil {
			return ItemMeasurementPageDTO{}, err
		}
		if len(page.Rows) == limit {
			page.NextCursor = fmt.Sprintf("%s|%s", lastAt.UTC().Format(time.RFC3339Nano), lastUUID)
			break
		}
		m.ObservedAt = obsAt.UTC().Format(time.RFC3339Nano)
		page.Rows = append(page.Rows, m)
		lastAt = obsAt
		lastUUID = m.ObservationUUID
	}
	return page, rows.Err()
}

// CreateRun starts a new active run under a measurement project and resets completion state.
func (s *Store) CreateRun(ctx context.Context, itemID int64, req CreateRunRequest, now time.Time) (ItemRunDTO, error) {
	if strings.TrimSpace(req.ProjectCode) == "" {
		return ItemRunDTO{}, newProblem(400, CodeInvalid, "Invalid projectCode", "projectCode is required.")
	}
	if err := validateTexts(textField{"projectCode", req.ProjectCode, maxCodeBytes}, textField{"name", req.Name, maxNameBytes}); err != nil {
		return ItemRunDTO{}, err
	}
	if req.StartValue != nil {
		if err := validateMeasurementNumber(*req.StartValue, "startValue"); err != nil {
			return ItemRunDTO{}, err
		}
	}
	startedAt := now
	if strings.TrimSpace(req.StartedAt) != "" {
		t, err := parseTimeRFC3339(req.StartedAt)
		if err != nil {
			return ItemRunDTO{}, newProblem(400, CodeInvalid, "Invalid startedAt", err.Error())
		}
		if err := validateMeasurementTime(t, "startedAt"); err != nil {
			return ItemRunDTO{}, err
		}
		startedAt = t
	}
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return ItemRunDTO{}, err
	}
	var targetDate *time.Time
	if req.TargetDate != "" {
		t, err := parseTimeRFC3339(req.TargetDate)
		if err != nil {
			return ItemRunDTO{}, newProblem(400, CodeInvalid, "Invalid targetDate", err.Error())
		}
		targetDate = &t
	}
	name := req.Name
	if name == "" {
		name = req.ProjectCode
	}

	var out ItemRunDTO
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		var createdAt time.Time
		err := tx.QueryRow(ctx, `
			INSERT INTO dw_measurement_runs (uuid, item_id, project_id, project_code, name, status, target_date, start_value, started_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, 'active', $6, $7, $8, $9, $9)
			RETURNING uuid::text, name, status, created_at
		`, uuid.NewString(), itemID, proj.ID, req.ProjectCode, name, targetDate, req.StartValue, startedAt, now).Scan(&out.RunUUID, &out.Name, &out.Status, &createdAt)
		if err != nil {
			return fmt.Errorf("create run: %w", err)
		}
		out.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		if _, err := setCompletionTx(ctx, tx, itemID, projectActive, nil, now); err != nil {
			return err
		}
		if targetDate != nil {
			if _, err := tx.Exec(ctx, `UPDATE dw_measurement_projects SET delivery_target_date = $2 WHERE id = $1`, proj.ID, targetDate); err != nil {
				return fmt.Errorf("set project date for new run: %w", err)
			}
			if _, err := tx.Exec(ctx, `UPDATE dw_measurement_targets SET target_date = $2 WHERE project_id = $1`, proj.ID, targetDate); err != nil {
				return fmt.Errorf("set target date for new run: %w", err)
			}
		}
		return touchItemTx(ctx, tx, itemID, now)
	})
	if err != nil {
		return ItemRunDTO{}, err
	}
	return out, nil
}

// ListRuns pages a project's runs newest first.
func (s *Store) ListRuns(ctx context.Context, itemID int64, after string, limit int) (ItemRunPageDTO, error) {
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return ItemRunPageDTO{}, err
	}
	limit = clampLimit(limit)
	cursor := parseCursor(after)
	rows, err := s.pool.Query(ctx, `
		SELECT id, uuid::text, name, status, created_at
		FROM dw_measurement_runs
		WHERE project_id = $1
		  AND ($2 = 0 OR (created_at, id) < (SELECT created_at, id FROM dw_measurement_runs WHERE id = $2 AND project_id = $1))
		ORDER BY created_at DESC, id DESC
		LIMIT $3
	`, proj.ID, cursor, limit+1)
	if err != nil {
		return ItemRunPageDTO{}, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()

	page := ItemRunPageDTO{Runs: make([]ItemRunDTO, 0)}
	var lastID int64
	for rows.Next() {
		var id int64
		var r ItemRunDTO
		var createdAt time.Time
		if err := rows.Scan(&id, &r.RunUUID, &r.Name, &r.Status, &createdAt); err != nil {
			return ItemRunPageDTO{}, err
		}
		if len(page.Runs) == limit {
			page.NextCursor = fmt.Sprintf("%d", lastID)
			break
		}
		r.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		page.Runs = append(page.Runs, r)
		lastID = id
	}
	return page, rows.Err()
}

// CreateEstimate records a delivery estimate on a measurement project.
func (s *Store) CreateEstimate(ctx context.Context, itemID int64, req CreateEstimateRequest, now time.Time) (ProjectEstimateDTO, error) {
	if err := validateTexts(textField{"note", req.Note, maxTextBytes}); err != nil {
		return ProjectEstimateDTO{}, err
	}
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return ProjectEstimateDTO{}, err
	}
	low, err := parseTimeRFC3339(req.LowDate)
	if err != nil {
		return ProjectEstimateDTO{}, newProblem(400, CodeInvalid, "Invalid lowDate", err.Error())
	}
	high, err := parseTimeRFC3339(req.HighDate)
	if err != nil {
		return ProjectEstimateDTO{}, newProblem(400, CodeInvalid, "Invalid highDate", err.Error())
	}
	if high.Before(low) {
		return ProjectEstimateDTO{}, newProblem(400, CodeInvalid, "Invalid range", "highDate must be on or after lowDate.")
	}
	estAt := now
	if req.EstimatedAt != "" {
		t, err := parseTimeRFC3339(req.EstimatedAt)
		if err != nil {
			return ProjectEstimateDTO{}, newProblem(400, CodeInvalid, "Invalid estimatedAt", err.Error())
		}
		estAt = t
	}
	for field, at := range map[string]time.Time{"lowDate": low, "highDate": high, "estimatedAt": estAt} {
		if err := validateMeasurementTime(at, field); err != nil {
			return ProjectEstimateDTO{}, err
		}
	}
	var out ProjectEstimateDTO
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM dw_measurement_estimates WHERE project_id = $1`, proj.ID).Scan(&count); err != nil {
			return fmt.Errorf("count estimates: %w", err)
		}
		if count >= MaxEstimatesPerItem {
			return newProblem(422, CodeMeasurementLimit, "Too many estimates", fmt.Sprintf("An item keeps at most %d estimates.", MaxEstimatesPerItem))
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO dw_measurement_estimates (uuid, item_id, project_id, estimated_at, low_date, high_date, note, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			RETURNING uuid::text
		`, uuid.NewString(), itemID, proj.ID, estAt, low, high, req.Note, now).Scan(&out.EstimateUUID); err != nil {
			return fmt.Errorf("insert estimate: %w", err)
		}
		freshAgeDays := 0
		if _, err := evaluateAlertsTx(ctx, tx, itemID, AlertEvent{EstimateAgeDays: &freshAgeDays}, now); err != nil {
			return err
		}
		return touchItemTx(ctx, tx, itemID, now)
	})
	if err != nil {
		return ProjectEstimateDTO{}, err
	}
	out.EstimatedAt = estAt.UTC().Format(time.RFC3339Nano)
	out.LowDate = low.UTC().Format(time.RFC3339Nano)
	out.HighDate = high.UTC().Format(time.RFC3339Nano)
	out.Note = req.Note
	return out, nil
}

// SetProjectStatus changes a measurement project's lifecycle status and records any triggered alerts in the same transaction.
// completedAt is when the project completed and is ignored for other statuses.
func (s *Store) SetProjectStatus(ctx context.Context, itemID int64, status string, completedAt *time.Time, now time.Time) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		if _, err := setCompletionTx(ctx, tx, itemID, status, completedAt, now); err != nil {
			return err
		}
		return touchItemTx(ctx, tx, itemID, now)
	})
}

// LoadForecastInput gathers the project state and observations needed by Forecaster.
func (s *Store) LoadForecastInput(ctx context.Context, itemID int64, req RunForecastRequest, now time.Time) (ForecastInput, int64, error) {
	if req.Method != "" && !isValidForecastMethod(req.Method) {
		return ForecastInput{}, 0, newProblem(400, CodeInvalid, "Invalid method", "unsupported forecast method.")
	}
	if req.SampleCount != nil && (*req.SampleCount < 1 || *req.SampleCount > forecast.MaxSimulations) {
		return ForecastInput{}, 0, newProblem(400, CodeInvalid, "Invalid sampleCount", fmt.Sprintf("sampleCount must be between 1 and %d.", forecast.MaxSimulations))
	}
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	target, err := s.loadTarget(ctx, proj.ID)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	activeRun, err := loadActiveRun(ctx, s.pool, proj.ID)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	activeRunID := activeRun.idOrNil()
	obs, err := s.loadForecastObservations(ctx, proj.ID, activeRunID)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	var priorRuns [][]ObservationInput
	pooledRuns := 1
	if proj.RunSimilar && activeRunID != nil {
		priorRuns, err = s.loadPriorRunObservations(ctx, proj.ID, *activeRunID)
		if err != nil {
			return ForecastInput{}, 0, err
		}
		pooledRuns += len(priorRuns)
	}
	from, err := parseOptionalForecastFrom(req.ForecastFrom)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	if from != nil {
		if err := validateMeasurementTime(*from, "forecastFrom"); err != nil {
			return ForecastInput{}, 0, err
		}
	}
	method := req.Method
	if method == "" {
		method = proj.ForecastMethod
	}
	var seed int64
	if req.Seed != nil {
		seed = *req.Seed
	}
	samples := forecast.DefaultSimulations
	if req.SampleCount != nil {
		samples = *req.SampleCount
	}
	in := ForecastInput{
		ProjectUUID: proj.UUID, ProjectCode: proj.ProjectCode, ProjectKind: proj.Kind, ProjectName: proj.Name,
		Method: method, Seed: seed, SampleCount: samples, ForecastFrom: from,
		Observations: obs, PriorRuns: priorRuns, PooledRuns: pooledRuns, Now: now,
	}
	if target != nil {
		in.TargetValue = target.TargetValue
	}
	in.CompletionDirection, err = loadCompletionDirection(ctx, s.pool, proj.ID, activeRunID, in.TargetValue)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	if proj.DeliveryTargetDate != nil {
		dt := proj.DeliveryTargetDate.UTC()
		in.TargetDate = &dt
	} else if target != nil && target.TargetDate != "" {
		if t, err := parseTimeRFC3339(target.TargetDate); err == nil {
			in.TargetDate = &t
		}
	}
	return in, proj.ID, nil
}

func (s *Store) loadForecastObservations(ctx context.Context, projectID int64, activeRunID *int64) ([]ObservationInput, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT observed_at, value FROM (
			SELECT observed_at, value, id
			FROM dw_measurement_observations
			WHERE project_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
			ORDER BY observed_at DESC, id DESC
			LIMIT $3
		) recent
		ORDER BY observed_at ASC, id ASC
	`, projectID, activeRunID, MaxForecastObservations)
	if err != nil {
		return nil, fmt.Errorf("load observations for forecast: %w", err)
	}
	defer rows.Close()
	obs := make([]ObservationInput, 0)
	for rows.Next() {
		var o ObservationInput
		if err := rows.Scan(&o.ObservedAt, &o.Value); err != nil {
			return nil, err
		}
		obs = append(obs, o)
	}
	return obs, rows.Err()
}

func (s *Store) loadPriorRunObservations(ctx context.Context, projectID, activeRunID int64) ([][]ObservationInput, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT run_id, observed_at, value FROM (
			SELECT run_id, observed_at, value, id
			FROM dw_measurement_observations
			WHERE project_id = $1 AND run_id IS NOT NULL AND run_id <> $2
			ORDER BY run_id DESC, observed_at DESC, id DESC
			LIMIT $3
		) recent
		ORDER BY run_id ASC, observed_at ASC, id ASC
	`, projectID, activeRunID, MaxForecastObservations)
	if err != nil {
		return nil, fmt.Errorf("load prior run observations: %w", err)
	}
	defer rows.Close()
	byRun := make(map[int64][]ObservationInput)
	var order []int64
	for rows.Next() {
		var rid int64
		var o ObservationInput
		if err := rows.Scan(&rid, &o.ObservedAt, &o.Value); err != nil {
			return nil, err
		}
		if _, exists := byRun[rid]; !exists {
			order = append(order, rid)
		}
		byRun[rid] = append(byRun[rid], o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([][]ObservationInput, 0, len(order))
	for _, rid := range order {
		if len(byRun[rid]) >= 2 {
			out = append(out, byRun[rid])
		}
	}
	return out, nil
}

func parseOptionalForecastFrom(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	t, err := parseTimeRFC3339(raw)
	if err != nil {
		return nil, newProblem(400, CodeInvalid, "Invalid forecastFrom", err.Error())
	}
	return &t, nil
}

// SaveForecastRun persists a computed forecast run with the alerts ev triggers, and returns the stored DTO.
func (s *Store) SaveForecastRun(ctx context.Context, itemID, projectID int64, run ForecastRunDTO, forecastFrom *time.Time, ev AlertEvent, now time.Time) (ForecastRunDTO, error) {
	if run.ForecastRunUUID == "" {
		run.ForecastRunUUID = uuid.NewString()
	}
	if run.GeneratedAt == "" {
		run.GeneratedAt = now.UTC().Format(time.RFC3339Nano)
	}
	if run.Percentiles == nil {
		run.Percentiles = map[string]string{}
	}
	if run.Provenance == nil {
		run.Provenance = map[string]string{}
	}
	raw, err := json.Marshal(run)
	if err != nil {
		return ForecastRunDTO{}, fmt.Errorf("marshal forecast run: %w", err)
	}
	genAt, _ := parseTimeRFC3339(run.GeneratedAt)
	if genAt.IsZero() {
		genAt = now
	}
	if err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		runID, err := latestRunIDTx(ctx, tx, projectID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO dw_measurement_forecast_runs (
				uuid, item_id, project_id, run_id, status, method, seed, sample_count,
				input_count, forecast_from, generated_at, result_json, created_at
			) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13)
		`, run.ForecastRunUUID, itemID, projectID, runID, run.Status, run.Method, run.Seed, run.SampleCount,
			run.InputCount, forecastFrom, genAt, raw, now)
		if err != nil {
			return fmt.Errorf("insert forecast run: %w", err)
		}
		if _, err := evaluateAlertsTx(ctx, tx, itemID, ev, now); err != nil {
			return err
		}
		return touchItemTx(ctx, tx, itemID, now)
	}); err != nil {
		return ForecastRunDTO{}, err
	}
	return run, nil
}

// GetLatestForecastRun returns the newest stored forecast run for the item's active measurement run,
// ordered by creation time (created_at DESC, id DESC) so backdated observations never get stuck behind older runs.
// found is false when the item has no forecast yet.
func (s *Store) GetLatestForecastRun(ctx context.Context, itemID int64) (run ForecastRunDTO, found bool, err error) {
	var activeRunID *int64
	if proj, err := s.loadMeasurementProject(ctx, itemID); err == nil {
		if activeRun, err := loadActiveRun(ctx, s.pool, proj.ID); err == nil && activeRun != nil {
			id := activeRun.ID
			activeRunID = &id
		}
	}
	var raw []byte
	err = s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_measurement_forecast_runs
		WHERE item_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
		ORDER BY created_at DESC, id DESC LIMIT 1
	`, itemID, activeRunID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ForecastRunDTO{}, false, nil
	}
	if err != nil {
		return ForecastRunDTO{}, false, fmt.Errorf("get latest forecast: %w", err)
	}
	var out ForecastRunDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return ForecastRunDTO{}, false, fmt.Errorf("decode forecast run: %w", err)
	}
	return out, true, nil
}

// DeleteCurrentRunForecasts clears stored forecast runs for the active run when a forecaster cannot recompute them.
func (s *Store) DeleteCurrentRunForecasts(ctx context.Context, itemID int64) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM dw_measurement_forecast_runs
		WHERE item_id = $1
		  AND (run_id IS NULL OR run_id = (
			SELECT id FROM dw_measurement_runs WHERE item_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1
		  ))
	`, itemID)
	if err != nil {
		return fmt.Errorf("delete current run forecasts: %w", err)
	}
	return nil
}

// DeleteForecastsSince removes the current run's stored forecasts made at or after since.
func (s *Store) DeleteForecastsSince(ctx context.Context, itemID int64, since time.Time) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM dw_measurement_forecast_runs
		WHERE item_id = $1 AND created_at >= $2
		  AND (run_id IS NULL OR run_id = (
			SELECT id FROM dw_measurement_runs WHERE item_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1
		  ))
	`, itemID, since)
	if err != nil {
		return fmt.Errorf("delete outdated forecasts: %w", err)
	}
	return nil
}

// GetForecastRunByUUID returns a specific stored forecast run belonging to itemID.
func (s *Store) GetForecastRunByUUID(ctx context.Context, itemID int64, runUUID string) (ForecastRunDTO, error) {
	if err := validateUUID(runUUID, "runUuid"); err != nil {
		return ForecastRunDTO{}, err
	}
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_measurement_forecast_runs
		WHERE item_id = $1 AND uuid = $2::uuid
	`, itemID, runUUID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ForecastRunDTO{}, newProblem(404, CodeNotFound, "Forecast not found", "No matching forecast run for this item.")
	}
	if err != nil {
		return ForecastRunDTO{}, fmt.Errorf("get forecast by uuid: %w", err)
	}
	var out ForecastRunDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return ForecastRunDTO{}, fmt.Errorf("decode forecast run: %w", err)
	}
	return out, nil
}

// BuildForecastStory builds the ForecastStoryDTO from live observations, estimates, and stored forecast snapshots.
func (s *Store) BuildForecastStory(ctx context.Context, itemID int64, now time.Time) (ForecastStoryDTO, error) {
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return ForecastStoryDTO{}, err
	}
	target, err := s.loadTarget(ctx, proj.ID)
	if err != nil {
		return ForecastStoryDTO{}, err
	}
	activeRun, err := loadActiveRun(ctx, s.pool, proj.ID)
	if err != nil {
		return ForecastStoryDTO{}, err
	}
	var runFilter *int64
	if activeRun != nil {
		id := activeRun.ID
		runFilter = &id
	}
	obs, truncated, err := s.loadRecentStoryObservations(ctx, proj.ID, runFilter)
	if err != nil {
		return ForecastStoryDTO{}, err
	}
	snaps, latestUUID, latestEngine, err := s.loadStorySnapshots(ctx, proj.ID, runFilter)
	if err != nil {
		return ForecastStoryDTO{}, err
	}
	estList, err := s.loadEstimates(ctx, proj.ID, proj.DeliveryTargetDate, now)
	if err != nil {
		return ForecastStoryDTO{}, err
	}
	tgt := ForecastStoryTargetDTO{Available: target != nil}
	if target != nil {
		tgt.Label, tgt.Value, tgt.Deadline = target.Name, target.TargetValue, target.TargetDate
	}
	return ForecastStoryDTO{
		ProjectUUID: proj.UUID, ProjectName: proj.Name, ProjectKind: proj.Kind, State: proj.Status,
		CurrentSnapshotUUID: latestUUID, Truncated: truncated, Target: tgt, Observations: obs, Snapshots: snaps,
		Delivery:     StoryDeliveryDTO{TargetDate: formatTimePtr(proj.DeliveryTargetDate), Estimates: toStoryEstimates(estList)},
		Presentation: json.RawMessage(`{"version":1,"presetId":"default","renderer":"svg","caption":"","summary":"","nonColorEncoding":"position","width":640,"height":320,"layers":[],"references":[],"tableColumns":[],"tableRows":[]}`),
		Trust:        StoryTrustDTO{State: "ok", Evidence: "observations", ObservationCount: len(obs), SnapshotCount: len(snaps)},
		Provenance:   StoryProvenanceDTO{Owner: "done-when", GeneratedAt: now.UTC().Format(time.RFC3339Nano), LatestEngine: latestEngine},
	}, nil
}

func (s *Store) loadRecentStoryObservations(ctx context.Context, projectID int64, runFilter *int64) ([]StoryObservationDTO, bool, error) {
	obsRows, err := s.pool.Query(ctx, `
		SELECT observed_at, value FROM dw_measurement_observations
		WHERE project_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
		ORDER BY observed_at DESC, id DESC LIMIT 501
	`, projectID, runFilter)
	if err != nil {
		return nil, false, fmt.Errorf("load story observations: %w", err)
	}
	defer obsRows.Close()
	obs := make([]StoryObservationDTO, 0)
	for obsRows.Next() {
		var t time.Time
		var v float64
		if err := obsRows.Scan(&t, &v); err != nil {
			return nil, false, err
		}
		obs = append(obs, StoryObservationDTO{ObservedAt: t.UTC().Format(time.RFC3339Nano), Value: v})
	}
	if err := obsRows.Err(); err != nil {
		return nil, false, err
	}
	truncated := len(obs) > 500
	if truncated {
		obs = obs[:500]
	}
	for i, j := 0, len(obs)-1; i < j; i, j = i+1, j-1 {
		obs[i], obs[j] = obs[j], obs[i]
	}
	return obs, truncated, nil
}

func (s *Store) loadStorySnapshots(ctx context.Context, projectID int64, runFilter *int64) ([]StorySnapshotDTO, string, string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT result_json FROM dw_measurement_forecast_runs
		WHERE project_id = $1 AND ($2::bigint IS NULL OR run_id = $2 OR run_id IS NULL)
		ORDER BY created_at DESC, id DESC LIMIT 50
	`, projectID, runFilter)
	if err != nil {
		return nil, "", "", fmt.Errorf("load story snapshots: %w", err)
	}
	defer rows.Close()
	snaps := make([]StorySnapshotDTO, 0)
	var latestUUID, latestEngine string
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, "", "", err
		}
		var run ForecastRunDTO
		if json.Unmarshal(raw, &run) != nil {
			continue
		}
		if latestUUID == "" {
			latestUUID = run.ForecastRunUUID
			latestEngine = run.Method
		}
		snaps = append(snaps, StorySnapshotDTO{
			RunUUID:       run.ForecastRunUUID,
			AsOfAt:        run.GeneratedAt,
			GeneratedAt:   run.GeneratedAt,
			InputCount:    run.InputCount,
			IntervalState: "available",
			Method:        run.Method,
			Movement:      "steady",
			Percentiles:   run.Percentiles,
			SampleCount:   run.SampleCount,
			Status:        run.Status,
			Warnings:      run.Warnings,
		})
	}
	return snaps, latestUUID, latestEngine, rows.Err()
}

func toStoryEstimates(estList *ProjectEstimateListDTO) []StoryEstimateRecordDTO {
	out := make([]StoryEstimateRecordDTO, 0)
	if estList == nil {
		return out
	}
	var prevMid *time.Time
	for _, e := range estList.Estimates {
		low, _ := parseTimeRFC3339(e.LowDate)
		high, _ := parseTimeRFC3339(e.HighDate)
		rec := StoryEstimateRecordDTO{
			EstimatedAt: e.EstimatedAt,
			Low:         e.LowDate,
			High:        e.HighDate,
			Note:        e.Note,
			WidthDays:   int(math.Round(high.Sub(low).Hours() / 24)),
		}
		mid := low.Add(high.Sub(low) / 2)
		if prevMid != nil {
			d := int(math.Round(mid.Sub(*prevMid).Hours() / 24))
			rec.MovementDays = &d
		}
		prevMid = &mid
		out = append(out, rec)
	}
	return out
}
