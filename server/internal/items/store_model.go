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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/haakco/done-when-app/server/internal/modelcalc"
)

// dataExceptionClass starts the PostgreSQL error codes for values it refuses, such as NUL text inside JSON.
const dataExceptionClass = "22"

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

func validateModelQuantitiesJSON(quantities json.RawMessage) ([]modelcalc.Quantity, error) {
	if len(quantities) == 0 || !json.Valid(quantities) {
		return nil, newProblem(400, CodeInvalid, "Invalid quantities", "quantities must be valid JSON.")
	}
	var parsed []modelcalc.Quantity
	if err := json.Unmarshal(quantities, &parsed); err != nil {
		return nil, newProblem(400, CodeInvalid, "Invalid quantities", err.Error())
	}
	if err := modelcalc.ValidateQuantities(parsed); err != nil {
		return nil, translateModelCalcErr(err)
	}
	return parsed, nil
}

func insertUncertaintyModelTx(ctx context.Context, tx pgx.Tx, itemID int64, req *CreateModelRequest, now time.Time) error {
	if req == nil || strings.TrimSpace(req.Name) == "" {
		return newProblem(400, CodeInvalid, "Invalid model", "uncertaintyModel.name is required.")
	}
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
		links := modelLinkSource{inheritFrom: req.copyLinksFrom}
		if _, err := insertModelVersionTx(ctx, tx, itemID, modelID, 1, req.Note, req.Quantities, links, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE dw_uncertainty_models SET latest_version = 1 WHERE id = $1`, modelID); err != nil {
			return fmt.Errorf("update latest version: %w", err)
		}
	}
	return nil
}

func insertModelVersionTx(
	ctx context.Context, tx pgx.Tx, itemID, modelID int64,
	versionNumber int, note string, quantities json.RawMessage, links modelLinkSource, now time.Time,
) (ModelVersionDTO, error) {
	if err := validateTexts(textField{"note", note, maxTextBytes}); err != nil {
		return ModelVersionDTO{}, err
	}
	parsed, err := validateModelQuantitiesJSON(quantities)
	if err != nil {
		return ModelVersionDTO{}, err
	}
	var versionID int64
	verUUID := uuid.NewString()
	err = tx.QueryRow(ctx, `
		INSERT INTO dw_uncertainty_model_versions (uuid, item_id, model_id, version_number, note, quantities_json, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6::jsonb, $7)
		RETURNING id
	`, verUUID, itemID, modelID, versionNumber, note, quantities, now).Scan(&versionID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, dataExceptionClass) {
		return ModelVersionDTO{}, newProblem(400, CodeInvalid, "Invalid quantities", "quantities contain text or numbers that cannot be stored.")
	}
	if err != nil {
		return ModelVersionDTO{}, fmt.Errorf("insert model version: %w", err)
	}
	if err := insertBindingsFromQuantitiesTx(ctx, tx, itemID, modelID, versionID, parsed, links, now); err != nil {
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

// modelLinkSource says where a new version takes the links of its bound quantities from.
type modelLinkSource struct {
	inheritFrom int64          // version whose links are kept for sources that are still bound; 0 for none
	tokens      []string       // links given with this version, which win over inherited ones
	access      *AccessContext // nil while the caller creates the model, which makes them its owner
}

// modelSourceGrant records why a model may read a bound source: through a link, or because the model's owner owned
// the source and bound it. Neither is set once the link is revoked.
type modelSourceGrant struct {
	LinkID       *int64
	BoundByOwner bool
}

func insertBindingsFromQuantitiesTx(
	ctx context.Context, tx pgx.Tx, itemID, modelID, versionID int64,
	parsed []modelcalc.Quantity, links modelLinkSource, now time.Time,
) error {
	inherited, err := loadSourceLinksTx(ctx, tx, links.inheritFrom)
	if err != nil {
		return err
	}
	given, err := resolveSourceTokensTx(ctx, tx, links.tokens, now)
	if err != nil {
		return err
	}
	savedByOwner := links.access == nil || links.access.callerOwnsItem()
	for _, q := range parsed {
		if q.Kind != modelcalc.KindInput || q.Input == nil || q.Input.Shape != modelcalc.ShapeBound || q.Input.Source == nil {
			continue
		}
		source := strings.ToLower(q.Input.Source.ProjectUUID)
		grant, known := inherited[source]
		if given[source] != 0 {
			id := given[source]
			grant, known = modelSourceGrant{LinkID: &id}, true
		}
		if !known && links.access != nil {
			if err := refuseOwnersOtherItemTx(ctx, tx, *links.access, source); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO dw_uncertainty_model_input_bindings (
				uuid, item_id, model_id, version_id, quantity_name, source_kind,
				source_project_uuid, source_field, source_link_id, created_at, bound_by_owner
			) VALUES ($1, $2, $3, $4, $5, $6, $7::uuid, $8, $9, $10,
				$9::bigint IS NULL AND ($11 OR ($12 AND EXISTS (
					SELECT 1 FROM dw_items model
					JOIN dw_items i ON i.owner_principal_id = model.owner_principal_id
					LEFT JOIN dw_measurement_projects mp ON mp.item_id = i.id
					LEFT JOIN dw_uncertainty_models um ON um.item_id = i.id
					WHERE model.id = $2 AND $7::uuid IN (i.uuid, mp.uuid, um.uuid)
				))))
			ON CONFLICT (version_id, quantity_name) DO NOTHING
		`, uuid.NewString(), itemID, modelID, versionID, q.Name, string(q.Input.Source.Kind), source, string(q.Input.Source.Field), grant.LinkID, now,
			grant.BoundByOwner && links.access != nil, savedByOwner)
		if err != nil {
			return fmt.Errorf("insert model input binding: %w", err)
		}
	}
	return nil
}

