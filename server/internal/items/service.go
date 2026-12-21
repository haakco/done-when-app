package items

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Service enforces Done When item access control, validation, forecasting, model runs, and alerts.
type Service struct {
	store      *Store
	forecaster Forecaster
	modelCalc  ModelCalculator
	now        func() time.Time
}

// NewService constructs a Service. forecaster and modelCalc may be nil until wired.
func NewService(store *Store, forecaster Forecaster, modelCalc ModelCalculator, nowFn func() time.Time) *Service {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		store:      store,
		forecaster: forecaster,
		modelCalc:  modelCalc,
		now:        nowFn,
	}
}

// Now returns the current UTC timestamp used by the service.
func (s *Service) Now() time.Time {
	return s.now().UTC()
}

// Store exposes the underlying persistence store for wiring/imports.
func (s *Service) Store() *Store {
	return s.store
}

// ResolveAccess authenticates an item operation from a link token and/or signed-in account.
func (s *Service) ResolveAccess(ctx context.Context, linkToken string, account *AccountIdentity, itemQueryUUID string, requireWrite bool) (AccessContext, error) {
	now := s.Now()
	if linkToken != "" {
		link, item, err := s.store.GetLinkByTokenHash(ctx, HashToken(linkToken), now)
		if err != nil {
			return AccessContext{}, err
		}
		return s.resolveLinkAccess(ctx, link, item, account, itemQueryUUID, requireWrite, now)
	}
	if account == nil || account.PrincipalID == "" {
		return AccessContext{}, newProblem(401, CodeSignInRequired, "Sign in required", "Present a link token or sign in.")
	}
	if itemQueryUUID == "" {
		return AccessContext{}, newProblem(400, CodeInvalid, "Item required", "Provide the item UUID query parameter.")
	}
	item, err := s.store.GetItemByUUID(ctx, itemQueryUUID, now)
	if err != nil {
		return AccessContext{}, err
	}
	if item.OwnerPrincipalID == nil || *item.OwnerPrincipalID != account.PrincipalID {
		return AccessContext{}, newProblem(403, CodeLinkRefused, "Access refused", "You do not own this item.")
	}
	return AccessContext{
		ItemID:      item.ID,
		ItemUUID:    item.UUID,
		Kind:        item.Kind,
		Role:        RoleOwner,
		Ownership:   OwnershipYours,
		OwnerUserID: item.OwnerPrincipalID,
		Account:     account,
		IsReadOnly:  false,
	}, nil
}

func (s *Service) resolveLinkAccess(ctx context.Context, link LinkRecord, item ItemRecord, account *AccountIdentity, itemQueryUUID string, requireWrite bool, now time.Time) (AccessContext, error) {
	target := item
	role := link.LinkRole
	if itemQueryUUID != "" && itemQueryUUID != item.UUID {
		if item.Kind != KindLinkCollection {
			return AccessContext{}, newProblem(403, CodeLinkRefused, "Wrong item", "This link does not open the requested item.")
		}
		child, err := s.store.CollectionContainsItem(ctx, item.ID, itemQueryUUID, now)
		if err != nil {
			return AccessContext{}, err
		}
		if requireWrite {
			return AccessContext{}, newProblem(403, CodeReadOnlyLink, "Read-only access", "A dashboard link cannot modify a member item.")
		}
		target = child
		role = RoleShare
	}
	if requireWrite && role != RoleOwner {
		return AccessContext{}, newProblem(403, CodeReadOnlyLink, "Read-only link", "This share link cannot make changes.")
	}
	viaLinkID := link.ID
	return AccessContext{
		ItemID:      target.ID,
		ItemUUID:    target.UUID,
		Kind:        target.Kind,
		Role:        role,
		Ownership:   ownershipFor(target.OwnerPrincipalID, account),
		ViaLinkID:   &viaLinkID,
		OwnerUserID: target.OwnerPrincipalID,
		Account:     account,
		IsReadOnly:  role != RoleOwner,
	}, nil
}

func ownershipFor(ownerPrincipalID *string, account *AccountIdentity) string {
	if ownerPrincipalID == nil || *ownerPrincipalID == "" {
		return OwnershipUnowned
	}
	if account != nil && account.PrincipalID == *ownerPrincipalID {
		return OwnershipYours
	}
	return OwnershipOther
}

