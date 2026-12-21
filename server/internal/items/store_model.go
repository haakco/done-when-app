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

type modelRow struct {
	ID            int64
	UUID          string
	Name          string
	Description   string
	LatestVersion int
	QueuedFailure []byte
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func insertUncertaintyModelTx(ctx context.Context, tx pgx.Tx, itemID int64, req *CreateModelRequest, now time.Time) error {
	if req == nil || req.Name == "" {
		return newProblem(400, CodeInvalid, "Invalid model", "uncertaintyModel.name is required.")
	}
	latestVer := 0
	var modelID int64
	err := tx.QueryRow(ctx, `
		INSERT INTO dw_uncertainty_models (uuid, item_id, name, description, latest_version, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 0, $5, $5)
		RETURNING id
	`, uuid.NewString(), itemID, req.Name, req.Description, now).Scan(&modelID)
	if err != nil {
		return fmt.Errorf("insert uncertainty model: %w", err)
	}
	if len(req.Quantities) > 0 && string(req.Quantities) != "null" {
		if _, err := insertModelVersionTx(ctx, tx, itemID, modelID, 1, req.Note, req.Quantities, nil, now); err != nil {
			return err
		}
		latestVer = 1
		if _, err := tx.Exec(ctx, `UPDATE dw_uncertainty_models SET latest_version = $2 WHERE id = $1`, modelID, latestVer); err != nil {
			return fmt.Errorf("update latest version: %w", err)
		}
	}
	return nil
}

func insertModelVersionTx(
	ctx context.Context, tx pgx.Tx, itemID, modelID int64,
	versionNumber int, note string, quantities json.RawMessage, counterLinks []string, now time.Time,
) (ModelVersionDTO, error) {
	if !json.Valid(quantities) {
		return ModelVersionDTO{}, newProblem(400, CodeInvalid, "Invalid quantities", "quantities must be valid JSON.")
	}
	var versionID int64
	verUUID := uuid.NewString()
	err := tx.QueryRow(ctx, `
		INSERT INTO dw_uncertainty_model_versions (uuid, item_id, model_id, version_number, note, quantities_json, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6::jsonb, $7)
		RETURNING id
	`, verUUID, itemID, modelID, versionNumber, note, quantities, now).Scan(&versionID)
	if err != nil {
		return ModelVersionDTO{}, fmt.Errorf("insert model version: %w", err)
	}
	if err := insertBindingsFromQuantitiesTx(ctx, tx, itemID, modelID, versionID, quantities, counterLinks, now); err != nil {
		return ModelVersionDTO{}, err
	}
	return ModelVersionDTO{
		VersionUUID:   verUUID,
		VersionNumber: versionNumber,
		Note:          note,
		Quantities:    quantities,
		CreatedAt:     now.UTC().Format(time.RFC3339Nano),
	}, nil
}

type rawQuantity struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Input *struct {
		Shape  string              `json:"shape"`
		Source *ModelInputSourceDTO `json:"source"`
	} `json:"input"`
}