// loadSourceLinksTx returns the grant of every source bound in versionID, preferring a link when it has several.
func loadSourceLinksTx(ctx context.Context, tx pgx.Tx, versionID int64) (map[string]modelSourceGrant, error) {
	rows, err := tx.Query(ctx, `
		SELECT source_project_uuid::text, source_link_id, bound_by_owner
		FROM dw_uncertainty_model_input_bindings
		WHERE version_id = $1
		ORDER BY source_link_id NULLS FIRST, bound_by_owner
	`, versionID)
	if err != nil {
		return nil, fmt.Errorf("load previous model links: %w", err)
	}
	defer rows.Close()
	out := make(map[string]modelSourceGrant)
	for rows.Next() {
		var source string
		var grant modelSourceGrant
		if err := rows.Scan(&source, &grant.LinkID, &grant.BoundByOwner); err != nil {
			return nil, fmt.Errorf("scan previous model link: %w", err)
		}
		out[source] = grant
	}
	return out, rows.Err()
}

// resolveSourceTokensTx maps every UUID that a bound source may use for a linked item to the link's id.
func resolveSourceTokensTx(ctx context.Context, tx pgx.Tx, tokens []string, now time.Time) (map[string]int64, error) {
	out := make(map[string]int64)
	if len(tokens) == 0 {
		return out, nil
	}
	hashes := make([]string, 0, len(tokens))
	for _, token := range tokens {
		hashes = append(hashes, HashToken(strings.TrimSpace(token)))
	}
	rows, err := tx.Query(ctx, `
		SELECT l.id, i.uuid::text, COALESCE(mp.uuid::text, ''), COALESCE(um.uuid::text, '')
		FROM dw_item_links l
		JOIN dw_items i ON i.id = l.item_id
		LEFT JOIN dw_measurement_projects mp ON mp.item_id = i.id
		LEFT JOIN dw_uncertainty_models um ON um.item_id = i.id
		WHERE l.token_hash = ANY($1) AND (i.expires_at IS NULL OR i.expires_at > $2)
	`, hashes, now)
	if err != nil {
		return nil, fmt.Errorf("resolve model links: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var linkID int64
		var itemUUID, projectUUID, modelUUID string
		if err := rows.Scan(&linkID, &itemUUID, &projectUUID, &modelUUID); err != nil {
			return nil, fmt.Errorf("scan model link: %w", err)
		}
		for _, id := range []string{itemUUID, projectUUID, modelUUID} {
			out[id] = linkID
		}
	}
	return out, rows.Err()
}

// refuseOwnersOtherItemTx stops the holder of a model's link from binding other items of the model's owner,
// which runs of the model could then read.
func refuseOwnersOtherItemTx(ctx context.Context, tx pgx.Tx, access AccessContext, source string) error {
	if access.OwnerUserID == nil || access.callerOwnsItem() {
		return nil
	}
	var owned bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM dw_items i
			LEFT JOIN dw_measurement_projects mp ON mp.item_id = i.id
			LEFT JOIN dw_uncertainty_models um ON um.item_id = i.id
			WHERE i.owner_principal_id = $1 AND $2::uuid IN (i.uuid, mp.uuid, um.uuid)
		)
	`, *access.OwnerUserID, source).Scan(&owned)
	if err != nil {
		return fmt.Errorf("check bound source owner: %w", err)
	}
	if owned {
		return newProblem(403, CodeLinkRefused, "Access refused", "Give a link to the item that this new input reads.")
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
		ver, _, err := s.loadModelVersionWithID(ctx, m.ID, m.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		dto.Version = &ver
	}
	preview := s.loadModelPreview(ctx, m.ID)
	return dto, preview, nil
}

func (s *Store) loadModelVersion(ctx context.Context, modelID int64, versionNumber int) (ModelVersionDTO, error) {
	ver, _, err := s.loadModelVersionWithID(ctx, modelID, versionNumber)
	return ver, err
}

func (s *Store) loadModelVersionWithID(ctx context.Context, modelID int64, versionNumber int) (ModelVersionDTO, int64, error) {
	var v ModelVersionDTO
	var versionID int64
	var createdAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT id, uuid::text, version_number, note, quantities_json, created_at
		FROM dw_uncertainty_model_versions
		WHERE model_id = $1 AND version_number = $2
	`, modelID, versionNumber).Scan(&versionID, &v.VersionUUID, &v.VersionNumber, &v.Note, &v.Quantities, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelVersionDTO{}, 0, newProblem(404, CodeNotFound, "Version not found", "No matching model version.")
	}
	if err != nil {
		return ModelVersionDTO{}, 0, fmt.Errorf("load model version: %w", err)
	}
	v.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
	return v, versionID, nil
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