// CreateItem validates and creates an item of any supported kind.
func (s *Service) CreateItem(ctx context.Context, req CreateItemRequest, account *AccountIdentity) (ItemCreatedDTO, error) {
	if err := validateCreateItem(req); err != nil {
		return ItemCreatedDTO{}, err
	}
	var ownerID *string
	if account != nil && account.PrincipalID != "" {
		id := account.PrincipalID
		ownerID = &id
	}
	now := s.Now()
	created, err := s.store.CreateItem(ctx, req, ownerID, now)
	if err != nil {
		return ItemCreatedDTO{}, err
	}
	access := AccessContext{
		ItemID:      created.Item.ID,
		ItemUUID:    created.Item.UUID,
		Kind:        created.Item.Kind,
		Role:        RoleOwner,
		Ownership:   ownershipFor(created.Item.OwnerPrincipalID, account),
		OwnerUserID: created.Item.OwnerPrincipalID,
		Account:     account,
	}
	read, _, err := s.ReadItem(ctx, access)
	if err != nil {
		return ItemCreatedDTO{}, err
	}
	return ItemCreatedDTO{
		Item:       read,
		OwnerToken: created.OwnerToken,
		ShareToken: created.ShareToken,
	}, nil
}

func validateCreateItem(req CreateItemRequest) error {
	switch req.Kind {
	case KindMeasurementProject, KindLinkCollection, KindPlan, KindUncertaintyModel:
	default:
		return newProblem(400, CodeInvalid, "Invalid kind", "Unsupported item kind.")
	}
	if req.IdleExpirySeconds != nil {
		v := *req.IdleExpirySeconds
		if v < MinIdleExpirySeconds || v > MaxIdleExpirySeconds {
			return newProblem(400, CodeInvalid, "Invalid idleExpirySeconds", "Must be between 60 and 31536000 seconds.")
		}
	}
	if req.Kind == KindMeasurementProject && (req.MeasurementProject == nil || req.MeasurementProject.Name == "") {
		return newProblem(400, CodeInvalid, "Invalid measurement project", "measurementProject.name is required.")
	}
	if req.Kind == KindUncertaintyModel && (req.UncertaintyModel == nil || req.UncertaintyModel.Name == "") {
		return newProblem(400, CodeInvalid, "Invalid model", "uncertaintyModel.name is required.")
	}
	return nil
}

// ReadItem loads the full ItemReadDTO and computes a deterministic ETag.
func (s *Service) ReadItem(ctx context.Context, access AccessContext) (ItemReadDTO, string, error) {
	now := s.Now()
	rec, err := s.store.GetItemByID(ctx, access.ItemID, now)
	if err != nil {
		return ItemReadDTO{}, "", err
	}
	dto := ItemReadDTO{
		Item: ItemDTO{
			ItemUUID:          rec.UUID,
			Kind:              rec.Kind,
			Role:              access.Role,
			Ownership:         ownershipFor(rec.OwnerPrincipalID, access.Account),
			Version:           rec.Revision,
			IdleExpirySeconds: rec.IdleExpirySeconds,
			UpdatedAt:         rec.UpdatedAt.UTC().Format(time.RFC3339Nano),
			ExpiresAt:         rec.ExpiresAt.UTC().Format(time.RFC3339Nano),
		},
	}
	if access.Role == RoleOwner {
		links, err := s.store.ListLinks(ctx, rec.ID)
		if err != nil {
			return ItemReadDTO{}, "", err
		}
		dto.Links = links
	}
	if err := s.populateKindRead(ctx, rec, &dto, now); err != nil {
		return ItemReadDTO{}, "", err
	}
	return dto, computeETag(dto), nil
}

func (s *Service) populateKindRead(ctx context.Context, rec ItemRecord, dto *ItemReadDTO, now time.Time) error {
	switch rec.Kind {
	case KindMeasurementProject:
		proj, est, runs, prog, err := s.store.readMeasurementView(ctx, rec.ID, now)
		if err != nil {
			return err
		}
		dto.MeasurementProject = proj
		dto.Estimates = est
		dto.MeasurementRuns = runs
		dto.CounterProgress = prog
	case KindLinkCollection:
		entries, err := s.store.ListCollectionEntries(ctx, rec.ID, now)
		if err != nil {
			return err
		}
		dto.LinkCollection = &LinkCollectionDTO{Name: derefString(rec.Name), Entries: entries}
	case KindPlan:
		plan, err := s.store.readPlanDTO(ctx, rec.ID)
		if err != nil {
			return err
		}
		dto.Plan = plan
	case KindUncertaintyModel:
		model, preview, err := s.store.readModelView(ctx, rec.ID)
		if err != nil {
			return err
		}
		dto.UncertaintyModel = model
		dto.ModelPreview = preview
	}
	return nil
}

