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
)

// StaleEstimateCandidate pairs a live item with its latest estimate age in whole days.
type StaleEstimateCandidate struct {
	ItemID  int64
	AgeDays int
}

// GetAlertSettings returns rules, webhooks, and the caller's email subscription for itemID.
func (s *Store) GetAlertSettings(ctx context.Context, itemID int64, principalID string, deliveryAvailable bool) (AlertSettingsDTO, error) {
	rules, err := s.listAlertRules(ctx, itemID)
	if err != nil {
		return AlertSettingsDTO{}, err
	}
	webhooks, err := s.listAlertWebhooks(ctx, itemID)
	if err != nil {
		return AlertSettingsDTO{}, err
	}
	var sub *AlertSubscriptionDTO
	if principalID != "" {
		var dto AlertSubscriptionDTO
		var createdAt time.Time
		err := s.pool.QueryRow(ctx, `
			SELECT uuid::text, created_at FROM dw_item_alert_subscriptions
			WHERE item_id = $1 AND principal_id = $2
		`, itemID, principalID).Scan(&dto.SubscriptionUUID, &createdAt)
		if err == nil {
			dto.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
			sub = &dto
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return AlertSettingsDTO{}, fmt.Errorf("load email subscription: %w", err)
		}
	}
	return AlertSettingsDTO{
		Rules:             rules,
		Webhooks:          webhooks,
		Subscription:      sub,
		DeliveryAvailable: deliveryAvailable,
	}, nil
}

func (s *Store) listAlertRules(ctx context.Context, itemID int64) ([]AlertRuleDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT uuid::text, rule_type, threshold, model_output, stale_days, condition_met, crossings, created_at
		FROM dw_item_alert_rules WHERE item_id = $1 ORDER BY created_at ASC, id ASC
	`, itemID)
	if err != nil {
		return nil, fmt.Errorf("list alert rules: %w", err)
	}
	defer rows.Close()
	out := make([]AlertRuleDTO, 0)
	for rows.Next() {
		var r AlertRuleDTO
		var modelOut *string
		var createdAt time.Time
		if err := rows.Scan(&r.RuleUUID, &r.Type, &r.Threshold, &modelOut, &r.StaleDays, &r.ConditionMet, &r.Crossings, &createdAt); err != nil {
			return nil, err
		}
		r.ModelOutput = derefString(modelOut)
		r.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) listAlertWebhooks(ctx context.Context, itemID int64) ([]AlertWebhookDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT uuid::text, kind, endpoint, created_at
		FROM dw_item_alert_webhooks WHERE item_id = $1 ORDER BY created_at ASC, id ASC
	`, itemID)
	if err != nil {
		return nil, fmt.Errorf("list alert webhooks: %w", err)
	}
	defer rows.Close()
	out := make([]AlertWebhookDTO, 0)
	for rows.Next() {
		var w AlertWebhookDTO
		var createdAt time.Time
		if err := rows.Scan(&w.WebhookUUID, &w.Kind, &w.Endpoint, &createdAt); err != nil {
			return nil, err
		}
		w.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		out = append(out, w)
	}
	return out, rows.Err()
}