// AddModelVersion appends a new immutable version to an uncertainty model. Links of the previous version are kept
// for sources that are still bound, unless the request gives an explicitly empty counterLinks list.
func (s *Store) AddModelVersion(ctx context.Context, access AccessContext, req ModelVersionCreateRequest, now time.Time) (ModelVersionDTO, error) {
	if _, err := validateModelQuantitiesJSON(req.Quantities); err != nil {
		return ModelVersionDTO{}, err
	}
	if len(req.CounterLinks) > modelcalc.MaxQuantities {
		return ModelVersionDTO{}, newProblem(400, CodeInvalid, "Too many links", fmt.Sprintf("counterLinks takes at most %d links.", modelcalc.MaxQuantities))
	}
	var ver ModelVersionDTO
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, access.ItemID); err != nil {
			return err
		}
		var modelID, latestID int64
		var latestVer int
		err := tx.QueryRow(ctx, `
			SELECT m.id, m.latest_version, COALESCE(v.id, 0)
			FROM dw_uncertainty_models m
			LEFT JOIN dw_uncertainty_model_versions v ON v.model_id = m.id AND v.version_number = m.latest_version
			WHERE m.item_id = $1
		`, access.ItemID).Scan(&modelID, &latestVer, &latestID)
		if errors.Is(err, pgx.ErrNoRows) {
			return newProblem(400, CodeWrongKind, "Wrong item kind", "This item is not an uncertainty model.")
		}
		if err != nil {
			return fmt.Errorf("load model for new version: %w", err)
		}
		if req.ExpectedVersion != nil && *req.ExpectedVersion != latestVer {
			return newProblem(409, CodeConflict, "Model changed", "Someone saved a newer version. Reload the model and try again.")
		}
		links := modelLinkSource{tokens: req.CounterLinks, access: &access}
		if req.CounterLinks == nil || len(req.CounterLinks) > 0 {
			links.inheritFrom = latestID
		}
		ver, err = insertModelVersionTx(ctx, tx, access.ItemID, modelID, latestVer+1, req.Note, req.Quantities, links, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE dw_uncertainty_models SET latest_version = $2, updated_at = $3 WHERE id = $1`, modelID, latestVer+1, now); err != nil {
			return fmt.Errorf("bump model version: %w", err)
		}
		return touchItemTx(ctx, tx, access.ItemID, now)
	})
	return ver, err
}

// LoadModelCalcInput loads the model version and resolves live bound inputs for ModelCalculator.
func (s *Store) LoadModelCalcInput(
	ctx context.Context,
	access AccessContext,
	versionNum int,
	seed int64,
	sampleCount int,
	overrides []ModelInputOverrideDTO,
	outputs []string,
	sensitivityOutput string,
	decision *ModelDecisionDTO,
	now time.Time,
) (ModelCalcInput, int64, error) {
	if sampleCount == 0 {
		sampleCount = modelcalc.DefaultSampleCount
	}
	if sampleCount < modelcalc.MinSampleCount || sampleCount > modelcalc.MaxSampleCount {
		return ModelCalcInput{}, 0, newProblem(400, CodeInvalid, "Invalid sampleCount",
			fmt.Sprintf("sampleCount must be between %d and %d.", modelcalc.MinSampleCount, modelcalc.MaxSampleCount))
	}
	m, err := s.loadModelRow(ctx, access.ItemID)
	if err != nil {
		return ModelCalcInput{}, 0, err
	}
	if versionNum <= 0 {
		versionNum = m.LatestVersion
	}
	if versionNum <= 0 {
		return ModelCalcInput{}, 0, newProblem(422, CodeModelRunInvalid, "No model version", "Save a model version before running.")
	}
	ver, versionID, err := s.loadModelVersionWithID(ctx, m.ID, versionNum)
	if err != nil {
		return ModelCalcInput{}, 0, err
	}
	boundValues, err := s.resolveModelBoundInputs(ctx, access, access.ItemID, versionID, ver.Quantities, overrides, now)
	if err != nil {
		return ModelCalcInput{}, 0, err
	}
	return ModelCalcInput{
		ModelUUID:         m.UUID,
		VersionNumber:     ver.VersionNumber,
		Seed:              seed,
		SampleCount:       sampleCount,
		Quantities:        ver.Quantities,
		BoundValues:       boundValues,
		Overrides:         overrides,
		Outputs:           outputs,
		SensitivityOutput: sensitivityOutput,
		Decision:          decision,
		Now:               now,
	}, m.ID, nil
}

func (s *Store) resolveModelBoundInputs(
	ctx context.Context,
	access AccessContext,
	modelItemID, versionID int64,
	quantitiesRaw json.RawMessage,
	overrides []ModelInputOverrideDTO,
	now time.Time,
) ([]BoundInputDTO, error) {
	quantities, err := validateModelQuantitiesJSON(quantitiesRaw)
	if err != nil {
		return nil, err
	}
	overriddenNonBound, err := collectOverriddenNonBound(overrides)
	if err != nil {
		return nil, err
	}
	grants, err := s.loadVersionBindingGrants(ctx, versionID)
	if err != nil {
		return nil, err
	}
	cycleState := map[int64]uint8{modelItemID: 1}
	bound := make([]BoundInputDTO, 0)
	for _, q := range quantities {
		if q.Kind != modelcalc.KindInput || q.Input == nil || q.Input.Shape != modelcalc.ShapeBound || q.Input.Source == nil {
			continue
		}
		if overriddenNonBound[q.Name] {
			continue
		}
		resolved, err := s.resolveSingleBoundInput(ctx, access, modelItemID, q.Name, *q.Input.Source, grants[q.Name], cycleState, now)
		if err != nil {
			return nil, err
		}
		bound = append(bound, resolved)
	}
	return bound, nil
}

// quantitiesToRelink names the bound quantities of versionID that a copy owned by dstOwner cannot read,
// because they have no live link and dstOwner does not own the source.
func (s *Store) quantitiesToRelink(ctx context.Context, versionID int64, dstOwner *AccountIdentity, now time.Time) ([]string, error) {
	var principalID string
	if dstOwner != nil {
		principalID = dstOwner.PrincipalID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT b.quantity_name
		FROM dw_uncertainty_model_input_bindings b
		WHERE b.version_id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM dw_item_links l JOIN dw_items i ON i.id = l.item_id
			WHERE l.id = b.source_link_id AND (i.expires_at IS NULL OR i.expires_at > $2)
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM dw_items i
			LEFT JOIN dw_measurement_projects mp ON mp.item_id = i.id
			LEFT JOIN dw_uncertainty_models um ON um.item_id = i.id
			WHERE (i.expires_at IS NULL OR i.expires_at > $2) AND $3 <> '' AND i.owner_principal_id = $3
			  AND b.source_project_uuid IN (i.uuid, mp.uuid, um.uuid)
		  )
		ORDER BY b.id ASC
	`, versionID, now, principalID)
	if err != nil {
		return nil, fmt.Errorf("load model bindings to relink: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("scan model bindings to relink: %w", err)
	}
	return names, nil
}