// ListMyItems lists the signed-in user's owned live items.
func (s *Service) ListMyItems(ctx context.Context, account *AccountIdentity) (ItemListDTO, error) {
	if account == nil || account.PrincipalID == "" {
		return ItemListDTO{}, newProblem(401, CodeSignInRequired, "Sign in required", "Sign in to list your items.")
	}
	list, err := s.store.ListOwnedItems(ctx, account.PrincipalID, s.Now())
	if err != nil {
		return ItemListDTO{}, err
	}
	return ItemListDTO{Items: list}, nil
}

// ClaimItem claims an unowned item using its owner link into the signed-in account.
func (s *Service) ClaimItem(ctx context.Context, linkToken string, account *AccountIdentity, itemQueryUUID string) (ItemReadDTO, error) {
	if account == nil || account.PrincipalID == "" {
		return ItemReadDTO{}, newProblem(401, CodeSignInRequired, "Sign in required", "Sign in to claim an item.")
	}
	if linkToken == "" {
		return ItemReadDTO{}, newProblem(400, CodeInvalid, "Owner link required", "Provide the item's owner link token.")
	}
	now := s.Now()
	link, item, err := s.store.GetLinkByTokenHash(ctx, HashToken(linkToken), now)
	if err != nil {
		return ItemReadDTO{}, err
	}
	if link.LinkRole != RoleOwner {
		return ItemReadDTO{}, newProblem(403, CodeReadOnlyLink, "Read-only link", "Only an owner link can claim an item.")
	}
	if itemQueryUUID != "" && itemQueryUUID != item.UUID {
		return ItemReadDTO{}, newProblem(403, CodeLinkRefused, "Wrong item", "Owner link does not match requested item.")
	}
	if err := s.store.ClaimItem(ctx, item.ID, account.PrincipalID, now); err != nil {
		return ItemReadDTO{}, err
	}
	access := AccessContext{
		ItemID:      item.ID,
		ItemUUID:    item.UUID,
		Kind:        item.Kind,
		Role:        RoleOwner,
		Ownership:   OwnershipYours,
		OwnerUserID: &account.PrincipalID,
		Account:     account,
	}
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

// UpdateSettings updates item settings and returns the refreshed ItemReadDTO.
func (s *Service) UpdateSettings(ctx context.Context, access AccessContext, req UpdateSettingsRequest) (ItemReadDTO, error) {
	if req.IdleExpirySeconds != nil {
		v := *req.IdleExpirySeconds
		if v < MinIdleExpirySeconds || v > MaxIdleExpirySeconds {
			return ItemReadDTO{}, newProblem(400, CodeInvalid, "Invalid idleExpirySeconds", "Must be between 60 and 31536000 seconds.")
		}
	}
	if err := s.store.UpdateItemSettings(ctx, access.ItemID, access.Kind, req, s.Now()); err != nil {
		return ItemReadDTO{}, err
	}
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

// AddCollectionEntry resolves the pasted token and appends it to a link_collection item.
func (s *Service) AddCollectionEntry(ctx context.Context, access AccessContext, rawToken string) (LinkCollectionEntryDTO, error) {
	if access.Kind != KindLinkCollection {
		return LinkCollectionEntryDTO{}, newProblem(400, CodeWrongKind, "Wrong item kind", "Entries apply only to dashboards.")
	}
	if strings.TrimSpace(rawToken) == "" {
		return LinkCollectionEntryDTO{}, newProblem(400, CodeInvalid, "Token required", "Paste a valid item link token.")
	}
	now := s.Now()
	targetLink, targetItem, err := s.store.GetLinkByTokenHash(ctx, HashToken(strings.TrimSpace(rawToken)), now)
	if err != nil {
		return LinkCollectionEntryDTO{}, err
	}
	if targetItem.Kind == KindLinkCollection {
		return LinkCollectionEntryDTO{}, newProblem(422, CodeNotCollectable, "Not collectable", "A dashboard cannot contain another dashboard.")
	}
	return s.store.AddCollectionEntry(ctx, access.ItemID, targetLink.ID, now)
}

// AddMeasurements inserts rows and evaluates target_reached alerts.
func (s *Service) AddMeasurements(ctx context.Context, access AccessContext, rows []MeasurementRowRequest) (MeasurementBulkResponseDTO, error) {
	now := s.Now()
	resp, err := s.store.AddMeasurements(ctx, access.ItemID, rows, now)
	if err != nil {
		return MeasurementBulkResponseDTO{}, err
	}
	if resp.CompletedTargetUUID != "" {
		_, _ = s.store.EvaluateAlerts(ctx, access.ItemID, AlertEvent{TargetReached: true}, now)
	}
	return resp, nil
}

// AddMeasurementsCSV parses a simple two-column CSV (observedAt,value) and inserts rows.
func (s *Service) AddMeasurementsCSV(ctx context.Context, access AccessContext, rawCSV string) (MeasurementBulkResponseDTO, error) {
	reader := csv.NewReader(strings.NewReader(rawCSV))
	var rows []MeasurementRowRequest
	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return MeasurementBulkResponseDTO{}, newProblem(400, CodeInvalid, "Invalid CSV", err.Error())
		}
		if len(rec) < 2 {
			continue
		}
		val, err := strconv.ParseFloat(strings.TrimSpace(rec[1]), 64)
		if err != nil {
			continue
		}
		rows = append(rows, MeasurementRowRequest{ObservedAt: strings.TrimSpace(rec[0]), Value: val})
	}
	return s.AddMeasurements(ctx, access, rows)
}