// AddAlertRule validates limits, ensures idleExpirySeconds accommodates estimate_stale rules, and inserts a rule on itemID.
func (s *Store) AddAlertRule(ctx context.Context, itemID int64, spec AlertRuleSpecDTO, now time.Time) (AlertRuleDTO, error) {
	if err := validateAlertRuleSpec(spec); err != nil {
		return AlertRuleDTO{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AlertRuleDTO{}, fmt.Errorf("begin add alert rule: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockItemTx(ctx, tx, itemID); err != nil {
		return AlertRuleDTO{}, err
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM dw_item_alert_rules WHERE item_id = $1`, itemID).Scan(&count); err != nil {
		return AlertRuleDTO{}, fmt.Errorf("count alert rules: %w", err)
	}
	if count >= MaxAlertRulesPerItem {
		return AlertRuleDTO{}, newProblem(422, CodeAlertLimit, "Rule limit reached", "Remove a rule before adding another.")
	}
	if spec.Type == AlertRuleEstimateStale && spec.StaleDays != nil {
		requiredExpiry := min(MaxIdleExpirySeconds, (*spec.StaleDays+1)*86400)
		if _, err := tx.Exec(ctx, `
			UPDATE dw_items
			SET idle_expiry_seconds = GREATEST(idle_expiry_seconds, $2),
			    expires_at = $3::timestamptz + (GREATEST(idle_expiry_seconds, $2) * INTERVAL '1 second')
			WHERE id = $1 AND idle_expiry_seconds < $2
		`, itemID, requiredExpiry, now); err != nil {
			return AlertRuleDTO{}, fmt.Errorf("extend item expiry for stale rule: %w", err)
		}
	}
	ruleUUID := uuid.NewString()
	_, err = tx.Exec(ctx, `
		INSERT INTO dw_item_alert_rules (uuid, item_id, rule_type, threshold, model_output, stale_days, condition_met, crossings, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, $4, NULLIF($5, ''), $6, FALSE, 0, $7, $7)
	`, ruleUUID, itemID, spec.Type, spec.Threshold, spec.ModelOutput, spec.StaleDays, now)
	if err != nil {
		return AlertRuleDTO{}, fmt.Errorf("insert alert rule: %w", err)
	}
	if err := touchItemTx(ctx, tx, itemID, now); err != nil {
		return AlertRuleDTO{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AlertRuleDTO{}, fmt.Errorf("commit alert rule: %w", err)
	}
	return AlertRuleDTO{
		AlertRuleSpecDTO: spec,
		RuleUUID:         ruleUUID,
		ConditionMet:     false,
		Crossings:        0,
		CreatedAt:        now.UTC().Format(time.RFC3339Nano),
	}, nil
}

func resetTargetReachedAlertsTx(ctx context.Context, tx pgx.Tx, itemID int64, now time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE dw_item_alert_rules
		SET condition_met = FALSE, updated_at = $2
		WHERE item_id = $1 AND rule_type = $3
	`, itemID, now, AlertRuleTargetReached)
	if err != nil {
		return fmt.Errorf("reset target_reached alert rules: %w", err)
	}
	return nil
}

func validateAlertRuleSpec(spec AlertRuleSpecDTO) error {
	switch spec.Type {
	case AlertRuleDeadlineProbabilityBelow:
		if spec.Threshold == nil || math.IsNaN(*spec.Threshold) || math.IsInf(*spec.Threshold, 0) || *spec.Threshold <= 0 || *spec.Threshold >= 1 {
			return newProblem(400, CodeAlertRuleInvalid, "Invalid rule", "threshold must be between 0 and 1.")
		}
	case AlertRuleModelRangeAbove:
		if spec.Threshold == nil || math.IsNaN(*spec.Threshold) || math.IsInf(*spec.Threshold, 0) || strings.TrimSpace(spec.ModelOutput) == "" {
			return newProblem(400, CodeAlertRuleInvalid, "Invalid rule", "finite threshold and modelOutput are required.")
		}
	case AlertRuleEstimateStale:
		if spec.StaleDays == nil || *spec.StaleDays < 1 || *spec.StaleDays > 365 {
			return newProblem(400, CodeAlertRuleInvalid, "Invalid rule", "staleDays must be between 1 and 365.")
		}
	case AlertRuleTargetReached, AlertRuleForecastMovedInsideTarget:
	default:
		return newProblem(400, CodeAlertRuleInvalid, "Invalid rule", "unknown alert rule type.")
	}
	return nil
}

// DeleteAlertRule removes a rule belonging to itemID.
func (s *Store) DeleteAlertRule(ctx context.Context, itemID int64, ruleUUID string, now time.Time) error {
	if err := validateUUID(ruleUUID, "ruleUuid"); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM dw_item_alert_rules WHERE item_id = $1 AND uuid = $2::uuid`, itemID, ruleUUID)
	if err != nil {
		return fmt.Errorf("delete alert rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return newProblem(404, CodeAlertNotFound, "Alert rule not found", "No matching alert rule.")
	}
	_ = s.touchItem(ctx, itemID, now)
	return nil
}

// AddAlertWebhook registers a webhook or slack destination on itemID.
func (s *Store) AddAlertWebhook(ctx context.Context, itemID int64, kind, endpoint string, now time.Time) (AlertWebhookCreatedDTO, error) {
	trimmed := strings.TrimSpace(endpoint)
	if err := validateWebhookEndpointWithPolicy(ctx, trimmed, s.allowInsecureWebhooks, s.webhookResolver); err != nil {
		return AlertWebhookCreatedDTO{}, err
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM dw_item_alert_webhooks WHERE item_id = $1`, itemID).Scan(&count); err != nil {
		return AlertWebhookCreatedDTO{}, fmt.Errorf("count webhooks: %w", err)
	}
	if count >= MaxAlertWebhooksPerItem {
		return AlertWebhookCreatedDTO{}, newProblem(422, CodeAlertLimit, "Webhook limit reached", "Remove a webhook before adding another.")
	}
	secret, err := GenerateToken()
	if err != nil {
		return AlertWebhookCreatedDTO{}, err
	}
	whUUID := uuid.NewString()
	_, err = s.pool.Exec(ctx, `
		INSERT INTO dw_item_alert_webhooks (uuid, item_id, kind, endpoint, signing_secret, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6)
	`, whUUID, itemID, kind, trimmed, secret, now)
	if err != nil {
		return AlertWebhookCreatedDTO{}, fmt.Errorf("insert webhook: %w", err)
	}
	_ = s.touchItem(ctx, itemID, now)
	return AlertWebhookCreatedDTO{
		Webhook: AlertWebhookDTO{
			WebhookUUID: whUUID,
			Kind:        kind,
			Endpoint:    trimmed,
			CreatedAt:   now.UTC().Format(time.RFC3339Nano),
		},
		SigningSecret: secret,
	}, nil
}

// DeleteAlertWebhook removes a webhook belonging to itemID.
func (s *Store) DeleteAlertWebhook(ctx context.Context, itemID int64, webhookUUID string, now time.Time) error {
	if err := validateUUID(webhookUUID, "webhookUuid"); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM dw_item_alert_webhooks WHERE item_id = $1 AND uuid = $2::uuid`, itemID, webhookUUID)
	if err != nil {
		return fmt.Errorf("delete webhook: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return newProblem(404, CodeAlertNotFound, "Webhook not found", "No matching webhook.")
	}
	_ = s.touchItem(ctx, itemID, now)
	return nil
}

// UpsertAlertSubscription adds or returns the signed-in caller's email alert subscription.
func (s *Store) UpsertAlertSubscription(ctx context.Context, itemID int64, account AccountIdentity, now time.Time) (AlertSubscriptionDTO, error) {
	if !account.EmailVerified || account.Email == "" {
		return AlertSubscriptionDTO{}, newProblem(422, CodeAlertNoVerifiedMail, "Verified email required", "Verify your email address first.")
	}
	var dto AlertSubscriptionDTO
	var createdAt time.Time
	err := s.pool.QueryRow(ctx, `
		INSERT INTO dw_item_alert_subscriptions (uuid, item_id, principal_id, email, created_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (item_id, principal_id) DO UPDATE SET email = EXCLUDED.email
		RETURNING uuid::text, created_at
	`, uuid.NewString(), itemID, account.PrincipalID, account.Email, now).Scan(&dto.SubscriptionUUID, &createdAt)
	if err != nil {
		return AlertSubscriptionDTO{}, fmt.Errorf("upsert subscription: %w", err)
	}
	dto.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
	_ = s.touchItem(ctx, itemID, now)
	return dto, nil
}

// DeleteAlertSubscription removes principalID's email alert subscription from itemID.
func (s *Store) DeleteAlertSubscription(ctx context.Context, itemID int64, principalID string, now time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM dw_item_alert_subscriptions WHERE item_id = $1 AND principal_id = $2`, itemID, principalID)
	if err != nil {
		return fmt.Errorf("delete subscription: %w", err)
	}
	_ = s.touchItem(ctx, itemID, now)
	return nil
}

// ListAlertDeliveries returns up to 100 newest deliveries for itemID.
func (s *Store) ListAlertDeliveries(ctx context.Context, itemID int64) (AlertDeliveryListDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.uuid::text, r.uuid::text, d.rule_type, d.crossing, d.channel, w.uuid::text,
		       d.outcome, d.attempts, d.last_error_class, d.last_status_code, d.created_at, d.updated_at
		FROM dw_item_alert_deliveries d
		JOIN dw_item_alert_rules r ON r.id = d.rule_id
		LEFT JOIN dw_item_alert_webhooks w ON w.id = d.webhook_id
		WHERE d.item_id = $1
		ORDER BY d.created_at DESC, d.id DESC
		LIMIT $2
	`, itemID, MaxAlertDeliveriesList)
	if err != nil {
		return AlertDeliveryListDTO{}, fmt.Errorf("list alert deliveries: %w", err)
	}
	defer rows.Close()
	list := AlertDeliveryListDTO{Deliveries: make([]AlertDeliveryDTO, 0)}
	for rows.Next() {
		var d AlertDeliveryDTO
		var whUUID, errClass *string
		var createdAt, updatedAt time.Time
		if err := rows.Scan(
			&d.DeliveryUUID, &d.RuleUUID, &d.RuleType, &d.Crossing, &d.Channel, &whUUID,
			&d.Outcome, &d.Attempts, &errClass, &d.LastStatusCode, &createdAt, &updatedAt,
		); err != nil {
			return AlertDeliveryListDTO{}, err
		}
		d.WebhookUUID = derefString(whUUID)
		d.LastErrorClass = derefString(errClass)
		d.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		d.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
		list.Deliveries = append(list.Deliveries, d)
	}
	return list, rows.Err()
}

// AlertEvent describes a domain event on an item that may trigger alert rules.
type AlertEvent struct {
	TargetReached       bool
	DeadlineProbability *float64
	MovedInsideTarget   *bool
	ModelRun            *ModelRunDTO
	EstimateAgeDays     *int
}

// EvaluateAlerts checks itemID's alert rules against ev, bumps crossings on rising edges,
// records pending delivery rows, and returns the delivery jobs ready for dispatch.
func (s *Store) EvaluateAlerts(ctx context.Context, itemID int64, ev AlertEvent, now time.Time) ([]AlertDeliveryJob, error) {
	var jobs []AlertDeliveryJob
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, itemID); err != nil {
			return err
		}
		var err error
		jobs, err = evaluateAlertsTx(ctx, tx, itemID, ev, now)
		return err
	})
	return jobs, err
}

func evaluateAlertsTx(ctx context.Context, tx pgx.Tx, itemID int64, ev AlertEvent, now time.Time) ([]AlertDeliveryJob, error) {
	var itemUUID string
	if err := tx.QueryRow(ctx, `SELECT uuid::text FROM dw_items WHERE id = $1`, itemID).Scan(&itemUUID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("load item uuid for alerts: %w", err)
	}
	rules, err := loadAlertRulesForEvalTx(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	var jobs []AlertDeliveryJob
	for _, r := range rules {
		ruleJobs, err := applyAlertRuleEvalTx(ctx, tx, itemID, itemUUID, r, ev, now)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, ruleJobs...)
	}
	return jobs, nil
}

const (
	// pendingAlertLease is longer than a full queue needs to drain, so a delivery still in flight is not sent twice.
	pendingAlertLease = 10 * time.Minute
	// pendingAlertMaxAge stops an old alert from arriving long after it mattered.
	pendingAlertMaxAge = 24 * time.Hour
	pendingAlertBatch  = 100
)

// ClaimPendingDeliveries returns deliveries that a stopped process or a full queue left unsent. Claiming renews
// their lease, so two servers never send the same one. Those too old or without a recipient are closed as failed.
func (s *Store) ClaimPendingDeliveries(ctx context.Context, now time.Time) ([]AlertDeliveryJob, error) {
	if _, err := s.pool.Exec(ctx, `
		UPDATE dw_item_alert_deliveries
		SET outcome = 'failed', last_error_class = 'not_sent', updated_at = $1
		WHERE outcome = 'pending' AND updated_at < $2
		  AND (created_at < $3 OR (channel = 'email' AND subscription_id IS NULL))
	`, now, now.Add(-pendingAlertLease), now.Add(-pendingAlertMaxAge)); err != nil {
		return nil, fmt.Errorf("close undeliverable alerts: %w", err)
	}
	rows, err := s.pool.Query(ctx, `
		WITH claimed AS (
			UPDATE dw_item_alert_deliveries SET updated_at = $1
			WHERE id IN (
				SELECT id FROM dw_item_alert_deliveries
				WHERE outcome = 'pending' AND updated_at < $2
				ORDER BY updated_at ASC LIMIT $3
				FOR UPDATE SKIP LOCKED
			)
			RETURNING *
		)
		SELECT d.uuid::text, i.uuid::text, r.uuid::text, d.rule_type, d.crossing, d.channel,
		       COALESCE(w.endpoint, ''), COALESCE(w.signing_secret, ''), COALESCE(sub.email, ''), d.created_at
		FROM claimed d
		JOIN dw_items i ON i.id = d.item_id
		JOIN dw_item_alert_rules r ON r.id = d.rule_id
		LEFT JOIN dw_item_alert_webhooks w ON w.id = d.webhook_id
		LEFT JOIN dw_item_alert_subscriptions sub ON sub.id = d.subscription_id
	`, now, now.Add(-pendingAlertLease), pendingAlertBatch)
	if err != nil {
		return nil, fmt.Errorf("claim pending alerts: %w", err)
	}
	jobs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (AlertDeliveryJob, error) {
		var j AlertDeliveryJob
		err := row.Scan(&j.DeliveryUUID, &j.ItemUUID, &j.RuleUUID, &j.RuleType, &j.Crossing, &j.Channel,
			&j.Endpoint, &j.SigningSecret, &j.RecipientEmail, &j.OccurredAt)
		return j, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan pending alerts: %w", err)
	}
	return jobs, nil
}

// UpdateAlertDeliveryOutcome records the result of dispatching a delivery row.
func (s *Store) UpdateAlertDeliveryOutcome(ctx context.Context, deliveryUUID, outcome string, statusCode int, errorClass string, now time.Time) error {
	var codePtr *int
	if statusCode > 0 {
		codePtr = &statusCode
	}
	var errPtr *string
	if errorClass != "" {
		errPtr = &errorClass
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE dw_item_alert_deliveries
		SET outcome = $2, attempts = attempts + 1, last_status_code = $3, last_error_class = $4, updated_at = $5
		WHERE uuid = $1::uuid
	`, deliveryUUID, outcome, codePtr, errPtr, now)
	if err != nil {
		return fmt.Errorf("update alert delivery outcome: %w", err)
	}
	return nil
}