func insertBindingsFromQuantitiesTx(
	ctx context.Context, tx pgx.Tx, itemID, modelID, versionID int64,
	quantities json.RawMessage, counterLinks []string, now time.Time,
) error {
	var parsed []rawQuantity
	if err := json.Unmarshal(quantities, &parsed); err != nil {
		return nil
	}
	linkMap := make(map[string]int64)
	for _, tok := range counterLinks {
		var lid int64
		var projUUID string
		err := tx.QueryRow(ctx, `
			SELECT l.id, mp.uuid::text
			FROM dw_item_links l
			JOIN dw_measurement_projects mp ON mp.item_id = l.item_id
			WHERE l.token_hash = $1
		`, HashToken(tok)).Scan(&lid, &projUUID)
		if err == nil {
			linkMap[projUUID] = lid
		}
	}
	for _, q := range parsed {
		if q.Kind != "input" || q.Input == nil || q.Input.Shape != "bound" || q.Input.Source == nil {
			continue
		}
		var sourceLinkID *int64
		if lid, ok := linkMap[q.Input.Source.ProjectUUID]; ok {
			sourceLinkID = &lid
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO dw_uncertainty_model_input_bindings (
				uuid, item_id, model_id, version_id, quantity_name, source_kind,
				source_project_uuid, source_field, source_link_id, created_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7::uuid, $8, $9, $10)
			ON CONFLICT (version_id, quantity_name) DO NOTHING
		`, uuid.NewString(), itemID, modelID, versionID, q.Name, q.Input.Source.Kind, q.Input.Source.ProjectUUID, q.Input.Source.Field, sourceLinkID, now)
		if err != nil {
			return fmt.Errorf("insert model input binding: %w", err)
		}
	}
	return nil
}

func (s *Store) loadModelRow(ctx context.Context, itemID int64) (modelRow, error) {
	var m modelRow
	err := s.pool.QueryRow(ctx, `
		SELECT id, uuid::text, name, description, latest_version, queued_failure_json, created_at, updated_at
		FROM dw_uncertainty_models WHERE item_id = $1
	`, itemID).Scan(&m.ID, &m.UUID, &m.Name, &m.Description, &m.LatestVersion, &m.QueuedFailure, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return modelRow{}, newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not an uncertainty model.")
	}
	if err != nil {
		return modelRow{}, fmt.Errorf("load uncertainty model: %w", err)
	}
	return m, nil
}

func (s *Store) readModelView(ctx context.Context, itemID int64) (*UncertaintyModelDTO, *ModelPreviewDTO, error) {
	m, err := s.loadModelRow(ctx, itemID)
	if err != nil {
		return nil, nil, err
	}
	dto := &UncertaintyModelDTO{
		ModelUUID:     m.UUID,
		Name:          m.Name,
		Description:   m.Description,
		LatestVersion: m.LatestVersion,
		CreatedAt:     m.CreatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt:     m.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
	if len(m.QueuedFailure) > 0 {
		var qf QueuedRunFailureDTO
		if json.Unmarshal(m.QueuedFailure, &qf) == nil {
			dto.QueuedRunFailure = &qf
		}
	}
	if m.LatestVersion > 0 {
		ver, err := s.loadModelVersion(ctx, m.ID, m.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		dto.Version = &ver
	}
	preview := s.loadModelPreview(ctx, m.ID)
	return dto, preview, nil
}

func (s *Store) loadModelVersion(ctx context.Context, modelID int64, versionNumber int) (ModelVersionDTO, error) {
	var v ModelVersionDTO
	var createdAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT uuid::text, version_number, note, quantities_json, created_at
		FROM dw_uncertainty_model_versions
		WHERE model_id = $1 AND version_number = $2
	`, modelID, versionNumber).Scan(&v.VersionUUID, &v.VersionNumber, &v.Note, &v.Quantities, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelVersionDTO{}, newProblem(404, CodeNotFound, "Version not found", "No matching model version.")
	}
	if err != nil {
		return ModelVersionDTO{}, fmt.Errorf("load model version: %w", err)
	}
	v.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
	return v, nil
}

func (s *Store) loadModelPreview(ctx context.Context, modelID int64) *ModelPreviewDTO {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_uncertainty_model_runs
		WHERE model_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1
	`, modelID).Scan(&raw)
	if err != nil {
		return nil
	}
	var run ModelRunDTO
	if json.Unmarshal(raw, &run) != nil || len(run.Quantities) == 0 {
		return nil
	}
	var results []struct {
		Name    string `json:"name"`
		Summary *struct {
			Percentiles struct {
				P5  float64 `json:"p5"`
				P50 float64 `json:"p50"`
				P95 float64 `json:"p95"`
			} `json:"percentiles"`
		} `json:"summary"`
	}
	if json.Unmarshal(run.Quantities, &results) != nil {
		return nil
	}
	for i := len(results) - 1; i >= 0; i-- {
		if results[i].Summary != nil {
			return &ModelPreviewDTO{
				Quantity: results[i].Name,
				P5:       results[i].Summary.Percentiles.P5,
				P50:      results[i].Summary.Percentiles.P50,
				P95:      results[i].Summary.Percentiles.P95,
			}
		}
	}
	return nil
}

// AddModelVersion appends a new immutable version to an uncertainty model.
func (s *Store) AddModelVersion(ctx context.Context, itemID int64, req ModelVersionCreateRequest, now time.Time) (ModelVersionDTO, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ModelVersionDTO{}, fmt.Errorf("begin add model version: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var modelID int64
	var latestVer int
	err = tx.QueryRow(ctx, `SELECT id, latest_version FROM dw_uncertainty_models WHERE item_id = $1 FOR UPDATE`, itemID).Scan(&modelID, &latestVer)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelVersionDTO{}, newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not an uncertainty model.")
	}
	if err != nil {
		return ModelVersionDTO{}, fmt.Errorf("lock model: %w", err)
	}
	nextVer := latestVer + 1
	ver, err := insertModelVersionTx(ctx, tx, itemID, modelID, nextVer, req.Note, req.Quantities, req.CounterLinks, now)
	if err != nil {
		return ModelVersionDTO{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE dw_uncertainty_models SET latest_version = $2, updated_at = $3 WHERE id = $1`, modelID, nextVer, now)
	if err != nil {
		return ModelVersionDTO{}, fmt.Errorf("bump model version: %w", err)
	}
	if err := touchItemTx(ctx, tx, itemID, now); err != nil {
		return ModelVersionDTO{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ModelVersionDTO{}, fmt.Errorf("commit model version: %w", err)
	}
	return ver, nil
}

// LoadModelCalcInput loads the model version and bound inputs for ModelCalculator.
func (s *Store) LoadModelCalcInput(ctx context.Context, itemID int64, versionNum int, seed int64, sampleCount int, overrides []ModelInputOverrideDTO, outputs []string, sensitivityOutput string, decision *ModelDecisionDTO, now time.Time) (ModelCalcInput, int64, error) {
	m, err := s.loadModelRow(ctx, itemID)
	if err != nil {
		return ModelCalcInput{}, 0, err
	}
	if versionNum <= 0 {
		versionNum = m.LatestVersion
	}
	if versionNum <= 0 {
		return ModelCalcInput{}, 0, newProblem(422, CodeModelRunInvalid, "No model version", "Save a model version before running.")
	}
	ver, err := s.loadModelVersion(ctx, m.ID, versionNum)
	if err != nil {
		return ModelCalcInput{}, 0, err
	}
	if sampleCount <= 0 {
		sampleCount = 2000
	}
	if sampleCount > 10000 {
		sampleCount = 10000
	}
	return ModelCalcInput{
		ModelUUID:         m.UUID,
		VersionNumber:     ver.VersionNumber,
		Seed:              seed,
		SampleCount:       sampleCount,
		Quantities:        ver.Quantities,
		Overrides:         overrides,
		Outputs:           outputs,
		SensitivityOutput: sensitivityOutput,
		Decision:          decision,
		Now:               now,
	}, m.ID, nil
}

// SaveModelRun persists a computed uncertainty model run.
func (s *Store) SaveModelRun(ctx context.Context, itemID, modelID int64, run ModelRunDTO, now time.Time) (ModelRunDTO, error) {
	if run.RunUUID == "" {
		run.RunUUID = uuid.NewString()
	}
	if run.Trigger == "" {
		run.Trigger = "request"
	}
	if run.CreatedAt == "" {
		run.CreatedAt = now.UTC().Format(time.RFC3339Nano)
	}
	if run.BoundInputs == nil {
		run.BoundInputs = []BoundInputDTO{}
	}
	raw, err := json.Marshal(run)
	if err != nil {
		return ModelRunDTO{}, fmt.Errorf("marshal model run: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO dw_uncertainty_model_runs (
			uuid, item_id, model_id, version_number, trigger, source_forecast_run_uuid,
			seed, sample_count, result_json, created_at
		) VALUES ($1::uuid, $2, $3, $4, $5, NULLIF($6, '')::uuid, $7, $8, $9::jsonb, $10)
	`, run.RunUUID, itemID, modelID, run.VersionNumber, run.Trigger, run.SourceForecastRunUUID,
		run.Seed, run.SampleCount, raw, now)
	if err != nil {
		return ModelRunDTO{}, fmt.Errorf("insert model run: %w", err)
	}
	_ = s.touchItem(ctx, itemID, now)
	return run, nil
}

// GetLatestModelRun returns the newest model run for itemID.
func (s *Store) GetLatestModelRun(ctx context.Context, itemID int64) (ModelRunDTO, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_uncertainty_model_runs
		WHERE item_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1
	`, itemID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelRunDTO{}, newProblem(404, CodeModelRunMissing, "No model run yet", "Run the model first.")
	}
	if err != nil {
		return ModelRunDTO{}, fmt.Errorf("get latest model run: %w", err)
	}
	var out ModelRunDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return ModelRunDTO{}, fmt.Errorf("decode model run: %w", err)
	}
	return out, nil
}

// GetModelRunByUUID returns a specific model run belonging to itemID.
func (s *Store) GetModelRunByUUID(ctx context.Context, itemID int64, runUUID string) (ModelRunDTO, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_uncertainty_model_runs
		WHERE item_id = $1 AND uuid = $2::uuid
	`, itemID, runUUID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelRunDTO{}, newProblem(404, CodeModelRunMissing, "Model run not found", "No matching model run for this item.")
	}
	if err != nil {
		return ModelRunDTO{}, fmt.Errorf("get model run: %w", err)
	}
	var out ModelRunDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return ModelRunDTO{}, fmt.Errorf("decode model run: %w", err)
	}
	return out, nil
}