// RunForecast invokes the configured Forecaster, stores the result, and evaluates alert rules.
func (s *Service) RunForecast(ctx context.Context, access AccessContext, req RunForecastRequest) (ForecastRunDTO, error) {
	if s.forecaster == nil {
		return ForecastRunDTO{}, newProblem(503, "forecast_unavailable", "Forecaster unavailable", "No forecaster is configured.")
	}
	now := s.Now()
	in, projID, err := s.store.LoadForecastInput(ctx, access.ItemID, req, now)
	if err != nil {
		return ForecastRunDTO{}, err
	}
	run, err := s.forecaster.RunForecast(ctx, in)
	if err != nil {
		return ForecastRunDTO{}, err
	}
	stored, err := s.store.SaveForecastRun(ctx, access.ItemID, projID, run, in.ForecastFrom, now)
	if err != nil {
		return ForecastRunDTO{}, err
	}
	s.evaluateForecastAlerts(ctx, access.ItemID, stored, in.TargetDate, now)
	return stored, nil
}

func (s *Service) evaluateForecastAlerts(ctx context.Context, itemID int64, run ForecastRunDTO, targetDate *time.Time, now time.Time) {
	var parsed struct {
		DeadlineProbability *float64 `json:"deadlineProbability"`
		CompletionInterval  *struct {
			Upper string `json:"upper"`
		} `json:"completionInterval"`
	}
	if len(run.Counter) == 0 || json.Unmarshal(run.Counter, &parsed) != nil {
		return
	}
	ev := AlertEvent{DeadlineProbability: parsed.DeadlineProbability}
	if targetDate != nil && parsed.CompletionInterval != nil && parsed.CompletionInterval.Upper != "" {
		if upper, err := parseTimeRFC3339(parsed.CompletionInterval.Upper); err == nil {
			inside := !upper.After(*targetDate)
			ev.MovedInsideTarget = &inside
		}
	}
	_, _ = s.store.EvaluateAlerts(ctx, itemID, ev, now)
}