// ListStaleEstimateCandidates lists live items with estimate_stale alert rules and their latest estimate age in days.
func (s *Store) ListStaleEstimateCandidates(ctx context.Context, now time.Time) ([]StaleEstimateCandidate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT i.id, MAX(e.estimated_at) AS latest_estimated_at
		FROM dw_item_alert_rules r
		JOIN dw_items i ON i.id = r.item_id
		JOIN dw_measurement_estimates e ON e.item_id = i.id
		WHERE r.rule_type = $1 AND i.expires_at > $2
		GROUP BY i.id
	`, AlertRuleEstimateStale, now.UTC())
	if err != nil {
		return nil, fmt.Errorf("list stale estimate candidates: %w", err)
	}
	defer rows.Close()
	out := make([]StaleEstimateCandidate, 0)
	for rows.Next() {
		var itemID int64
		var latestAt time.Time
		if err := rows.Scan(&itemID, &latestAt); err != nil {
			return nil, err
		}
		ageDays := max(0, int(now.UTC().Sub(latestAt.UTC()).Hours()/24))
		out = append(out, StaleEstimateCandidate{ItemID: itemID, AgeDays: ageDays})
	}
	return out, rows.Err()
}

type alertRuleEvalState struct {
	id           int64
	uuid         string
	ruleType     string
	threshold    *float64
	modelOutput  *string
	staleDays    *int
	conditionMet bool
	crossings    int
}

func loadAlertRulesForEvalTx(ctx context.Context, tx pgx.Tx, itemID int64) ([]alertRuleEvalState, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, uuid::text, rule_type, threshold, model_output, stale_days, condition_met, crossings
		FROM dw_item_alert_rules WHERE item_id = $1 FOR UPDATE
	`, itemID)
	if err != nil {
		return nil, fmt.Errorf("load rules for eval: %w", err)
	}
	defer rows.Close()
	var rules []alertRuleEvalState
	for rows.Next() {
		var r alertRuleEvalState
		if err := rows.Scan(&r.id, &r.uuid, &r.ruleType, &r.threshold, &r.modelOutput, &r.staleDays, &r.conditionMet, &r.crossings); err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

func applyAlertRuleEvalTx(ctx context.Context, tx pgx.Tx, itemID int64, itemUUID string, r alertRuleEvalState, ev AlertEvent, now time.Time) ([]AlertDeliveryJob, error) {
	met, evaluated := evaluateOneRule(r.ruleType, r.threshold, r.modelOutput, r.staleDays, ev)
	if !evaluated || met == r.conditionMet {
		return nil, nil
	}
	newCrossings := r.crossings
	if met {
		newCrossings++
	}
	if _, err := tx.Exec(ctx, `
		UPDATE dw_item_alert_rules SET condition_met = $2, crossings = $3, updated_at = $4 WHERE id = $1
	`, r.id, met, newCrossings, now); err != nil {
		return nil, err
	}
	if !met {
		return nil, nil
	}
	return recordDeliveriesTx(ctx, tx, itemID, itemUUID, r.id, r.uuid, r.ruleType, newCrossings, now)
}

func evaluateOneRule(ruleType string, threshold *float64, modelOutput *string, staleDays *int, ev AlertEvent) (bool, bool) {
	switch ruleType {
	case AlertRuleTargetReached:
		if ev.TargetReached {
			return true, true
		}
		return false, false
	case AlertRuleDeadlineProbabilityBelow:
		if ev.DeadlineProbability == nil || threshold == nil {
			return false, false
		}
		return *ev.DeadlineProbability < *threshold, true
	case AlertRuleForecastMovedInsideTarget:
		if ev.MovedInsideTarget == nil {
			return false, false
		}
		return *ev.MovedInsideTarget, true
	case AlertRuleModelRangeAbove:
		if ev.ModelRun == nil || threshold == nil || modelOutput == nil {
			return false, false
		}
		p95, ok := extractModelP95(ev.ModelRun.Quantities, *modelOutput)
		if !ok {
			return false, false
		}
		return p95 > *threshold, true
	case AlertRuleEstimateStale:
		if ev.EstimateAgeDays == nil || staleDays == nil {
			return false, false
		}
		return *ev.EstimateAgeDays >= *staleDays, true
	default:
		return false, false
	}
}

func extractModelP95(quantities json.RawMessage, outputName string) (float64, bool) {
	if len(quantities) == 0 {
		return 0, false
	}
	var list []struct {
		Name    string `json:"name"`
		Summary *struct {
			Percentiles struct {
				P95 float64 `json:"p95"`
			} `json:"percentiles"`
		} `json:"summary"`
	}
	if json.Unmarshal(quantities, &list) != nil {
		return 0, false
	}
	for _, q := range list {
		if q.Name == outputName && q.Summary != nil {
			return q.Summary.Percentiles.P95, true
		}
	}
	return 0, false
}

func recordDeliveriesTx(ctx context.Context, tx pgx.Tx, itemID int64, itemUUID string, ruleID int64, ruleUUID, ruleType string, crossing int, now time.Time) ([]AlertDeliveryJob, error) {
	whJobs, err := insertWebhookDeliveriesTx(ctx, tx, itemID, itemUUID, ruleID, ruleUUID, ruleType, crossing, now)
	if err != nil {
		return nil, err
	}
	emailJobs, err := insertEmailDeliveriesTx(ctx, tx, itemID, itemUUID, ruleID, ruleUUID, ruleType, crossing, now)
	if err != nil {
		return nil, err
	}
	return append(whJobs, emailJobs...), nil
}

func insertWebhookDeliveriesTx(ctx context.Context, tx pgx.Tx, itemID int64, itemUUID string, ruleID int64, ruleUUID, ruleType string, crossing int, now time.Time) ([]AlertDeliveryJob, error) {
	type whRef struct {
		id       int64
		kind     string
		endpoint string
		secret   string
	}
	whRows, err := tx.Query(ctx, `SELECT id, kind, endpoint, signing_secret FROM dw_item_alert_webhooks WHERE item_id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	var whs []whRef
	for whRows.Next() {
		var w whRef
		if err := whRows.Scan(&w.id, &w.kind, &w.endpoint, &w.secret); err != nil {
			whRows.Close()
			return nil, err
		}
		whs = append(whs, w)
	}
	whRows.Close()
	jobs := make([]AlertDeliveryJob, 0, len(whs))
	for _, w := range whs {
		channel := AlertChannelWebhook
		if w.kind == AlertDestSlack {
			channel = AlertChannelSlack
		}
		delivUUID := uuid.NewString()
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_item_alert_deliveries (uuid, item_id, rule_id, rule_type, crossing, channel, webhook_id, outcome, attempts, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', 0, $8, $8)
		`, delivUUID, itemID, ruleID, ruleType, crossing, channel, w.id, now); err != nil {
			return nil, err
		}
		jobs = append(jobs, AlertDeliveryJob{
			DeliveryUUID:  delivUUID,
			ItemUUID:      itemUUID,
			RuleUUID:      ruleUUID,
			RuleType:      ruleType,
			Crossing:      crossing,
			Channel:       channel,
			Endpoint:      w.endpoint,
			SigningSecret: w.secret,
			OccurredAt:    now,
		})
	}
	return jobs, nil
}