func collectOverriddenNonBound(overrides []ModelInputOverrideDTO) (map[string]bool, error) {
	out := make(map[string]bool, len(overrides))
	for _, o := range overrides {
		var in modelcalc.QuantityInput
		if err := json.Unmarshal(o.Input, &in); err != nil {
			return nil, newProblem(400, CodeInvalid, "Invalid override", fmt.Sprintf("override for %q must be valid input JSON.", o.Name))
		}
		if in.Shape != modelcalc.ShapeBound {
			out[o.Name] = true
		}
	}
	return out, nil
}

// storedSourceGrant is a grant with the item that its link opens today.
type storedSourceGrant struct {
	modelSourceGrant
	linkItemID *int64
}

// opens reports whether the caller may read target through the model. Holding the model's link never borrows the
// model owner's access, unless the owner bound the source by owning it.
func (g storedSourceGrant) opens(access AccessContext, target ItemRecord) bool {
	if accountOwns(access.Account, target) {
		return true
	}
	if g.LinkID != nil {
		return g.linkItemID != nil && *g.linkItemID == target.ID
	}
	return g.BoundByOwner && ownedBy(&target, access.OwnerUserID)
}

func (s *Store) loadVersionBindingGrants(ctx context.Context, versionID int64) (map[string]storedSourceGrant, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT b.quantity_name, b.source_link_id, b.bound_by_owner, l.item_id
		FROM dw_uncertainty_model_input_bindings b
		LEFT JOIN dw_item_links l ON l.id = b.source_link_id
		WHERE b.version_id = $1
	`, versionID)
	if err != nil {
		return nil, fmt.Errorf("load model binding links: %w", err)
	}
	defer rows.Close()
	out := make(map[string]storedSourceGrant)
	for rows.Next() {
		var name string
		var grant storedSourceGrant
		if err := rows.Scan(&name, &grant.LinkID, &grant.BoundByOwner, &grant.linkItemID); err != nil {
			return nil, fmt.Errorf("scan model binding link: %w", err)
		}
		out[name] = grant
	}
	return out, rows.Err()
}

func (s *Store) resolveSingleBoundInput(
	ctx context.Context,
	access AccessContext,
	modelItemID int64,
	quantityName string,
	src modelcalc.InputSource,
	grant storedSourceGrant,
	cycleState map[int64]uint8,
	now time.Time,
) (BoundInputDTO, error) {
	if err := validateUUID(src.ProjectUUID, "source.projectUuid"); err != nil {
		return BoundInputDTO{}, err
	}
	target, err := s.lookupBoundTargetItem(ctx, src.ProjectUUID, now)
	if err != nil {
		return BoundInputDTO{}, err
	}
	if !grant.opens(access, target) {
		return BoundInputDTO{}, newProblem(403, CodeLinkRefused, "Input link refused", fmt.Sprintf(
			"Input %q can no longer read its linked item, because its link was revoked or never given. Save the model with a new link to that item.", quantityName))
	}
	dtoSrc := ModelInputSourceDTO{
		Kind:        string(src.Kind),
		ProjectUUID: src.ProjectUUID,
		Field:       string(src.Field),
	}
	switch src.Kind {
	case modelcalc.SourceCounterForecast:
		return s.resolveCounterForecastBound(ctx, quantityName, dtoSrc, src.Field, target, now)
	case modelcalc.SourceModelOutput:
		if err := s.detectLinkedModelCycle(ctx, modelItemID, target.ID, cycleState, now); err != nil {
			return BoundInputDTO{}, err
		}
		return s.resolveModelOutputBound(ctx, quantityName, dtoSrc, string(src.Field), target)
	default:
		return BoundInputDTO{}, newProblem(400, CodeInvalid, "Unsupported source kind", fmt.Sprintf("unsupported bound source kind %q.", src.Kind))
	}
}

func (s *Store) lookupBoundTargetItem(ctx context.Context, targetUUID string, now time.Time) (ItemRecord, error) {
	var rec ItemRecord
	err := s.pool.QueryRow(ctx, `
		SELECT i.id, i.uuid::text, i.kind, i.owner_principal_id, i.name, i.revision,
		       i.idle_expiry_seconds, i.created_at, i.updated_at, i.expires_at
		FROM dw_items i
		LEFT JOIN dw_measurement_projects mp ON mp.item_id = i.id
		LEFT JOIN dw_uncertainty_models um ON um.item_id = i.id
		WHERE (i.expires_at IS NULL OR i.expires_at > $2)
		  AND (i.uuid = $1::uuid OR mp.uuid = $1::uuid OR um.uuid = $1::uuid)
		LIMIT 1
	`, targetUUID, now).Scan(
		&rec.ID, &rec.UUID, &rec.Kind, &rec.OwnerPrincipalID, &rec.Name,
		&rec.Revision, &rec.IdleExpirySeconds, &rec.CreatedAt, &rec.UpdatedAt, &rec.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ItemRecord{}, newProblem(404, CodeNotFound, "Bound source not found", "Linked item for bound input does not exist or has expired.")
	}
	if err != nil {
		return ItemRecord{}, fmt.Errorf("lookup bound target item: %w", err)
	}
	return rec, nil
}

// detectLinkedModelCycle uses 3-color DFS (0=unvisited, 1=visiting/in-stack, 2=visited/acyclic)
// so diamond DAGs (shared dependencies or multiple outputs from the same model) succeed.
func (s *Store) detectLinkedModelCycle(ctx context.Context, rootItemID, currentItemID int64, state map[int64]uint8, now time.Time) error {
	if currentItemID == rootItemID || state[currentItemID] == 1 {
		return newProblem(400, CodeInvalid, "Cyclic linked model", "Linked model inputs contain a cycle.")
	}
	if state[currentItemID] == 2 {
		return nil
	}
	state[currentItemID] = 1
	rows, err := s.pool.Query(ctx, `
		SELECT b.source_project_uuid::text
		FROM dw_uncertainty_models um
		JOIN dw_uncertainty_model_versions v ON v.model_id = um.id AND v.version_number = um.latest_version
		JOIN dw_uncertainty_model_input_bindings b ON b.version_id = v.id
		WHERE um.item_id = $1 AND b.source_kind = $2
	`, currentItemID, string(modelcalc.SourceModelOutput))
	if err != nil {
		return fmt.Errorf("check model binding cycle: %w", err)
	}
	var nextUUIDs []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return err
		}
		nextUUIDs = append(nextUUIDs, u)
	}
	rows.Close()
	for _, u := range nextUUIDs {
		next, err := s.lookupBoundTargetItem(ctx, u, now)
		if err != nil {
			continue
		}
		if err := s.detectLinkedModelCycle(ctx, rootItemID, next.ID, state, now); err != nil {
			return err
		}
	}
	state[currentItemID] = 2
	return nil
}

func (s *Store) resolveCounterForecastBound(
	ctx context.Context, quantityName string, src ModelInputSourceDTO, field modelcalc.ForecastField, target ItemRecord, now time.Time,
) (BoundInputDTO, error) {
	if target.Kind != KindMeasurementProject {
		return BoundInputDTO{}, newProblem(400, CodeWrongKind, "Broken bound link", "counter_forecast source must reference a measurement project.")
	}
	run, found, err := s.GetLatestForecastRun(ctx, target.ID)
	if err != nil {
		return BoundInputDTO{}, err
	}
	if !found {
		return BoundInputDTO{}, newProblem(404, CodeNotFound, "No forecast yet", "The linked counter has no forecast yet. Run its forecast first.")
	}
	val, err := extractCounterForecastField(run, field, now)
	if err != nil {
		return BoundInputDTO{}, err
	}
	return BoundInputDTO{
		Quantity:            quantityName,
		Source:              src,
		State:               "resolved",
		Value:               &val,
		ForecastRunUUID:     run.ForecastRunUUID,
		ForecastGeneratedAt: run.GeneratedAt,
	}, nil
}

func extractCounterForecastField(run ForecastRunDTO, field modelcalc.ForecastField, now time.Time) (float64, error) {
	switch field {
	case modelcalc.FieldCompletionDays:
		if run.Status == "completed" {
			return 0, nil
		}
		p50Raw := run.Percentiles["p50"]
		if p50Raw == "" {
			return 0, newProblem(400, CodeModelRunInvalid, "Unavailable bound input", "Linked counter forecast has no p50 completion date yet.")
		}
		p50, err := parseTimeRFC3339(p50Raw)
		if err != nil {
			return 0, newProblem(400, CodeModelRunInvalid, "Invalid forecast percentile", err.Error())
		}
		anchor := now.UTC()
		if genAt, err := parseTimeRFC3339(run.GeneratedAt); err == nil {
			anchor = genAt
		}
		days := max(0.0, p50.Sub(anchor).Hours()/24)
		return days, nil
	case modelcalc.FieldDeadlineProbability:
		var counter ForecastCounterDTO
		if len(run.Counter) == 0 || json.Unmarshal(run.Counter, &counter) != nil || counter.DeadlineProbability == nil {
			return 0, newProblem(400, CodeModelRunInvalid, "Unavailable bound input", "Linked counter forecast has no deadlineProbability.")
		}
		v := *counter.DeadlineProbability
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, newProblem(400, CodeModelRunInvalid, "Invalid bound input", "deadlineProbability is not finite.")
		}
		return v, nil
	case modelcalc.FieldRatePerDay:
		var counter ForecastCounterDTO
		if len(run.Counter) == 0 || json.Unmarshal(run.Counter, &counter) != nil {
			return 0, newProblem(400, CodeModelRunInvalid, "Unavailable bound input", "Linked counter forecast has no rate_per_day.")
		}
		v := counter.Rate.PerDay
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, newProblem(400, CodeModelRunInvalid, "Invalid bound input", "rate_per_day is not finite.")
		}
		return v, nil
	default:
		return 0, newProblem(400, CodeInvalid, "Unsupported source field", fmt.Sprintf("unsupported counter_forecast field %q.", field))
	}
}

func (s *Store) resolveModelOutputBound(
	ctx context.Context, quantityName string, src ModelInputSourceDTO, outputName string, target ItemRecord,
) (BoundInputDTO, error) {
	if target.Kind != KindUncertaintyModel {
		return BoundInputDTO{}, newProblem(400, CodeWrongKind, "Broken bound link", "model_output source must reference an uncertainty model.")
	}
	run, found, err := s.GetLatestModelRun(ctx, target.ID)
	if err != nil {
		return BoundInputDTO{}, err
	}
	if !found {
		return BoundInputDTO{}, newProblem(404, CodeNotFound, "No model run yet", "The linked model has not run yet. Run it first.")
	}
	val, ok := extractModelOutputP50(run.Quantities, outputName)
	if !ok {
		return BoundInputDTO{}, newProblem(400, CodeModelRunInvalid, "Unavailable bound output", fmt.Sprintf("Linked model has no output %q.", outputName))
	}
	return BoundInputDTO{
		Quantity:            quantityName,
		Source:              src,
		State:               "resolved",
		Value:               &val,
		ForecastRunUUID:     run.RunUUID,
		ForecastGeneratedAt: run.CreatedAt,
	}, nil
}

func extractModelOutputP50(quantities json.RawMessage, outputName string) (float64, bool) {
	if len(quantities) == 0 {
		return 0, false
	}
	var list []struct {
		Name    string `json:"name"`
		Summary *struct {
			Mean        float64 `json:"mean"`
			Percentiles struct {
				P50 float64 `json:"p50"`
			} `json:"percentiles"`
		} `json:"summary"`
	}
	if json.Unmarshal(quantities, &list) != nil {
		return 0, false
	}
	for _, q := range list {
		if q.Name == outputName && q.Summary != nil {
			v := q.Summary.Percentiles.P50
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return 0, false
			}
			return v, true
		}
	}
	return 0, false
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
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ModelRunDTO{}, fmt.Errorf("begin save model run: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockItemTx(ctx, tx, itemID); err != nil {
		return ModelRunDTO{}, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO dw_uncertainty_model_runs (
			uuid, item_id, model_id, version_number, trigger, source_forecast_run_uuid,
			seed, sample_count, result_json, created_at
		) VALUES ($1::uuid, $2, $3, $4, $5, NULLIF($6, '')::uuid, $7, $8, $9::jsonb, $10)
	`, run.RunUUID, itemID, modelID, run.VersionNumber, run.Trigger, run.SourceForecastRunUUID,
		run.Seed, run.SampleCount, raw, now)
	if err != nil {
		return ModelRunDTO{}, fmt.Errorf("insert model run: %w", err)
	}
	if _, err := evaluateAlertsTx(ctx, tx, itemID, AlertEvent{ModelRun: &run}, now); err != nil {
		return ModelRunDTO{}, err
	}
	if err := touchItemTx(ctx, tx, itemID, now); err != nil {
		return ModelRunDTO{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ModelRunDTO{}, fmt.Errorf("commit model run: %w", err)
	}
	return run, nil
}

// GetLatestModelRun returns the newest model run for itemID. found is false when the model has not run yet.
func (s *Store) GetLatestModelRun(ctx context.Context, itemID int64) (run ModelRunDTO, found bool, err error) {
	var raw []byte
	err = s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_uncertainty_model_runs
		WHERE item_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1
	`, itemID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelRunDTO{}, false, nil
	}
	if err != nil {
		return ModelRunDTO{}, false, fmt.Errorf("get latest model run: %w", err)
	}
	var out ModelRunDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return ModelRunDTO{}, false, fmt.Errorf("decode model run: %w", err)
	}
	return out, true, nil
}

// GetModelRunByUUID returns a specific model run belonging to itemID.
func (s *Store) GetModelRunByUUID(ctx context.Context, itemID int64, runUUID string) (ModelRunDTO, error) {
	if err := validateUUID(runUUID, "runUuid"); err != nil {
		return ModelRunDTO{}, err
	}
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT result_json FROM dw_uncertainty_model_runs
		WHERE item_id = $1 AND uuid = $2::uuid
	`, itemID, runUUID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelRunDTO{}, newProblem(404, CodeNotFound, "Model run not found", "No matching model run for this item.")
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