// CopyModel copies a model version into a brand-new uncertainty_model item.
func (s *Service) CopyModel(ctx context.Context, access AccessContext, req ModelCopyRequest) (ItemCreatedDTO, error) {
	src, err := s.store.loadModelRow(ctx, access.ItemID)
	if err != nil {
		return ItemCreatedDTO{}, err
	}
	verNum := req.VersionNumber
	if verNum <= 0 {
		verNum = src.LatestVersion
	}
	var quantities json.RawMessage
	var note string
	if verNum > 0 {
		ver, err := s.store.loadModelVersion(ctx, src.ID, verNum)
		if err != nil {
			return ItemCreatedDTO{}, err
		}
		quantities = ver.Quantities
		note = ver.Note
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Copy of " + src.Name
	}
	return s.CreateItem(ctx, CreateItemRequest{
		Kind: KindUncertaintyModel,
		UncertaintyModel: &CreateModelRequest{
			Name:        name,
			Description: src.Description,
			Quantities:  quantities,
			Note:        note,
		},
	}, access.Account)
}

// RunModel runs the uncertainty model calculator, persists the run, and evaluates model alert rules.
func (s *Service) RunModel(ctx context.Context, access AccessContext, req ModelRunRequest) (ModelRunDTO, error) {
	if s.modelCalc == nil {
		return ModelRunDTO{}, newProblem(503, "model_calc_unavailable", "Model calculator unavailable", "No model calculator is configured.")
	}
	now := s.Now()
	in, modelID, err := s.store.LoadModelCalcInput(ctx, access.ItemID, req.VersionNumber, req.Seed, req.SampleCount, nil, nil, req.SensitivityOutput, req.Decision, now)
	if err != nil {
		return ModelRunDTO{}, err
	}
	out, err := s.modelCalc.RunModel(ctx, in)
	if err != nil {
		return ModelRunDTO{}, err
	}
	run := ModelRunDTO{
		ModelUUID:         in.ModelUUID,
		VersionNumber:     in.VersionNumber,
		Trigger:           "request",
		Seed:              in.Seed,
		SampleCount:       in.SampleCount,
		CreatedAt:         now.UTC().Format(time.RFC3339Nano),
		SensitivityOutput: req.SensitivityOutput,
		Decision:          req.Decision,
		Quantities:        out.Quantities,
		Sensitivity:       out.Sensitivity,
		Information:       out.Information,
		BoundInputs:       out.BoundInputs,
	}
	stored, err := s.store.SaveModelRun(ctx, access.ItemID, modelID, run, now)
	if err != nil {
		return ModelRunDTO{}, err
	}
	_, _ = s.store.EvaluateAlerts(ctx, access.ItemID, AlertEvent{ModelRun: &stored}, now)
	return stored, nil
}

// CalculateModel runs a stateless what-if calculation without storing the result.
func (s *Service) CalculateModel(ctx context.Context, access AccessContext, req ModelCalculateRequest) (ModelCalculateResultDTO, error) {
	if s.modelCalc == nil {
		return ModelCalculateResultDTO{}, newProblem(503, "model_calc_unavailable", "Model calculator unavailable", "No model calculator is configured.")
	}
	var seed int64
	if req.Seed != nil {
		seed = *req.Seed
	}
	samples := 2000
	if req.SampleCount != nil && *req.SampleCount > 0 {
		samples = *req.SampleCount
	}
	in, _, err := s.store.LoadModelCalcInput(ctx, access.ItemID, req.VersionNumber, seed, samples, req.Inputs, req.Outputs, "", nil, s.Now())
	if err != nil {
		return ModelCalculateResultDTO{}, err
	}
	out, err := s.modelCalc.RunModel(ctx, in)
	if err != nil {
		return ModelCalculateResultDTO{}, err
	}
	return ModelCalculateResultDTO{
		ModelUUID:     in.ModelUUID,
		VersionNumber: in.VersionNumber,
		Seed:          in.Seed,
		SampleCount:   in.SampleCount,
		Quantities:    out.Quantities,
	}, nil
}

// ExpireIdle deletes expired items and returns the count removed.
func (s *Service) ExpireIdle(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = s.Now()
	}
	return s.store.ExpireIdle(ctx, now.UTC())
}

// Shared small helpers.

func computeETag(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	sum := sha256.Sum256(buf.Bytes())
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

func parseTimeRFC3339(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", trimmed); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("expected RFC 3339 timestamp, got %q", raw)
}

func formatTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return DefaultPageLimit
	}
	if limit > MaxPageLimit {
		return MaxPageLimit
	}
	return limit
}

func parseCursor(after string) int64 {
	if after == "" {
		return 0
	}
	v, err := strconv.ParseInt(after, 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}