func insertEmailDeliveriesTx(ctx context.Context, tx pgx.Tx, itemID int64, itemUUID string, ruleID int64, ruleUUID, ruleType string, crossing int, now time.Time) ([]AlertDeliveryJob, error) {
	rows, err := tx.Query(ctx, `SELECT id, email FROM dw_item_alert_subscriptions WHERE item_id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	type subscriber struct {
		ID    int64
		Email string
	}
	subscribers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[subscriber])
	if err != nil {
		return nil, fmt.Errorf("load alert subscribers: %w", err)
	}
	jobs := make([]AlertDeliveryJob, 0, len(subscribers))
	for _, sub := range subscribers {
		delivUUID := uuid.NewString()
		if _, err := tx.Exec(ctx, `
			INSERT INTO dw_item_alert_deliveries (uuid, item_id, rule_id, rule_type, crossing, channel, webhook_id, subscription_id, outcome, attempts, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, 'email', NULL, $6, 'pending', 0, $7, $7)
		`, delivUUID, itemID, ruleID, ruleType, crossing, sub.ID, now); err != nil {
			return nil, err
		}
		jobs = append(jobs, AlertDeliveryJob{
			DeliveryUUID:   delivUUID,
			ItemUUID:       itemUUID,
			RuleUUID:       ruleUUID,
			RuleType:       ruleType,
			Crossing:       crossing,
			Channel:        AlertChannelEmail,
			RecipientEmail: sub.Email,
			OccurredAt:     now,
		})
	}
	return jobs, nil
}
