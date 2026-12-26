package items

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	Prerequisites []string
	Target        *ItemRecord // nil when the item expired or was deleted
	planPartGrant
	linkItemID *int64
}

// planPartGrant records why a plan may open a part: through a link, or because the plan's owner owns it.
type planPartGrant struct {
	LinkID  *int64
	ViaLink bool
}

// readableBy reports whether the stored grant still covers the part. A part added through a link stops
// being readable when that link is revoked, even if the plan's owner owns the item.
func (r planPartRecord) readableBy(planOwner *string, account *AccountIdentity) bool {
	if r.Target == nil {
		return false
	}
	if r.linkItemID != nil && *r.linkItemID == r.Target.ID {
		return true
	}
	return accountOwns(account, *r.Target) || (!r.ViaLink && ownedBy(r.Target, planOwner))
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

func (s *Store) readPlanDTO(ctx context.Context, itemID int64, now time.Time) (*PlanDTO, error) {
	p, err := s.loadPlanRow(ctx, itemID)
	if err != nil {
		return nil, err
	}
	recs, err := loadPlanPartRecords(ctx, s.pool, p.ID, nil, now)
	if err != nil {
		return nil, err
	}
	parts := make([]PlanPartDTO, 0, len(recs))
	for _, r := range recs {
		parts = append(parts, PlanPartDTO{
			ItemUUID:      r.ItemUUID,
			Required:      r.Required,
			Prerequisites: r.Prerequisites,
			Missing:       r.Target == nil,
		})
	}
	return &PlanDTO{Name: p.Name, Revision: p.Revision, Deadline: formatTimePtr(p.Deadline), Parts: parts}, nil
}

type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// loadPlanPartRecords loads the plan's parts, or only onlyPart when it is set.
func loadPlanPartRecords(ctx context.Context, q rowsQuerier, planID int64, onlyPart *string, now time.Time) ([]planPartRecord, error) {
	rows, err := q.Query(ctx, `
		SELECT p.part_item_uuid::text, p.required, p.part_link_id, p.via_link OR p.part_link_id IS NOT NULL, l.item_id,
		       i.id, i.kind, i.owner_principal_id, i.name, i.revision, i.idle_expiry_seconds, i.created_at, i.updated_at, i.expires_at
		FROM dw_plan_parts p
		LEFT JOIN dw_items i ON i.uuid = p.part_item_uuid AND (i.expires_at IS NULL OR i.expires_at > $3)
		LEFT JOIN dw_item_links l ON l.id = p.part_link_id
		WHERE p.plan_id = $1 AND ($2::uuid IS NULL OR p.part_item_uuid = $2::uuid)
		ORDER BY p.part_order ASC, p.id ASC
	`, planID, onlyPart, now)
	if err != nil {
		return nil, fmt.Errorf("load plan parts: %w", err)
	}
	parts, err := pgx.CollectRows(rows, scanPlanPart)
	if err != nil {
		return nil, fmt.Errorf("scan plan parts: %w", err)
	}
	deps, err := loadPlanDeps(ctx, q, planID)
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

func scanPlanPart(row pgx.CollectableRow) (planPartRecord, error) {
	part := planPartRecord{Prerequisites: make([]string, 0)}
	var id, revision *int64
	var kind, owner, name *string
	var expiry *int
	var created, updated, expires *time.Time
	if err := row.Scan(&part.ItemUUID, &part.Required, &part.LinkID, &part.ViaLink, &part.linkItemID,
		&id, &kind, &owner, &name, &revision, &expiry, &created, &updated, &expires); err != nil {
		return planPartRecord{}, err
	}
	if id != nil {
		part.Target = &ItemRecord{
			ID: *id, UUID: part.ItemUUID, Kind: *kind, OwnerPrincipalID: owner, Name: name, Revision: *revision,
			IdleExpirySeconds: *expiry, CreatedAt: *created, UpdatedAt: *updated, ExpiresAt: expires,
		}
	}
	return part, nil
}

// PlanPart returns a current part of the plan item, provided its stored grant is still valid.
func (s *Store) PlanPart(ctx context.Context, planItem ItemRecord, account *AccountIdentity, partUUID string, now time.Time) (ItemRecord, error) {
	if err := validateUUID(partUUID, "item"); err != nil {
		return ItemRecord{}, err
	}
	plan, err := s.loadPlanRow(ctx, planItem.ID)
	if err != nil {
		return ItemRecord{}, err
	}
	parts, err := loadPlanPartRecords(ctx, s.pool, plan.ID, &partUUID, now)
	if err != nil {
		return ItemRecord{}, err
	}
	if len(parts) == 0 || parts[0].Target == nil {
		return ItemRecord{}, newProblem(404, CodeNotFound, "Not found", "Item is not in this plan or has expired.")
	}
	if !parts[0].readableBy(planItem.OwnerPrincipalID, account) {
		return ItemRecord{}, newProblem(403, CodeLinkRefused, "Access refused", "The link to this plan part was revoked.")
	}
	return *parts[0].Target, nil
}

func loadPlanDeps(ctx context.Context, q rowsQuerier, planID int64) (map[string][]string, error) {
	rows, err := q.Query(ctx, `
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
	if deadline != nil {
		if err := validateMeasurementTime(*deadline, "deadline"); err != nil {
			return err
		}
	}
	if err := validatePlanUpdateGraph(req.Parts); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockItemTx(ctx, tx, access.ItemID); err != nil {
			return err
		}
		planID, err := lockAndCheckPlanRevTx(ctx, tx, access.ItemID, req.ExpectedRevision)
		if err != nil {
			return err
		}
		grants, err := authorizePlanPartsTx(ctx, tx, access, planID, req.Parts, now)
		if err != nil {
			return err
		}
		if err := replacePlanPartsTx(ctx, tx, access.ItemID, planID, req.Parts, grants, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE dw_plans SET revision = revision + 1, deadline = $2, updated_at = $3 WHERE id = $1`, planID, deadline, now); err != nil {
			return fmt.Errorf("bump plan revision: %w", err)
		}
		return touchItemTx(ctx, tx, access.ItemID, now)
	})
}

