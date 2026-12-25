package items

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	CreatedAt          time.Time
	UpdatedAt          time.Time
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
	if math.IsNaN(req.Target.TargetValue) || math.IsInf(req.Target.TargetValue, 0) {
		return newProblem(400, CodeInvalid, "Invalid targetValue", "targetValue must be a finite number.")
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
			delivery_target_date, forecast_method, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'active', $5, $6, $7, $8, $9, $9)
		RETURNING id
	`, projUUID, itemID, projCode, projKind, req.Name, req.Description, targetDate, ForecastMethodBayesian, now).Scan(&projID)
	if err != nil {
		return fmt.Errorf("insert measurement project: %w", err)
	}
	if err := insertInitialSeriesTx(ctx, tx, itemID, projID, req.Series, now); err != nil {
		return err
	}
	if err := insertInitialTargetTx(ctx, tx, itemID, projID, req.Target, targetDate, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO dw_measurement_runs (uuid, item_id, project_id, project_code, name, status, target_date, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, 'active', $6, $7, $7)
	`, uuid.NewString(), itemID, projID, projCode, req.Name, targetDate, now)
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

func isValidProjectStatus(s string) bool {
	return s == "active" || s == "completed" || s == "canceled"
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

func updateMeasurementProjectTx(ctx context.Context, tx pgx.Tx, itemID int64, req *UpdateProjectRequest, now time.Time) error {
	if req.Status != nil && !isValidProjectStatus(*req.Status) {
		return newProblem(400, CodeInvalid, "Invalid status", "status must be active, completed, or canceled.")
	}
	if req.ForecastMethod != nil && !isValidForecastMethod(*req.ForecastMethod) {
		return newProblem(400, CodeInvalid, "Invalid forecastMethod", "unsupported forecast method.")
	}
	updateDeliveryDate := req.DeliveryTargetDate != nil
	var deliveryTarget *time.Time
	if req.DeliveryTargetDate != nil && strings.TrimSpace(*req.DeliveryTargetDate) != "" {
		t, err := parseTimeRFC3339(*req.DeliveryTargetDate)
		if err != nil {
			return newProblem(400, CodeInvalid, "Invalid deliveryTargetDate", err.Error())
		}
		deliveryTarget = &t
	}
	tag, err := tx.Exec(ctx, `
		UPDATE dw_measurement_projects
		SET name = COALESCE($2, name),
		    description = COALESCE($3, description),
		    status = COALESCE($4, status),
		    definition_of_done = COALESCE($5, definition_of_done),
		    delivery_target_date = CASE WHEN $6 THEN $7 ELSE delivery_target_date END,
		    forecast_method = COALESCE($8, forecast_method),
		    run_similar = COALESCE($9, run_similar),
		    updated_at = $10
		WHERE item_id = $1
	`, itemID, req.Name, req.Description, req.Status, req.DefinitionOfDone, updateDeliveryDate, deliveryTarget, req.ForecastMethod, req.RunSimilar, now)
	if err != nil {
		return fmt.Errorf("update measurement project: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return newProblem(404, CodeNotFound, "Not found", "Measurement project not found.")
	}
	if updateDeliveryDate {
		if _, err := tx.Exec(ctx, `
			UPDATE dw_measurement_targets SET target_date = $2, updated_at = $3 WHERE item_id = $1
		`, itemID, deliveryTarget, now); err != nil {
			return fmt.Errorf("sync target date: %w", err)
		}
	}
	if req.Name != nil {
		if _, err := tx.Exec(ctx, `UPDATE dw_items SET name = $2 WHERE id = $1`, itemID, *req.Name); err != nil {
			return fmt.Errorf("sync item name: %w", err)
		}
	}
	return nil
}

func (s *Store) loadMeasurementProject(ctx context.Context, itemID int64) (measurementProjectRow, error) {
	var row measurementProjectRow
	err := s.pool.QueryRow(ctx, `
		SELECT id, uuid::text, item_id, project_code, kind, status, name, description,
		       definition_of_done, delivery_target_date, completed_at, series_root_uuid::text,
		       run_similar, forecast_method, created_at, updated_at
		FROM dw_measurement_projects WHERE item_id = $1
	`, itemID).Scan(
		&row.ID, &row.UUID, &row.ItemID, &row.ProjectCode, &row.Kind, &row.Status, &row.Name, &row.Description,
		&row.DefinitionOfDone, &row.DeliveryTargetDate, &row.CompletedAt, &row.SeriesRootUUID,
		&row.RunSimilar, &row.ForecastMethod, &row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return measurementProjectRow{}, newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not a measurement project.")
	}
	if err != nil {
		return measurementProjectRow{}, fmt.Errorf("load measurement project: %w", err)
	}
	return row, nil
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
	progress, err := s.loadCounterProgress(ctx, proj.ID, target)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	dto := &MeasurementProjectDTO{
		ProjectUUID: proj.UUID,
		ProjectCode: proj.ProjectCode,
		Kind:        proj.Kind,
		Status:      proj.Status,
		Name:        proj.Name,
		Description: proj.Description,
		Series:      series,
		Target:      target,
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

func (s *Store) loadCounterProgress(ctx context.Context, projectID int64, target *MeasurementTargetDTO) (*CounterProgressDTO, error) {
	var latestVal *float64
	err := s.pool.QueryRow(ctx, `
		SELECT value FROM dw_measurement_observations
		WHERE project_id = $1 ORDER BY observed_at DESC, id DESC LIMIT 1
	`, projectID).Scan(&latestVal)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("load latest observation: %w", err)
	}
	var p50 string
	var resRaw []byte
	err = s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_measurement_forecast_runs
		WHERE project_id = $1 ORDER BY generated_at DESC, id DESC LIMIT 1
	`, projectID).Scan(&resRaw)
	if err == nil {
		var run ForecastRunDTO
		if json.Unmarshal(resRaw, &run) == nil {
			p50 = run.Percentiles["p50"]
		}
	}
	if latestVal == nil && p50 == "" {
		return nil, nil
	}
	prog := &CounterProgressDTO{Current: latestVal, ForecastP50: p50}
	if latestVal != nil && target != nil && target.TargetValue > 0 {
		pct := (*latestVal / target.TargetValue) * 100
		prog.Percent = &pct
	}
	return prog, nil
}

// AddMeasurements inserts a batch of measurements idempotently and updates target completion when reached.
func (s *Store) AddMeasurements(ctx context.Context, itemID int64, rows []MeasurementRowRequest, now time.Time) (MeasurementBulkResponseDTO, error) {
	if len(rows) > MaxMeasurementsPerBatch {
		return MeasurementBulkResponseDTO{}, newProblem(400, CodeMeasurementLimit, "Too many measurements", "At most 1000 rows per request.")
	}
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return MeasurementBulkResponseDTO{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MeasurementBulkResponseDTO{}, fmt.Errorf("begin measurements: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	seriesMap, defaultSeriesID, err := loadSeriesIDMapTx(ctx, tx, proj.ID)
	if err != nil {
		return MeasurementBulkResponseDTO{}, err
	}
	latestRunID := latestRunIDTx(ctx, tx, proj.ID)
	resp, minVal, maxVal, hasAccepted := insertBatchObservationsTx(ctx, tx, itemID, proj.ID, seriesMap, defaultSeriesID, latestRunID, rows, now)
	if hasAccepted {
		completedUUID, err := maybeCompleteTargetTx(ctx, tx, proj, minVal, maxVal, now)
		if err != nil {
			return MeasurementBulkResponseDTO{}, err
		}
		resp.CompletedTargetUUID = completedUUID
		if err := touchItemTx(ctx, tx, itemID, now); err != nil {
			return MeasurementBulkResponseDTO{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return MeasurementBulkResponseDTO{}, fmt.Errorf("commit measurements: %w", err)
	}
	return resp, nil
}

func latestRunIDTx(ctx context.Context, tx pgx.Tx, projectID int64) *int64 {
	var runID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM dw_measurement_runs WHERE project_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, projectID).Scan(&runID); err == nil {
		return &runID
	}
	return nil
}

func insertBatchObservationsTx(
	ctx context.Context, tx pgx.Tx, itemID, projID int64,
	seriesMap map[string]int64, defaultSeriesID int64, runID *int64,
	rows []MeasurementRowRequest, now time.Time,
) (MeasurementBulkResponseDTO, float64, float64, bool) {
	resp := MeasurementBulkResponseDTO{ImportID: uuid.NewString(), Results: make([]MeasurementResultDTO, 0, len(rows))}
	var minVal, maxVal float64
	hasAccepted := false
	for i, row := range rows {
		res, val, ok := insertOneObservationTx(ctx, tx, itemID, projID, seriesMap, defaultSeriesID, runID, i, row, now)
		resp.Results = append(resp.Results, res)
		if !ok {
			resp.Rejected++
			continue
		}
		resp.Accepted++
		if !hasAccepted {
			minVal, maxVal = val, val
			hasAccepted = true
		} else {
			minVal = min(minVal, val)
			maxVal = max(maxVal, val)
		}
	}
	return resp, minVal, maxVal, hasAccepted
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

func insertOneObservationTx(
	ctx context.Context, tx pgx.Tx, itemID, projID int64,
	seriesMap map[string]int64, defaultSeriesID int64, runID *int64,
	idx int, row MeasurementRowRequest, now time.Time,
) (MeasurementResultDTO, float64, bool) {
	if math.IsNaN(row.Value) || math.IsInf(row.Value, 0) {
		return MeasurementResultDTO{RowIndex: idx, Success: false, Status: 400, Title: "Invalid value", Detail: "value must be finite"}, 0, false
	}
	obsAt, err := parseTimeRFC3339(row.ObservedAt)
	if err != nil {
		return MeasurementResultDTO{RowIndex: idx, Success: false, Status: 400, Title: "Invalid observedAt", Detail: err.Error()}, 0, false
	}
	seriesID := defaultSeriesID
	if row.SeriesUUID != "" {
		found, ok := seriesMap[row.SeriesUUID]
		if !ok {
			return MeasurementResultDTO{RowIndex: idx, Success: false, Status: 400, Title: "Unknown series", Detail: "seriesUuid not found"}, 0, false
		}
		seriesID = found
	}
	obsUUID := strings.TrimSpace(row.ObservationUUID)
	if obsUUID == "" {
		obsUUID = uuid.NewString()
	} else if _, err := uuid.Parse(obsUUID); err != nil {
		return MeasurementResultDTO{RowIndex: idx, Success: false, Status: 400, Title: "Invalid observationUuid", Detail: "observationUuid must be a valid UUID"}, 0, false
	}
	var idemp *string
	if row.IdempotencyKey != "" {
		k := row.IdempotencyKey
		idemp = &k
	}
	var insertedUUID string
	err = tx.QueryRow(ctx, `
		INSERT INTO dw_measurement_observations (uuid, item_id, project_id, series_id, run_id, idempotency_key, observed_at, value, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT DO NOTHING
		RETURNING uuid::text
	`, obsUUID, itemID, projID, seriesID, runID, idemp, obsAt, row.Value, now).Scan(&insertedUUID)
	if errors.Is(err, pgx.ErrNoRows) {
		existingUUID, existingVal, ok := lookupExistingObservationTx(ctx, tx, projID, idemp, obsUUID)
		if ok {
			return MeasurementResultDTO{RowIndex: idx, Success: true, ObservationUUID: existingUUID}, existingVal, true
		}
		return MeasurementResultDTO{RowIndex: idx, Success: true, ObservationUUID: obsUUID}, row.Value, true
	}
	if err != nil {
		return MeasurementResultDTO{RowIndex: idx, Success: false, Status: 400, Title: "Insert failed", Detail: "invalid row"}, 0, false
	}
	return MeasurementResultDTO{RowIndex: idx, Success: true, ObservationUUID: insertedUUID}, row.Value, true
}

func lookupExistingObservationTx(ctx context.Context, tx pgx.Tx, projectID int64, idemp *string, obsUUID string) (string, float64, bool) {
	var existingUUID string
	var existingVal float64
	if idemp != nil {
		err := tx.QueryRow(ctx, `
			SELECT uuid::text, value FROM dw_measurement_observations
			WHERE project_id = $1 AND idempotency_key = $2
		`, projectID, *idemp).Scan(&existingUUID, &existingVal)
		if err == nil {
			return existingUUID, existingVal, true
		}
	}
	err := tx.QueryRow(ctx, `
		SELECT uuid::text, value FROM dw_measurement_observations
		WHERE project_id = $1 AND uuid = $2::uuid
	`, projectID, obsUUID).Scan(&existingUUID, &existingVal)
	if err == nil {
		return existingUUID, existingVal, true
	}
	return "", 0, false
}

func maybeCompleteTargetTx(ctx context.Context, tx pgx.Tx, proj measurementProjectRow, minVal, maxVal float64, now time.Time) (string, error) {
	var targetID int64
	var targetUUID string
	var targetVal float64
	err := tx.QueryRow(ctx, `
		SELECT id, uuid::text, target_value
		FROM dw_measurement_targets
		WHERE project_id = $1 AND state = 'active'
		ORDER BY id ASC LIMIT 1
	`, proj.ID).Scan(&targetID, &targetUUID, &targetVal)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load active target: %w", err)
	}

	direction := resolveCompletionDirectionTx(ctx, tx, proj, targetVal)
	reached := false
	if direction == forecast.DirectionDecrease {
		reached = minVal <= targetVal
	} else {
		reached = maxVal >= targetVal
	}
	if !reached {
		return "", nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE dw_measurement_targets
		SET state = 'completed', completed_at = $2, updated_at = $2
		WHERE id = $1
	`, targetID, now); err != nil {
		return "", fmt.Errorf("complete target: %w", err)
	}
	_, _ = tx.Exec(ctx, `UPDATE dw_measurement_projects SET status = 'completed', completed_at = $2, updated_at = $2 WHERE id = $1`, proj.ID, now)
	return targetUUID, nil
}

func resolveCompletionDirectionTx(ctx context.Context, tx pgx.Tx, proj measurementProjectRow, targetVal float64) string {
	var seriesDir string
	_ = tx.QueryRow(ctx, `
		SELECT completion_direction FROM dw_measurement_series
		WHERE project_id = $1 ORDER BY id ASC LIMIT 1
	`, proj.ID).Scan(&seriesDir)
	if seriesDir == forecast.DirectionDecrease || proj.Kind == forecast.KindRunwayForecast {
		return forecast.DirectionDecrease
	}
	var firstVal float64
	if err := tx.QueryRow(ctx, `
		SELECT value FROM dw_measurement_observations
		WHERE project_id = $1 ORDER BY observed_at ASC, id ASC LIMIT 1
	`, proj.ID).Scan(&firstVal); err == nil && targetVal < firstVal {
		return forecast.DirectionDecrease
	}
	return forecast.DirectionIncrease
}

// ListMeasurements pages recorded observations oldest first using a stable (observed_at, uuid) cursor.
func (s *Store) ListMeasurements(ctx context.Context, itemID int64, runUUID, after string, limit int) (ItemMeasurementPageDTO, error) {
	proj, err := s.loadMeasurementProject(ctx, itemID)
	if err != nil {
		return ItemMeasurementPageDTO{}, err
	}
	limit = clampLimit(limit)
	selectedRunUUID, runFilter, err := s.resolveRunFilter(ctx, proj, runUUID)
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
		  AND ($2::bigint IS NULL OR o.run_id = $2)
		  AND ($3::timestamptz IS NULL OR (o.observed_at, o.uuid) > ($3::timestamptz, $4::uuid))
		ORDER BY o.observed_at ASC, o.uuid ASC
		LIMIT $5
	`, proj.ID, runFilter, afterTime, afterUUID, limit+1)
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

func (s *Store) resolveRunFilter(ctx context.Context, proj measurementProjectRow, runUUID string) (string, *int64, error) {
	if runUUID == "" {
		return proj.UUID, nil, nil
	}
	if err := validateUUID(runUUID, "run"); err != nil {
		return "", nil, err
	}
	var rid int64
	err := s.pool.QueryRow(ctx, `SELECT id FROM dw_measurement_runs WHERE project_id = $1 AND uuid = $2::uuid`, proj.ID, runUUID).Scan(&rid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, newProblem(404, CodeNotFound, "Not found", "Run not found.")
	}
	if err != nil {
		return "", nil, fmt.Errorf("lookup run: %w", err)
	}
	return runUUID, &rid, nil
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

// CreateRun creates a new run under a measurement project.
func (s *Store) CreateRun(ctx context.Context, itemID int64, req CreateRunRequest, now time.Time) (ItemRunDTO, error) {
	if strings.TrimSpace(req.ProjectCode) == "" {
		return ItemRunDTO{}, newProblem(400, CodeInvalid, "Invalid projectCode", "projectCode is required.")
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
	var createdAt time.Time
	err = s.pool.QueryRow(ctx, `
		INSERT INTO dw_measurement_runs (uuid, item_id, project_id, project_code, name, status, target_date, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, 'active', $6, $7, $7)
		RETURNING uuid::text, name, status, created_at
	`, uuid.NewString(), itemID, proj.ID, req.ProjectCode, name, targetDate, now).Scan(&out.RunUUID, &out.Name, &out.Status, &createdAt)
	if err != nil {
		return ItemRunDTO{}, fmt.Errorf("create run: %w", err)
	}
	out.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
	_ = s.touchItem(ctx, itemID, now)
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
		WHERE project_id = $1 AND ($2 = 0 OR id < $2)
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
	var out ProjectEstimateDTO
	err = s.pool.QueryRow(ctx, `
		INSERT INTO dw_measurement_estimates (uuid, item_id, project_id, estimated_at, low_date, high_date, note, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING uuid::text
	`, uuid.NewString(), itemID, proj.ID, estAt, low, high, req.Note, now).Scan(&out.EstimateUUID)
	if err != nil {
		return ProjectEstimateDTO{}, fmt.Errorf("insert estimate: %w", err)
	}
	out.EstimatedAt = estAt.UTC().Format(time.RFC3339Nano)
	out.LowDate = low.UTC().Format(time.RFC3339Nano)
	out.HighDate = high.UTC().Format(time.RFC3339Nano)
	out.Note = req.Note
	_ = s.touchItem(ctx, itemID, now)
	return out, nil
}

// SetProjectStatus updates a measurement project's lifecycle status (completed/canceled/active).
func (s *Store) SetProjectStatus(ctx context.Context, itemID int64, status string, completedAt *time.Time, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin set status: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE dw_measurement_projects
		SET status = $2, completed_at = $3, updated_at = $4
		WHERE item_id = $1
	`, itemID, status, completedAt, now)
	if err != nil {
		return fmt.Errorf("update project status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not a measurement project.")
	}
	if status == "active" {
		_, _ = tx.Exec(ctx, `UPDATE dw_measurement_targets SET state = 'active', completed_at = NULL, updated_at = $2 WHERE item_id = $1`, itemID, now)
	} else if status == "completed" {
		_, _ = tx.Exec(ctx, `UPDATE dw_measurement_targets SET state = 'completed', completed_at = $2, updated_at = $2 WHERE item_id = $1`, itemID, completedAt)
	}
	if err := touchItemTx(ctx, tx, itemID, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
	series, err := s.loadSeries(ctx, proj.ID)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	target, err := s.loadTarget(ctx, proj.ID)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	obs, err := s.loadForecastObservations(ctx, proj.ID)
	if err != nil {
		return ForecastInput{}, 0, err
	}
	from, err := parseOptionalForecastFrom(req.ForecastFrom)
	if err != nil {
		return ForecastInput{}, 0, err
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
		Method: method, Seed: seed, SampleCount: samples, ForecastFrom: from, Observations: obs, Now: now,
	}
	if len(series) > 0 {
		in.CompletionDirection = series[0].CompletionDirection
	}
	if target != nil {
		in.TargetValue = target.TargetValue
	}
	if proj.DeliveryTargetDate != nil {
		dt := proj.DeliveryTargetDate.UTC()
		in.TargetDate = &dt
	} else if target != nil && target.TargetDate != "" {
		if t, err := parseTimeRFC3339(target.TargetDate); err == nil {
			in.TargetDate = &t
		}
	}
	if in.CompletionDirection != forecast.DirectionDecrease &&
		(proj.Kind == forecast.KindRunwayForecast || (len(obs) > 0 && in.TargetValue < obs[0].Value)) {
		in.CompletionDirection = forecast.DirectionDecrease
	}
	return in, proj.ID, nil
}

func (s *Store) loadForecastObservations(ctx context.Context, projectID int64) ([]ObservationInput, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT observed_at, value FROM (
			SELECT observed_at, value, id
			FROM dw_measurement_observations
			WHERE project_id = $1
			ORDER BY observed_at DESC, id DESC
			LIMIT $2
		) recent
		ORDER BY observed_at ASC, id ASC
	`, projectID, MaxForecastObservations)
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

// SaveForecastRun persists a computed forecast run and returns the stored DTO.
func (s *Store) SaveForecastRun(ctx context.Context, itemID, projectID int64, run ForecastRunDTO, forecastFrom *time.Time, now time.Time) (ForecastRunDTO, error) {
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
	_, err = s.pool.Exec(ctx, `
		INSERT INTO dw_measurement_forecast_runs (
			uuid, item_id, project_id, status, method, seed, sample_count,
			input_count, forecast_from, generated_at, result_json, created_at
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12)
	`, run.ForecastRunUUID, itemID, projectID, run.Status, run.Method, run.Seed, run.SampleCount,
		run.InputCount, forecastFrom, genAt, raw, now)
	if err != nil {
		return ForecastRunDTO{}, fmt.Errorf("insert forecast run: %w", err)
	}
	_ = s.touchItem(ctx, itemID, now)
	return run, nil
}

// GetLatestForecastRun returns the newest stored forecast run for itemID.
func (s *Store) GetLatestForecastRun(ctx context.Context, itemID int64) (ForecastRunDTO, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_measurement_forecast_runs
		WHERE item_id = $1 ORDER BY generated_at DESC, id DESC LIMIT 1
	`, itemID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ForecastRunDTO{}, newProblem(404, CodeForecastMissing, "No forecast yet", "Run a forecast first.")
	}
	if err != nil {
		return ForecastRunDTO{}, fmt.Errorf("get latest forecast: %w", err)
	}
	var out ForecastRunDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return ForecastRunDTO{}, fmt.Errorf("decode forecast run: %w", err)
	}
	return out, nil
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
		return ForecastRunDTO{}, newProblem(404, CodeForecastMissing, "Forecast not found", "No matching forecast run for this item.")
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
	obs, truncated, err := s.loadRecentStoryObservations(ctx, proj.ID)
	if err != nil {
		return ForecastStoryDTO{}, err
	}
	snaps, latestUUID, latestEngine, err := s.loadStorySnapshots(ctx, proj.ID)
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

func (s *Store) loadRecentStoryObservations(ctx context.Context, projectID int64) ([]StoryObservationDTO, bool, error) {
	obsRows, err := s.pool.Query(ctx, `
		SELECT observed_at, value FROM dw_measurement_observations
		WHERE project_id = $1 ORDER BY observed_at DESC, id DESC LIMIT 501
	`, projectID)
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

func (s *Store) loadStorySnapshots(ctx context.Context, projectID int64) ([]StorySnapshotDTO, string, string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT result_json FROM dw_measurement_forecast_runs
		WHERE project_id = $1 ORDER BY generated_at DESC, id DESC LIMIT 50
	`, projectID)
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
