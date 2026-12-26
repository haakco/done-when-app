package items

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type importMaps struct {
	items    map[string]int64
	links    map[string]int64
	projects map[string]int64
	series   map[string]int64
	runs     map[string]int64
	plans    map[string]int64
	models   map[string]int64
	versions map[string]int64
	rules    map[string]int64
	webhooks map[string]int64
}

func newImportMaps() *importMaps {
	return &importMaps{
		items:    map[string]int64{},
		links:    map[string]int64{},
		projects: map[string]int64{},
		series:   map[string]int64{},
		runs:     map[string]int64{},
		plans:    map[string]int64{},
		models:   map[string]int64{},
		versions: map[string]int64{},
		rules:    map[string]int64{},
		webhooks: map[string]int64{},
	}
}

// ImportBundle imports a full C2 ExportBundle idempotently inside a single transaction.
// Running the same bundle twice writes nothing new and returns itemsImported=0, linksImported=0.
func (s *Store) ImportBundle(ctx context.Context, bundle ExportBundle) (ImportSummary, error) {
	summary := ImportSummary{CountsByKind: map[string]int{}}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return summary, fmt.Errorf("begin import: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	m := newImportMaps()
	if err := importItemsTx(ctx, tx, bundle.Items, m, &summary); err != nil {
		return summary, err
	}
	if err := importLinksTx(ctx, tx, bundle.Links, m, &summary); err != nil {
		return summary, err
	}
	if err := importCollectionEntriesTx(ctx, tx, bundle.CollectionEntries, m); err != nil {
		return summary, err
	}
	if err := importMeasurementSectionTx(ctx, tx, bundle, m); err != nil {
		return summary, err
	}
	if err := importPlanSectionTx(ctx, tx, bundle, m); err != nil {
		return summary, err
	}
	if err := importModelSectionTx(ctx, tx, bundle, m); err != nil {
		return summary, err
	}
	if err := importAlertSectionTx(ctx, tx, bundle, m); err != nil {
		return summary, err
	}
	if err := tx.Commit(ctx); err != nil {
		return summary, fmt.Errorf("commit import: %w", err)
	}
	return summary, nil
}

func importItemsTx(ctx context.Context, tx pgx.Tx, list []ExportItem, m *importMaps, summary *ImportSummary) error {
	for _, it := range list {
		var id int64
		var expiresAt *time.Time
		if it.OwnerPrincipalID == nil || *it.OwnerPrincipalID == "" {
			t := it.ExpiresAt
			expiresAt = &t
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO dw_items (uuid, kind, owner_principal_id, name, revision, idle_expiry_seconds, created_at, updated_at, expires_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (uuid) DO NOTHING
		`, it.UUID, it.Kind, it.OwnerPrincipalID, it.Name, it.Revision, it.IdleExpirySeconds, it.CreatedAt, it.UpdatedAt, expiresAt)
		if err != nil {
			return fmt.Errorf("import item %s: %w", it.UUID, err)
		}
		if tag.RowsAffected() == 1 {
			summary.ItemsImported++
			summary.CountsByKind[it.Kind]++
		} else {
			summary.ItemsSkipped++
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_items WHERE uuid = $1::uuid`, it.UUID).Scan(&id); err != nil {
			return fmt.Errorf("lookup imported item %s: %w", it.UUID, err)
		}
		m.items[it.UUID] = id
	}
	return nil
}

func importLinksTx(ctx context.Context, tx pgx.Tx, list []ExportItemLink, m *importMaps, summary *ImportSummary) error {
	for _, l := range list {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", l.ItemUUID)
		if err != nil {
			return fmt.Errorf("import link %s item: %w", l.UUID, err)
		}
		var shareTok *string
		if l.LinkRole == RoleShare {
			shareTok = l.ShareToken
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO dw_item_links (uuid, item_id, link_role, token_hash, share_token, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6)
			ON CONFLICT (uuid) DO NOTHING
		`, l.UUID, itemID, l.LinkRole, l.TokenHash, shareTok, l.CreatedAt)
		if err != nil {
			return fmt.Errorf("import link %s: %w", l.UUID, err)
		}
		if tag.RowsAffected() == 1 {
			summary.LinksImported++
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_item_links WHERE uuid = $1::uuid`, l.UUID).Scan(&id); err != nil {
			return fmt.Errorf("lookup imported link %s: %w", l.UUID, err)
		}
		m.links[l.UUID] = id
	}
	return nil
}

func importCollectionEntriesTx(ctx context.Context, tx pgx.Tx, list []ExportCollectionEntry, m *importMaps) error {
	for _, e := range list {
		collID, err := lookupID(ctx, tx, m.items, "dw_items", e.CollectionItemUUID)
		if err != nil {
			return fmt.Errorf("collection entry %s collection: %w", e.UUID, err)
		}
		linkID, err := lookupID(ctx, tx, m.links, "dw_item_links", e.LinkUUID)
		if err != nil {
			return fmt.Errorf("collection entry %s link: %w", e.UUID, err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_link_collection_entries (uuid, collection_item_id, link_id, entry_order, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5)
			ON CONFLICT (uuid) DO NOTHING
		`, e.UUID, collID, linkID, e.EntryOrder, e.CreatedAt); err != nil {
			return fmt.Errorf("import collection entry %s: %w", e.UUID, err)
		}
	}
	return nil
}

func importMeasurementSectionTx(ctx context.Context, tx pgx.Tx, b ExportBundle, m *importMaps) error {
	for _, p := range b.Projects {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", p.ItemUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_projects (
				uuid, item_id, project_code, kind, status, name, description,
				definition_of_done, delivery_target_date, completed_at, series_root_uuid,
				run_similar, forecast_method, created_at, updated_at
			) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::uuid, $12, $13, $14, $15)
			ON CONFLICT (uuid) DO NOTHING
		`, p.UUID, itemID, p.ProjectCode, p.Kind, p.Status, p.Name, p.Description,
			p.DefinitionOfDone, p.DeliveryTargetDate, p.CompletedAt, p.SeriesRootUUID,
			p.RunSimilar, p.ForecastMethod, p.CreatedAt, p.UpdatedAt); err != nil {
			return fmt.Errorf("import project %s: %w", p.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_measurement_projects WHERE uuid = $1::uuid`, p.UUID).Scan(&id); err != nil {
			return err
		}
		m.projects[p.UUID] = id
	}
	if err := importSeriesAndRunsTx(ctx, tx, b, m); err != nil {
		return err
	}
	return importObservationsTargetsForecastsTx(ctx, tx, b, m)
}

func importSeriesAndRunsTx(ctx context.Context, tx pgx.Tx, b ExportBundle, m *importMaps) error {
	for _, sr := range b.Series {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", sr.ItemUUID)
		if err != nil {
			return err
		}
		projID, err := lookupID(ctx, tx, m.projects, "dw_measurement_projects", sr.ProjectUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_series (
				uuid, item_id, project_id, series_code, name, unit_slug, unit_label,
				completion_direction, source, created_at
			) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (uuid) DO NOTHING
		`, sr.UUID, itemID, projID, sr.SeriesCode, sr.Name, sr.UnitSlug, sr.UnitLabel, sr.CompletionDirection, sr.Source, sr.CreatedAt); err != nil {
			return fmt.Errorf("import series %s: %w", sr.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_measurement_series WHERE uuid = $1::uuid`, sr.UUID).Scan(&id); err != nil {
			return err
		}
		m.series[sr.UUID] = id
	}
	for _, r := range b.Runs {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", r.ItemUUID)
		if err != nil {
			return err
		}
		projID, err := lookupID(ctx, tx, m.projects, "dw_measurement_projects", r.ProjectUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_runs (uuid, item_id, project_id, project_code, name, status, target_date, created_at, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (uuid) DO NOTHING
		`, r.UUID, itemID, projID, r.ProjectCode, r.Name, r.Status, r.TargetDate, r.CreatedAt, r.UpdatedAt); err != nil {
			return fmt.Errorf("import run %s: %w", r.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_measurement_runs WHERE uuid = $1::uuid`, r.UUID).Scan(&id); err != nil {
			return err
		}
		m.runs[r.UUID] = id
	}
	return nil
}

func importObservationsTargetsForecastsTx(ctx context.Context, tx pgx.Tx, b ExportBundle, m *importMaps) error {
	if err := importObservationsTx(ctx, tx, b.Observations, m); err != nil {
		return err
	}
	if err := importTargetsAndEstimatesTx(ctx, tx, b.Targets, b.Estimates, m); err != nil {
		return err
	}
	return importForecastRunsTx(ctx, tx, b.ForecastRuns, m)
}

func importObservationsTx(ctx context.Context, tx pgx.Tx, list []ExportObservation, m *importMaps) error {
	for _, o := range list {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", o.ItemUUID)
		if err != nil {
			return err
		}
		projID, err := lookupID(ctx, tx, m.projects, "dw_measurement_projects", o.ProjectUUID)
		if err != nil {
			return err
		}
		seriesID, err := lookupID(ctx, tx, m.series, "dw_measurement_series", o.SeriesUUID)
		if err != nil {
			return err
		}
		var runID *int64
		if o.RunUUID != nil && *o.RunUUID != "" {
			rid, err := lookupID(ctx, tx, m.runs, "dw_measurement_runs", *o.RunUUID)
			if err != nil {
				return err
			}
			runID = &rid
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_observations (uuid, item_id, project_id, series_id, run_id, idempotency_key, observed_at, value, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (project_id, uuid) DO NOTHING
		`, o.UUID, itemID, projID, seriesID, runID, o.IdempotencyKey, o.ObservedAt, o.Value, o.CreatedAt); err != nil {
			return fmt.Errorf("import observation %s: %w", o.UUID, err)
		}
	}
	return nil
}

func importTargetsAndEstimatesTx(ctx context.Context, tx pgx.Tx, targets []ExportTarget, estimates []ExportEstimate, m *importMaps) error {
	for _, t := range targets {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", t.ItemUUID)
		if err != nil {
			return err
		}
		projID, err := lookupID(ctx, tx, m.projects, "dw_measurement_projects", t.ProjectUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_targets (uuid, item_id, project_id, target_code, name, target_value, target_date, state, completed_at, created_at, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (uuid) DO NOTHING
		`, t.UUID, itemID, projID, t.TargetCode, t.Name, t.TargetValue, t.TargetDate, t.State, t.CompletedAt, t.CreatedAt, t.UpdatedAt); err != nil {
			return fmt.Errorf("import target %s: %w", t.UUID, err)
		}
	}
	for _, e := range estimates {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", e.ItemUUID)
		if err != nil {
			return err
		}
		projID, err := lookupID(ctx, tx, m.projects, "dw_measurement_projects", e.ProjectUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_estimates (uuid, item_id, project_id, estimated_at, low_date, high_date, note, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (uuid) DO NOTHING
		`, e.UUID, itemID, projID, e.EstimatedAt, e.LowDate, e.HighDate, e.Note, e.CreatedAt); err != nil {
			return fmt.Errorf("import estimate %s: %w", e.UUID, err)
		}
	}
	return nil
}

func importForecastRunsTx(ctx context.Context, tx pgx.Tx, list []ExportForecastRun, m *importMaps) error {
	for _, f := range list {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", f.ItemUUID)
		if err != nil {
			return err
		}
		projID, err := lookupID(ctx, tx, m.projects, "dw_measurement_projects", f.ProjectUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_measurement_forecast_runs (
				uuid, item_id, project_id, status, method, seed, sample_count,
				input_count, forecast_from, generated_at, result_json, story_json, created_at
			) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12::jsonb, $13)
			ON CONFLICT (uuid) DO NOTHING
		`, f.UUID, itemID, projID, f.Status, f.Method, f.Seed, f.SampleCount,
			f.InputCount, f.ForecastFrom, f.GeneratedAt, f.ResultJSON, nullableJSON(f.StoryJSON), f.CreatedAt); err != nil {
			return fmt.Errorf("import forecast run %s: %w", f.UUID, err)
		}
	}
	return nil
}

func importPlanSectionTx(ctx context.Context, tx pgx.Tx, b ExportBundle, m *importMaps) error {
	if err := importPlansAndPartsTx(ctx, tx, b.Plans, b.PlanParts, m); err != nil {
		return err
	}
	return importPlanDepsAndForecastsTx(ctx, tx, b.PlanDependencies, b.PlanForecastRuns, m)
}

func importPlansAndPartsTx(ctx context.Context, tx pgx.Tx, plans []ExportPlan, parts []ExportPlanPart, m *importMaps) error {
	for _, p := range plans {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", p.ItemUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_plans (uuid, item_id, name, revision, deadline, created_at, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (uuid) DO NOTHING
		`, p.UUID, itemID, p.Name, p.Revision, p.Deadline, p.CreatedAt, p.UpdatedAt); err != nil {
			return fmt.Errorf("import plan %s: %w", p.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_plans WHERE uuid = $1::uuid`, p.UUID).Scan(&id); err != nil {
			return err
		}
		m.plans[p.UUID] = id
	}
	for _, pp := range parts {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", pp.ItemUUID)
		if err != nil {
			return err
		}
		planID, err := lookupID(ctx, tx, m.plans, "dw_plans", pp.PlanUUID)
		if err != nil {
			return err
		}
		var linkID *int64
		if pp.PartLinkUUID != nil && *pp.PartLinkUUID != "" {
			if lid, err := lookupID(ctx, tx, m.links, "dw_item_links", *pp.PartLinkUUID); err == nil {
				linkID = &lid
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_plan_parts (uuid, item_id, plan_id, part_item_uuid, part_link_id, required, part_order, created_at)
			VALUES ($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8)
			ON CONFLICT (uuid) DO NOTHING
		`, pp.UUID, itemID, planID, pp.PartItemUUID, linkID, pp.Required, pp.PartOrder, pp.CreatedAt); err != nil {
			return fmt.Errorf("import plan part %s: %w", pp.UUID, err)
		}
	}
	return nil
}

func importPlanDepsAndForecastsTx(ctx context.Context, tx pgx.Tx, deps []ExportPlanDependency, forecasts []ExportPlanForecastRun, m *importMaps) error {
	for _, d := range deps {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", d.ItemUUID)
		if err != nil {
			return err
		}
		planID, err := lookupID(ctx, tx, m.plans, "dw_plans", d.PlanUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_plan_dependencies (uuid, item_id, plan_id, part_item_uuid, prerequisite_uuid, created_at)
			VALUES ($1::uuid, $2, $3, $4::uuid, $5::uuid, $6)
			ON CONFLICT (uuid) DO NOTHING
		`, d.UUID, itemID, planID, d.PartItemUUID, d.PrerequisiteUUID, d.CreatedAt); err != nil {
			return fmt.Errorf("import plan dep %s: %w", d.UUID, err)
		}
	}
	for _, f := range forecasts {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", f.ItemUUID)
		if err != nil {
			return err
		}
		planID, err := lookupID(ctx, tx, m.plans, "dw_plans", f.PlanUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_plan_forecast_runs (uuid, item_id, plan_id, revision, as_of, result_json, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6::jsonb, $7)
			ON CONFLICT (uuid) DO NOTHING
		`, f.UUID, itemID, planID, f.Revision, f.AsOf, f.ResultJSON, f.CreatedAt); err != nil {
			return fmt.Errorf("import plan forecast %s: %w", f.UUID, err)
		}
	}
	return nil
}

func importModelSectionTx(ctx context.Context, tx pgx.Tx, b ExportBundle, m *importMaps) error {
	if err := importModelsAndVersionsTx(ctx, tx, b.Models, b.ModelVersions, m); err != nil {
		return err
	}
	return importModelRunsAndBindingsTx(ctx, tx, b.ModelRuns, b.ModelInputBindings, m)
}

func importModelsAndVersionsTx(ctx context.Context, tx pgx.Tx, models []ExportUncertaintyModel, versions []ExportModelVersion, m *importMaps) error {
	for _, um := range models {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", um.ItemUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_uncertainty_models (uuid, item_id, name, description, latest_version, queued_failure_json, created_at, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6::jsonb, $7, $8)
			ON CONFLICT (uuid) DO NOTHING
		`, um.UUID, itemID, um.Name, um.Description, um.LatestVersion, nullableJSON(um.QueuedFailureJSON), um.CreatedAt, um.UpdatedAt); err != nil {
			return fmt.Errorf("import model %s: %w", um.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_uncertainty_models WHERE uuid = $1::uuid`, um.UUID).Scan(&id); err != nil {
			return err
		}
		m.models[um.UUID] = id
	}
	for _, v := range versions {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", v.ItemUUID)
		if err != nil {
			return err
		}
		modelID, err := lookupID(ctx, tx, m.models, "dw_uncertainty_models", v.ModelUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_uncertainty_model_versions (uuid, item_id, model_id, version_number, note, quantities_json, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6::jsonb, $7)
			ON CONFLICT (uuid) DO NOTHING
		`, v.UUID, itemID, modelID, v.VersionNumber, v.Note, v.QuantitiesJSON, v.CreatedAt); err != nil {
			return fmt.Errorf("import model version %s: %w", v.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_uncertainty_model_versions WHERE uuid = $1::uuid`, v.UUID).Scan(&id); err != nil {
			return err
		}
		m.versions[v.UUID] = id
	}
	return nil
}

func importModelRunsAndBindingsTx(ctx context.Context, tx pgx.Tx, runs []ExportModelRun, bindings []ExportModelInputBinding, m *importMaps) error {
	for _, r := range runs {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", r.ItemUUID)
		if err != nil {
			return err
		}
		modelID, err := lookupID(ctx, tx, m.models, "dw_uncertainty_models", r.ModelUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_uncertainty_model_runs (uuid, item_id, model_id, version_number, trigger, source_forecast_run_uuid, seed, sample_count, result_json, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6::uuid, $7, $8, $9::jsonb, $10)
			ON CONFLICT (uuid) DO NOTHING
		`, r.UUID, itemID, modelID, r.VersionNumber, r.Trigger, r.SourceForecastRunUUID, r.Seed, r.SampleCount, r.ResultJSON, r.CreatedAt); err != nil {
			return fmt.Errorf("import model run %s: %w", r.UUID, err)
		}
	}
	for _, ib := range bindings {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", ib.ItemUUID)
		if err != nil {
			return err
		}
		modelID, err := lookupID(ctx, tx, m.models, "dw_uncertainty_models", ib.ModelUUID)
		if err != nil {
			return err
		}
		verID, err := lookupID(ctx, tx, m.versions, "dw_uncertainty_model_versions", ib.VersionUUID)
		if err != nil {
			return err
		}
		var linkID *int64
		if ib.SourceLinkUUID != nil && *ib.SourceLinkUUID != "" {
			if lid, err := lookupID(ctx, tx, m.links, "dw_item_links", *ib.SourceLinkUUID); err == nil {
				linkID = &lid
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_uncertainty_model_input_bindings (uuid, item_id, model_id, version_id, quantity_name, source_kind, source_project_uuid, source_field, source_link_id, created_at, bound_by_owner)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7::uuid, $8, $9, $10, $9::bigint IS NULL)
			ON CONFLICT (uuid) DO NOTHING
		`, ib.UUID, itemID, modelID, verID, ib.QuantityName, ib.SourceKind, ib.SourceProjectUUID, ib.SourceField, linkID, ib.CreatedAt); err != nil {
			return fmt.Errorf("import model binding %s: %w", ib.UUID, err)
		}
	}
	return nil
}

func importAlertSectionTx(ctx context.Context, tx pgx.Tx, b ExportBundle, m *importMaps) error {
	if err := importAlertRulesAndWebhooksTx(ctx, tx, b.AlertRules, b.AlertWebhooks, m); err != nil {
		return err
	}
	return importAlertSubsAndDeliveriesTx(ctx, tx, b.AlertSubscriptions, b.AlertDeliveries, m)
}

func importAlertRulesAndWebhooksTx(ctx context.Context, tx pgx.Tx, rules []ExportAlertRule, webhooks []ExportAlertWebhook, m *importMaps) error {
	for _, r := range rules {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", r.ItemUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_item_alert_rules (uuid, item_id, rule_type, threshold, model_output, stale_days, condition_met, crossings, created_at, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (uuid) DO NOTHING
		`, r.UUID, itemID, r.RuleType, r.Threshold, r.ModelOutput, r.StaleDays, r.ConditionMet, r.Crossings, r.CreatedAt, r.UpdatedAt); err != nil {
			return fmt.Errorf("import alert rule %s: %w", r.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_item_alert_rules WHERE uuid = $1::uuid`, r.UUID).Scan(&id); err != nil {
			return err
		}
		m.rules[r.UUID] = id
	}
	for _, w := range webhooks {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", w.ItemUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_item_alert_webhooks (uuid, item_id, kind, endpoint, signing_secret, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6)
			ON CONFLICT (uuid) DO NOTHING
		`, w.UUID, itemID, w.Kind, w.Endpoint, w.SigningSecret, w.CreatedAt); err != nil {
			return fmt.Errorf("import webhook %s: %w", w.UUID, err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM dw_item_alert_webhooks WHERE uuid = $1::uuid`, w.UUID).Scan(&id); err != nil {
			return err
		}
		m.webhooks[w.UUID] = id
	}
	return nil
}

func importAlertSubsAndDeliveriesTx(ctx context.Context, tx pgx.Tx, subs []ExportAlertSubscription, deliveries []ExportAlertDelivery, m *importMaps) error {
	for _, sub := range subs {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", sub.ItemUUID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_item_alert_subscriptions (uuid, item_id, principal_id, email, created_at)
			VALUES ($1::uuid, $2, $3, $4, $5)
			ON CONFLICT (uuid) DO NOTHING
		`, sub.UUID, itemID, sub.PrincipalID, sub.Email, sub.CreatedAt); err != nil {
			return fmt.Errorf("import alert subscription %s: %w", sub.UUID, err)
		}
	}
	for _, d := range deliveries {
		itemID, err := lookupID(ctx, tx, m.items, "dw_items", d.ItemUUID)
		if err != nil {
			return err
		}
		ruleID, err := lookupID(ctx, tx, m.rules, "dw_item_alert_rules", d.RuleUUID)
		if err != nil {
			return err
		}
		var whID *int64
		if d.WebhookUUID != nil && *d.WebhookUUID != "" {
			if wid, err := lookupID(ctx, tx, m.webhooks, "dw_item_alert_webhooks", *d.WebhookUUID); err == nil {
				whID = &wid
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_item_alert_deliveries (uuid, item_id, rule_id, rule_type, crossing, channel, webhook_id, outcome, attempts, last_error_class, last_status_code, created_at, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (uuid) DO NOTHING
		`, d.UUID, itemID, ruleID, d.RuleType, d.Crossing, d.Channel, whID, d.Outcome, d.Attempts, d.LastErrorClass, d.LastStatusCode, d.CreatedAt, d.UpdatedAt); err != nil {
			return fmt.Errorf("import alert delivery %s: %w", d.UUID, err)
		}
	}
	return nil
}

func lookupID(ctx context.Context, tx pgx.Tx, cache map[string]int64, table, u string) (int64, error) {
	if id, ok := cache[u]; ok {
		return id, nil
	}
	var id int64
	if err := tx.QueryRow(ctx, "SELECT id FROM "+table+" WHERE uuid = $1::uuid", u).Scan(&id); err != nil {
		return 0, fmt.Errorf("reference %s(%s) not found: %w", table, u, err)
	}
	cache[u] = id
	return id, nil
}

func nullableJSON(raw []byte) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}