// validatePlanUpdateGraph normalizes part UUIDs to lower case and rejects duplicates, unknown prerequisites, and cycles.
func validatePlanUpdateGraph(parts []PlanUpdatePartRequest) error {
	if len(parts) > 100 {
		return newProblem(400, CodeInvalid, "Too many plan parts", "A plan supports at most 100 parts.")
	}
	byID := make(map[string]PlanUpdatePartRequest, len(parts))
	for i := range parts {
		parts[i].ItemUUID = strings.ToLower(parts[i].ItemUUID)
		for j, pre := range parts[i].Prerequisites {
			parts[i].Prerequisites[j] = strings.ToLower(pre)
		}
	}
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

// authorizePlanPartsTx decides the grant of every requested part. A part already in the plan keeps its stored
// grant while that is valid (or if its item has expired or been deleted, so the plan remains editable while the
// forecast reports that part as missing). A new part needs its own link token or the signed-in caller's ownership:
// holding the plan's link never opens the plan owner's other items.
func authorizePlanPartsTx(ctx context.Context, tx pgx.Tx, access AccessContext, planID int64, parts []PlanUpdatePartRequest, now time.Time) (map[string]planPartGrant, error) {
	stored, err := loadPlanPartRecords(ctx, tx, planID, nil, now)
	if err != nil {
		return nil, err
	}
	current := make(map[string]planPartRecord, len(stored))
	for _, rec := range stored {
		current[rec.ItemUUID] = rec
	}
	targets, err := loadItemsByUUIDTx(ctx, tx, parts, now)
	if err != nil {
		return nil, err
	}
	links, err := loadPartTokensTx(ctx, tx, parts)
	if err != nil {
		return nil, err
	}
	grants := make(map[string]planPartGrant, len(parts))
	for _, part := range parts {
		rec, inPlan := current[part.ItemUUID]
		target, ok := targets[part.ItemUUID]
		if !ok {
			if !inPlan {
				return nil, newProblem(404, CodeNotFound, "Not found", "A plan part is not available or has expired.")
			}
			if part.LinkToken != "" {
				if _, tokenFound := links[HashToken(part.LinkToken)]; tokenFound {
					return nil, newProblem(403, CodeLinkRefused, "Access refused", "The link token does not open this plan part.")
				}
			}
			grants[part.ItemUUID] = rec.planPartGrant
			continue
		}
		if part.LinkToken != "" {
			link, linkOK := links[HashToken(part.LinkToken)]
			if !linkOK || link.ItemID != target.ID {
				return nil, newProblem(403, CodeLinkRefused, "Access refused", "The link token does not open this plan part.")
			}
			grants[part.ItemUUID] = planPartGrant{LinkID: &link.ID, ViaLink: true}
			continue
		}
		switch {
		case inPlan && rec.readableBy(access.OwnerUserID, nil):
			grants[part.ItemUUID] = rec.planPartGrant
		case accountOwns(access.Account, target):
			grants[part.ItemUUID] = planPartGrant{}
		default:
			return nil, newProblem(403, CodeLinkRefused, "Access refused", "You do not have access to a linked plan part.")
		}
	}
	return grants, nil
}

func isNotFoundProblem(err error) bool {
	var prob *ProblemError
	return errors.As(err, &prob) && prob.Status == 404
}

func loadItemsByUUIDTx(ctx context.Context, tx pgx.Tx, parts []PlanUpdatePartRequest, now time.Time) (map[string]ItemRecord, error) {
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		ids = append(ids, part.ItemUUID)
	}
	rows, err := tx.Query(ctx, `
		SELECT id, uuid::text, owner_principal_id FROM dw_items WHERE uuid = ANY($1::uuid[]) AND (expires_at IS NULL OR expires_at > $2)
	`, ids, now)
	if err != nil {
		return nil, fmt.Errorf("load plan part items: %w", err)
	}
	defer rows.Close()
	out := make(map[string]ItemRecord, len(parts))
	for rows.Next() {
		var rec ItemRecord
		if err := rows.Scan(&rec.ID, &rec.UUID, &rec.OwnerPrincipalID); err != nil {
			return nil, fmt.Errorf("scan plan part item: %w", err)
		}
		out[rec.UUID] = rec
	}
	return out, rows.Err()
}

func loadPartTokensTx(ctx context.Context, tx pgx.Tx, parts []PlanUpdatePartRequest) (map[string]LinkRecord, error) {
	tokens := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.LinkToken != "" {
			tokens = append(tokens, part.LinkToken)
		}
	}
	return loadLinksByTokenTx(ctx, tx, tokens)
}

// loadLinksByTokenTx resolves raw link tokens in one query, keyed by token hash. Unknown tokens are left out.
func loadLinksByTokenTx(ctx context.Context, tx pgx.Tx, tokens []string) (map[string]LinkRecord, error) {
	out := make(map[string]LinkRecord, len(tokens))
	if len(tokens) == 0 {
		return out, nil
	}
	hashes := make([]string, 0, len(tokens))
	for _, token := range tokens {
		hashes = append(hashes, HashToken(token))
	}
	rows, err := tx.Query(ctx, `
		SELECT l.id, l.item_id, l.token_hash, i.uuid::text
		FROM dw_item_links l JOIN dw_items i ON i.id = l.item_id
		WHERE l.token_hash = ANY($1)
	`, hashes)
	if err != nil {
		return nil, fmt.Errorf("load links by token: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var link LinkRecord
		if err := rows.Scan(&link.ID, &link.ItemID, &link.TokenHash, &link.ItemUUID); err != nil {
			return nil, fmt.Errorf("scan link by token: %w", err)
		}
		out[link.TokenHash] = link
	}
	return out, rows.Err()
}

func ownedBy(target *ItemRecord, principalID *string) bool {
	return principalID != nil && *principalID != "" && target.OwnerPrincipalID != nil && *target.OwnerPrincipalID == *principalID
}

func accountOwns(account *AccountIdentity, target ItemRecord) bool {
	return account != nil && ownedBy(&target, &account.PrincipalID)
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

func replacePlanPartsTx(ctx context.Context, tx pgx.Tx, itemID, planID int64, parts []PlanUpdatePartRequest, grants map[string]planPartGrant, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM dw_plan_dependencies WHERE plan_id = $1`, planID); err != nil {
		return fmt.Errorf("clear plan deps: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM dw_plan_parts WHERE plan_id = $1`, planID); err != nil {
		return fmt.Errorf("clear plan parts: %w", err)
	}
	for i, part := range parts {
		if err := insertPlanPartTx(ctx, tx, itemID, planID, part, grants[part.ItemUUID], i, now); err != nil {
			return err
		}
	}
	return nil
}

func insertPlanPartTx(ctx context.Context, tx pgx.Tx, itemID, planID int64, part PlanUpdatePartRequest, grant planPartGrant, order int, now time.Time) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO dw_plan_parts (uuid, item_id, plan_id, part_item_uuid, part_link_id, via_link, required, part_order, created_at)
		VALUES ($1, $2, $3, $4::uuid, $5, $6, $7, $8, $9)
	`, uuid.NewString(), itemID, planID, part.ItemUUID, grant.LinkID, grant.ViaLink, part.Required, order, now); err != nil {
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

// maxNestedPlans bounds how many distinct sub-plans one plan forecast follows, whatever their nesting.
const maxNestedPlans = 20

// planForecastInput holds everything a plan forecast depends on; hash identifies it for caching.
type planForecastInput struct {
	plan     planRow
	itemID   int64
	now      time.Time
	parts    []forecast.PlanPart
	subPlans map[int]*planForecastInput // by index in parts
	hash     string
}

// planWalk follows nested plans once each and stops at cycles.
type planWalk struct {
	active map[int64]bool
	loaded map[int64]*planForecastInput
}

// gatherPlanForecast gathers the plan's parts, nested plans included, without simulating anything.
func (s *Store) gatherPlanForecast(ctx context.Context, access AccessContext, now time.Time) (*planForecastInput, error) {
	walk := &planWalk{active: map[int64]bool{}, loaded: map[int64]*planForecastInput{}}
	return s.loadPlanForecastInput(ctx, access, walk, now)
}

func (s *Store) loadPlanForecastInput(ctx context.Context, access AccessContext, walk *planWalk, now time.Time) (*planForecastInput, error) {
	p, err := s.loadPlanRow(ctx, access.ItemID)
	if err != nil {
		return nil, err
	}
	records, err := loadPlanPartRecords(ctx, s.pool, p.ID, nil, now)
	if err != nil {
		return nil, err
	}
	in := &planForecastInput{
		plan: p, itemID: access.ItemID, now: now.UTC(),
		parts:    make([]forecast.PlanPart, 0, len(records)),
		subPlans: map[int]*planForecastInput{},
	}
	walk.active[access.ItemID] = true
	defer delete(walk.active, access.ItemID)
	walk.loaded[access.ItemID] = in

	h := sha256.New()
	// Remaining time shrinks as days pass, so a stored forecast is good for its UTC day at most and
	// never outlives the deadline it reports a chance for.
	deadlinePassed := p.Deadline != nil && !p.Deadline.After(in.now)
	_, _ = fmt.Fprintf(h, "rev=%d|deadline=%s:%t|day=%s|", p.Revision, formatTimePtr(p.Deadline), deadlinePassed, in.now.Format(time.DateOnly))
	for i, rec := range records {
		part, sig, sub, err := s.resolvePlanPart(ctx, access, rec, walk, now)
		if err != nil {
			return nil, err
		}
		if sub != nil {
			in.subPlans[i] = sub
		}
		in.parts = append(in.parts, part)
		_, _ = fmt.Fprintf(h, "part=%s|req=%t|prereqs=%v|%s|", rec.ItemUUID, rec.Required, rec.Prerequisites, sig)
	}
	in.hash = hex.EncodeToString(h.Sum(nil))
	return in, nil
}

// resolvePlanPart leaves a part without duration, which the forecast reports as missing, when it expired,
// its link was revoked, or it is a plan that cannot be followed.
func (s *Store) resolvePlanPart(ctx context.Context, access AccessContext, rec planPartRecord, walk *planWalk, now time.Time) (forecast.PlanPart, string, *planForecastInput, error) {
	part := forecast.PlanPart{UUID: rec.ItemUUID, Required: rec.Required, Prerequisites: rec.Prerequisites}
	if rec.Target == nil {
		return part, "missing=expired", nil, nil
	}
	if !rec.readableBy(access.OwnerUserID, access.Account) {
		return part, "missing=revoked", nil, nil
	}
	part.Name = derefString(rec.Target.Name)
	switch rec.Target.Kind {
	case KindMeasurementProject:
		resolved, sig, err := s.resolveMeasurementPlanPart(ctx, part, rec.Target.ID, now)
		return resolved, fmt.Sprintf("itemRev=%d|%s", rec.Target.Revision, sig), nil, err
	case KindPlan:
		sub, err := s.loadSubPlanInput(ctx, *rec.Target, walk, now)
		if err != nil || sub == nil {
			return part, "missing=nested", nil, err
		}
		return part, "subplan=" + sub.hash, sub, nil
	default:
		return part, "kind=" + rec.Target.Kind, nil, nil
	}
}

func (s *Store) loadSubPlanInput(ctx context.Context, target ItemRecord, walk *planWalk, now time.Time) (*planForecastInput, error) {
	if walk.active[target.ID] {
		return nil, nil
	}
	if in, ok := walk.loaded[target.ID]; ok {
		return in, nil
	}
	if len(walk.loaded) > maxNestedPlans {
		return nil, nil
	}
	return s.loadPlanForecastInput(ctx, AccessContext{ItemID: target.ID, OwnerUserID: target.OwnerPrincipalID}, walk, now)
}

// cachedPlanForecast returns the stored forecast when nothing it depends on has changed.
func (s *Store) cachedPlanForecast(ctx context.Context, in *planForecastInput) (PlanForecastDTO, bool) {
	prev, ok := s.loadLatestStoredPlanForecast(ctx, in.plan.ID)
	return prev.PlanForecastDTO, ok && prev.Revision == in.plan.Revision && prev.InputHash == in.hash
}

// computePlanForecast simulates the plan and stores the result as its latest forecast.
func (s *Store) computePlanForecast(ctx context.Context, in *planForecastInput) (PlanForecastDTO, error) {
	if cached, ok := s.cachedPlanForecast(ctx, in); ok {
		return cached, nil
	}
	res, err := in.simulate(ctx, map[*planForecastInput]forecast.PlanForecastResult{})
	if err != nil {
		return PlanForecastDTO{}, translateForecastErr(err)
	}
	prevMedian := ""
	if prev, ok := s.loadLatestStoredPlanForecast(ctx, in.plan.ID); ok {
		prevMedian = prev.Median
	}
	out := buildPlanForecastDTO(in.plan.Revision, res, prevMedian)
	raw, err := json.Marshal(storedPlanForecast{PlanForecastDTO: out, InputHash: in.hash})
	if err != nil {
		return PlanForecastDTO{}, fmt.Errorf("marshal plan forecast: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO dw_plan_forecast_runs (uuid, item_id, plan_id, revision, as_of, result_json, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $5)
	`, uuid.NewString(), in.itemID, in.plan.ID, in.plan.Revision, in.now, raw); err != nil {
		return PlanForecastDTO{}, fmt.Errorf("insert plan forecast run: %w", err)
	}
	return out, nil
}

// simulate runs nested plans first and feeds each result into its part. done shares results between parents.
func (in *planForecastInput) simulate(ctx context.Context, done map[*planForecastInput]forecast.PlanForecastResult) (forecast.PlanForecastResult, error) {
	if res, ok := done[in]; ok {
		return res, nil
	}
	parts := slices.Clone(in.parts)
	for i := range parts {
		sub, ok := in.subPlans[i]
		if !ok {
			continue
		}
		res, err := sub.simulate(ctx, done)
		if err != nil {
			return forecast.PlanForecastResult{}, err
		}
		applySubPlanResult(&parts[i], res, in.now)
	}
	horizon := in.now.AddDate(0, 0, forecast.MaxHorizonDays)
	if in.plan.Deadline != nil && in.plan.Deadline.After(horizon) {
		horizon = in.plan.Deadline.UTC()
	}
	res, err := forecast.RunPlanForecastContext(ctx, forecast.PlanInput{
		AsOf:        in.now,
		Horizon:     horizon,
		Deadline:    in.plan.Deadline,
		Seed:        in.plan.Revision,
		Simulations: forecast.DefaultSimulations,
		Parts:       parts,
	})
	if err == nil {
		done[in] = res
	}
	return res, err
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

	run, found, err := s.GetLatestForecastRun(ctx, itemID)
	if err != nil {
		return forecast.PlanPart{}, "", err
	}
	if found {
		// Never treat an active/reopened project as completed solely from an older forecast run.
		neverFrac := extractNeverFraction(run)
		dur, hasDur := durationRangeFromForecastRun(run, now)
		if hasDur {
			part.DurationDays = &dur
		}
		part.NeverFraction = neverFrac
		if hasDur || neverFrac >= 1.0 {
			overdue := isForecastRunOverdue(run, now)
			return part, fmt.Sprintf("fc=%s:%s:st=%s:nf=%.4f:od=%t", run.ForecastRunUUID, run.GeneratedAt, proj.Status, neverFrac, overdue), nil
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
		dur := remainingDurationForUnfinishedWindow(lowDate, lowDate.Add(highDate.Sub(lowDate)/2), highDate, now)
		part.DurationDays = &dur
		overdue := !highDate.UTC().After(now.UTC())
		return part, fmt.Sprintf("est=%s:%s:%s:od=%t", estUUID, lowDate.UTC().Format(time.RFC3339Nano), highDate.UTC().Format(time.RFC3339Nano), overdue), nil
	}
	return part, "none", nil
}

// remainingDurationForUnfinishedWindow converts a predicted [low, mode, high] completion window
// for an UNFINISHED part into remaining days from now. Overdue unfinished parts (high <= now)
// are re-projected forward from now with positive remaining duration rather than clamped to 0.
func remainingDurationForUnfinishedWindow(low, mode, high, now time.Time) forecast.DurationRange {
	nowUTC := now.UTC()
	lowUTC := low.UTC()
	modeUTC := mode.UTC()
	highUTC := high.UTC()
	if highUTC.Before(lowUTC) {
		highUTC = lowUTC
	}
	if modeUTC.Before(lowUTC) {
		modeUTC = lowUTC
	}
	if modeUTC.After(highUTC) {
		modeUTC = highUTC
	}

	// Completely overdue unfinished part: re-forecast forward from now using at least its uncertainty span.
	if !highUTC.After(nowUTC) {
		origSpan := max(1.0, highUTC.Sub(lowUTC).Hours()/24)
		overdueDays := max(0.0, nowUTC.Sub(highUTC).Hours()/24)
		minDays := max(0.5, origSpan*0.25)
		modeDays := max(minDays, max(1.0, origSpan))
		maxDays := max(modeDays, origSpan*2.0+min(overdueDays, origSpan))
		return forecast.DurationRange{Min: minDays, Mode: modeDays, Max: maxDays}
	}

	minDays := max(0.0, lowUTC.Sub(nowUTC).Hours()/24)
	maxDays := max(minDays, highUTC.Sub(nowUTC).Hours()/24)
	var modeDays float64
	if modeUTC.After(nowUTC) {
		modeDays = modeUTC.Sub(nowUTC).Hours() / 24
	} else {
		// Already past median while still unfinished: remaining time is skewed toward the remaining tail.
		modeDays = maxDays * 0.5
	}
	modeDays = min(max(modeDays, minDays), maxDays)
	if maxDays <= 0 {
		return forecast.DurationRange{Min: 0.5, Mode: 1.0, Max: 2.0}
	}
	return forecast.DurationRange{Min: minDays, Mode: modeDays, Max: maxDays}
}

func extractNeverFraction(run ForecastRunDTO) float64 {
	if len(run.Counter) > 0 {
		var counter ForecastCounterDTO
		if json.Unmarshal(run.Counter, &counter) == nil {
			hist := counter.Detail.ArrivalHistogram
			total := hist.NeverCount
			for _, b := range hist.Bins {
				total += b.Count
			}
			if total == 0 {
				total = run.SampleCount
			}
			if total > 0 && hist.NeverCount > 0 {
				return min(1.0, max(0.0, float64(hist.NeverCount)/float64(total)))
			}
		}
	}
	if run.Status == forecast.StatusStalled {
		return 1.0
	}
	return 0
}

func isForecastRunOverdue(run ForecastRunDTO, now time.Time) bool {
	if len(run.Counter) > 0 {
		var counter ForecastCounterDTO
		if json.Unmarshal(run.Counter, &counter) == nil && counter.CompletionInterval != nil {
			return !counter.CompletionInterval.Upper.UTC().After(now.UTC())
		}
	}
	if p90, err := parseTimeRFC3339(run.Percentiles["p90"]); err == nil {
		return !p90.After(now.UTC())
	}
	if p50, err := parseTimeRFC3339(run.Percentiles["p50"]); err == nil {
		return !p50.After(now.UTC())
	}
	return false
}

func durationRangeFromForecastRun(run ForecastRunDTO, now time.Time) (forecast.DurationRange, bool) {
	if p50Raw := run.Percentiles["p50"]; p50Raw != "" {
		if p50, err := parseTimeRFC3339(p50Raw); err == nil {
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
			return remainingDurationForUnfinishedWindow(low, p50, high, now), true
		}
	}
	// If p50 is missing (e.g. >50% never finish), extract finite range from arrival histogram bins if any exist.
	if len(run.Counter) > 0 {
		var counter ForecastCounterDTO
		if json.Unmarshal(run.Counter, &counter) == nil {
			bins := counter.Detail.ArrivalHistogram.Bins
			var firstStart, lastEnd time.Time
			totalFinite := 0
			for _, b := range bins {
				if b.Count > 0 {
					if firstStart.IsZero() {
						firstStart = b.Start.UTC()
					}
					lastEnd = b.End.UTC()
					totalFinite += b.Count
				}
			}
			if totalFinite > 0 && !firstStart.IsZero() && !lastEnd.IsZero() {
				mid := firstStart.Add(lastEnd.Sub(firstStart) / 2)
				return remainingDurationForUnfinishedWindow(firstStart, mid, lastEnd, now), true
			}
		}
	}
	return forecast.DurationRange{}, false
}

func applySubPlanResult(part *forecast.PlanPart, res forecast.PlanForecastResult, now time.Time) {
	if res.RequiredParts > 0 && res.CompletedParts == res.RequiredParts {
		doneAt := res.ObservedProgress[len(res.ObservedProgress)-1].At
		part.CompletedAt = &doneAt
		return
	}
	part.NeverFraction = res.HorizonMissFraction
	if res.Percentiles.P50 == nil {
		return
	}
	low, high := *res.Percentiles.P50, *res.Percentiles.P50
	if res.CompletionInterval != nil {
		low, high = res.CompletionInterval.Lower, res.CompletionInterval.Upper
	}
	dur := remainingDurationForUnfinishedWindow(low, *res.Percentiles.P50, high, now)
	part.DurationDays = &dur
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
