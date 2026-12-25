package items

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/haakco/done-when-app/server/internal/forecast"
	"github.com/haakco/done-when-app/server/internal/modelcalc"
)

const (
	defaultModelCalcGlobalMax = 4
	defaultModelCalcPerKeyMax = 2
	defaultModelCalcTimeout   = 5 * time.Second
	defaultRetryAfterSeconds  = 2
)

// Service enforces Done When item access control, validation, forecasting, model runs, and alerts.
type Service struct {
	store            *Store
	forecaster       Forecaster
	modelCalc        ModelCalculator
	now              func() time.Time
	limiter          *modelCalcLimiter
	modelCalcTimeout time.Duration
	alertDispatcher  AlertDispatcher
	logger           *slog.Logger
}

// NewService constructs a Service. forecaster and modelCalc may be nil until wired.
func NewService(store *Store, forecaster Forecaster, modelCalc ModelCalculator, nowFn func() time.Time) *Service {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		store:            store,
		forecaster:       forecaster,
		modelCalc:        modelCalc,
		now:              nowFn,
		limiter:          newModelCalcLimiter(defaultModelCalcGlobalMax, defaultModelCalcPerKeyMax),
		modelCalcTimeout: defaultModelCalcTimeout,
		logger:           slog.Default(),
	}
}

// SetModelCalcLimits configures the global and per-link/item concurrency caps and per-request timeout.
func (s *Service) SetModelCalcLimits(globalMax, perKeyMax int, timeout time.Duration) {
	s.limiter = newModelCalcLimiter(globalMax, perKeyMax)
	if timeout > 0 {
		s.modelCalcTimeout = timeout
	}
}

// SetAlertDispatcher configures the transport dispatcher used for alert deliveries.
func (s *Service) SetAlertDispatcher(d AlertDispatcher) {
	s.alertDispatcher = d
}

// SetLogger configures the structured logger used for operational alert/service diagnostics.
func (s *Service) SetLogger(l *slog.Logger) {
	if l != nil {
		s.logger = l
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
	if req.Kind == KindMeasurementProject && (req.MeasurementProject == nil || strings.TrimSpace(req.MeasurementProject.Name) == "") {
		return newProblem(400, CodeInvalid, "Invalid measurement project", "measurementProject.name is required.")
	}
	if req.Kind == KindUncertaintyModel {
		if req.UncertaintyModel == nil || strings.TrimSpace(req.UncertaintyModel.Name) == "" {
			return newProblem(400, CodeInvalid, "Invalid model", "uncertaintyModel.name is required.")
		}
		if len(req.UncertaintyModel.Quantities) > 0 && string(req.UncertaintyModel.Quantities) != "null" {
			if _, err := validateModelQuantitiesJSON(req.UncertaintyModel.Quantities); err != nil {
				return err
			}
		}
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

// UpdateSettings updates item settings, recomputing any existing forecast when deliveryTargetDate changes.
func (s *Service) UpdateSettings(ctx context.Context, access AccessContext, req UpdateSettingsRequest) (ItemReadDTO, error) {
	if req.IdleExpirySeconds != nil {
		v := *req.IdleExpirySeconds
		if v < MinIdleExpirySeconds || v > MaxIdleExpirySeconds {
			return ItemReadDTO{}, newProblem(400, CodeInvalid, "Invalid idleExpirySeconds", "Must be between 60 and 31536000 seconds.")
		}
	}
	now := s.Now()
	if err := s.store.UpdateItemSettings(ctx, access.ItemID, access.Kind, req, now); err != nil {
		return ItemReadDTO{}, err
	}
	if access.Kind == KindMeasurementProject && req.Project != nil && req.Project.DeliveryTargetDate != nil && s.forecaster != nil {
		s.recomputeLatestForecastIfPresent(ctx, access)
	}
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

func (s *Service) recomputeLatestForecastIfPresent(ctx context.Context, access AccessContext) {
	prev, err := s.store.GetLatestForecastRun(ctx, access.ItemID)
	if err != nil {
		return
	}
	seed := prev.Seed
	samples := prev.SampleCount
	req := RunForecastRequest{
		Seed:         &seed,
		Method:       prev.Method,
		ForecastFrom: prev.ForecastFrom,
	}
	if samples > 0 {
		req.SampleCount = &samples
	}
	if _, err := s.RunForecast(ctx, access, req); err != nil {
		s.logger.Warn("forecast_recompute_after_date_change_failed", "item_uuid", access.ItemUUID, "err", err)
	}
}

// CreateEstimate stores a delivery estimate and resets any estimate_stale alert rules.
func (s *Service) CreateEstimate(ctx context.Context, access AccessContext, req CreateEstimateRequest) (ProjectEstimateDTO, error) {
	now := s.Now()
	est, err := s.store.CreateEstimate(ctx, access.ItemID, req, now)
	if err != nil {
		return ProjectEstimateDTO{}, err
	}
	age := 0
	s.evaluateAndDispatchAlerts(ctx, access.ItemID, AlertEvent{EstimateAgeDays: &age}, now)
	return est, nil
}

// UpdatePlan validates part access/graph and updates the plan.
func (s *Service) UpdatePlan(ctx context.Context, access AccessContext, req PlanUpdateRequest) (ItemReadDTO, error) {
	if err := s.store.UpdatePlan(ctx, access, req, s.Now()); err != nil {
		return ItemReadDTO{}, err
	}
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

// PlanForecast computes (or returns cached) real Monte Carlo forecast for a plan.
func (s *Service) PlanForecast(ctx context.Context, access AccessContext) (PlanForecastDTO, error) {
	return s.store.ComputeAndStorePlanForecast(ctx, access, s.Now())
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
		s.evaluateAndDispatchAlerts(ctx, access.ItemID, AlertEvent{TargetReached: true}, now)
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
		return ForecastRunDTO{}, translateForecastErr(err)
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
	s.evaluateAndDispatchAlerts(ctx, itemID, ev, now)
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
	release, err := s.acquireModelCalcSlot(access)
	if err != nil {
		return ModelRunDTO{}, err
	}
	defer release()

	now := s.Now()
	in, modelID, err := s.store.LoadModelCalcInput(ctx, access, req.VersionNumber, req.Seed, req.SampleCount, nil, nil, req.SensitivityOutput, req.Decision, now)
	if err != nil {
		return ModelRunDTO{}, err
	}
	calcCtx, cancel := context.WithTimeout(ctx, s.modelCalcTimeout)
	defer cancel()
	out, err := s.modelCalc.RunModel(calcCtx, in)
	if err != nil {
		return ModelRunDTO{}, translateModelCalcErr(err)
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
	s.evaluateAndDispatchAlerts(ctx, access.ItemID, AlertEvent{ModelRun: &stored}, now)
	return stored, nil
}

// CalculateModel runs a stateless what-if calculation without storing the result.
func (s *Service) CalculateModel(ctx context.Context, access AccessContext, req ModelCalculateRequest) (ModelCalculateResultDTO, error) {
	if s.modelCalc == nil {
		return ModelCalculateResultDTO{}, newProblem(503, "model_calc_unavailable", "Model calculator unavailable", "No model calculator is configured.")
	}
	release, err := s.acquireModelCalcSlot(access)
	if err != nil {
		return ModelCalculateResultDTO{}, err
	}
	defer release()

	var seed int64
	if req.Seed != nil {
		seed = *req.Seed
	}
	samples := modelcalc.DefaultSampleCount
	if req.SampleCount != nil {
		samples = *req.SampleCount
	}
	in, _, err := s.store.LoadModelCalcInput(ctx, access, req.VersionNumber, seed, samples, req.Inputs, req.Outputs, "", nil, s.Now())
	if err != nil {
		return ModelCalculateResultDTO{}, err
	}
	calcCtx, cancel := context.WithTimeout(ctx, s.modelCalcTimeout)
	defer cancel()
	out, err := s.modelCalc.RunModel(calcCtx, in)
	if err != nil {
		return ModelCalculateResultDTO{}, translateModelCalcErr(err)
	}
	return ModelCalculateResultDTO{
		ModelUUID:     in.ModelUUID,
		VersionNumber: in.VersionNumber,
		Seed:          in.Seed,
		SampleCount:   in.SampleCount,
		Quantities:    out.Quantities,
	}, nil
}

func (s *Service) acquireModelCalcSlot(access AccessContext) (func(), error) {
	if s.limiter == nil {
		return func() {}, nil
	}
	key := fmt.Sprintf("item:%d", access.ItemID)
	if access.ViaLinkID != nil {
		key = fmt.Sprintf("link:%d", *access.ViaLinkID)
	}
	release, ok := s.limiter.tryAcquire(key)
	if !ok {
		return nil, &ProblemError{
			Status:            http.StatusTooManyRequests,
			Code:              CodeTooManyRequests,
			Title:             "Too many requests",
			Detail:            "Model calculation capacity is currently saturated. Please retry shortly.",
			RetryAfterSeconds: defaultRetryAfterSeconds,
		}
	}
	return release, nil
}

// GetAlertSettings returns alert settings with accurate transport availability.
func (s *Service) GetAlertSettings(ctx context.Context, access AccessContext) (AlertSettingsDTO, error) {
	principalID := ""
	if access.Account != nil {
		principalID = access.Account.PrincipalID
	}
	available := s.alertDispatcher != nil && (s.alertDispatcher.ChannelEnabled(AlertChannelWebhook) || s.alertDispatcher.ChannelEnabled(AlertChannelEmail))
	return s.store.GetAlertSettings(ctx, access.ItemID, principalID, available)
}

// AddAlertWebhook registers a webhook or Slack destination if that channel is enabled.
func (s *Service) AddAlertWebhook(ctx context.Context, access AccessContext, kind, endpoint string) (AlertWebhookCreatedDTO, error) {
	channel := AlertChannelWebhook
	if kind == AlertDestSlack {
		channel = AlertChannelSlack
	}
	if s.alertDispatcher != nil && !s.alertDispatcher.ChannelEnabled(channel) {
		return AlertWebhookCreatedDTO{}, newProblem(http.StatusServiceUnavailable, CodeAlertChannelUnavail, "Alert channel unavailable", fmt.Sprintf("%s alert delivery is not configured on this server.", channel))
	}
	return s.store.AddAlertWebhook(ctx, access.ItemID, kind, endpoint, s.Now())
}

// SubscribeAlertEmail subscribes the caller's verified email when email transport is configured.
func (s *Service) SubscribeAlertEmail(ctx context.Context, access AccessContext) (AlertSubscriptionDTO, error) {
	if access.Account == nil || access.Account.PrincipalID == "" {
		return AlertSubscriptionDTO{}, newProblem(401, CodeSignInRequired, "Sign in required", "Sign in to subscribe to email alerts.")
	}
	if s.alertDispatcher == nil || !s.alertDispatcher.ChannelEnabled(AlertChannelEmail) {
		return AlertSubscriptionDTO{}, newProblem(http.StatusServiceUnavailable, CodeAlertChannelUnavail, "Email alerts unavailable", "Email alert delivery is not configured on this server.")
	}
	return s.store.UpsertAlertSubscription(ctx, access.ItemID, *access.Account, s.Now())
}

// EvaluateStaleEstimateAlerts sweeps all live items with estimate_stale rules and dispatches newly crossed alerts.
func (s *Service) EvaluateStaleEstimateAlerts(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = s.Now()
	}
	candidates, err := s.store.ListStaleEstimateCandidates(ctx, now.UTC())
	if err != nil {
		return 0, err
	}
	triggered := 0
	for _, c := range candidates {
		age := c.AgeDays
		jobs, err := s.store.EvaluateAlerts(ctx, c.ItemID, AlertEvent{EstimateAgeDays: &age}, now.UTC())
		if err != nil {
			s.logger.Error("evaluate_stale_estimate_alert_failed", "item_id", c.ItemID, "err", err)
			continue
		}
		triggered += len(jobs)
		s.dispatchAlertJobs(ctx, jobs, now.UTC())
	}
	return triggered, nil
}

func (s *Service) evaluateAndDispatchAlerts(ctx context.Context, itemID int64, ev AlertEvent, now time.Time) {
	jobs, err := s.store.EvaluateAlerts(ctx, itemID, ev, now)
	if err != nil {
		s.logger.Error("evaluate_alerts_failed", "item_id", itemID, "err", err)
		return
	}
	s.dispatchAlertJobs(ctx, jobs, now)
}

func (s *Service) dispatchAlertJobs(ctx context.Context, jobs []AlertDeliveryJob, now time.Time) {
	if len(jobs) == 0 || s.alertDispatcher == nil {
		return
	}
	for _, job := range jobs {
		res := s.alertDispatcher.Dispatch(ctx, job)
		outcome := AlertOutcomeSent
		if res.Err != nil {
			outcome = AlertOutcomeFailed
			s.logger.Error("alert_delivery_failed",
				"delivery_uuid", job.DeliveryUUID,
				"item_uuid", job.ItemUUID,
				"rule_type", job.RuleType,
				"channel", job.Channel,
				"status_code", res.StatusCode,
				"error_class", res.ErrorClass,
				"err", res.Err,
			)
		}
		if err := s.store.UpdateAlertDeliveryOutcome(ctx, job.DeliveryUUID, outcome, res.StatusCode, res.ErrorClass, now); err != nil {
			s.logger.Error("alert_delivery_status_update_failed", "delivery_uuid", job.DeliveryUUID, "err", err)
		}
	}
}

// ExpireIdle deletes expired items and returns the count removed.
func (s *Service) ExpireIdle(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = s.Now()
	}
	return s.store.ExpireIdle(ctx, now.UTC())
}

// PruneOldRuns prunes old forecast, plan-forecast, and model runs per item while keeping the newest run.
func (s *Service) PruneOldRuns(ctx context.Context, now time.Time) (PruneRunsResult, error) {
	if now.IsZero() {
		now = s.Now()
	}
	return s.store.PruneOldRuns(ctx, now.UTC(), DefaultRetainRunsPerItem, DefaultRunRetentionAge)
}

func translateModelCalcErr(err error) error {
	if err == nil {
		return nil
	}
	var prob *ProblemError
	if errors.As(err, &prob) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var mcErr *modelcalc.Error
	if errors.As(err, &mcErr) {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid model", mcErr.Error())
	}
	return err
}

func translateForecastErr(err error) error {
	if err == nil {
		return nil
	}
	var prob *ProblemError
	if errors.As(err, &prob) {
		return err
	}
	if errors.Is(err, forecast.ErrInvalidMethod) ||
		errors.Is(err, forecast.ErrInvalidKind) ||
		errors.Is(err, forecast.ErrInvalidDirection) ||
		errors.Is(err, forecast.ErrInvalidSimulations) ||
		errors.Is(err, forecast.ErrNonFiniteValue) ||
		errors.Is(err, forecast.ErrInvalidPlanInput) ||
		errors.Is(err, forecast.ErrEmptyPartUUID) ||
		errors.Is(err, forecast.ErrDuplicatePart) ||
		errors.Is(err, forecast.ErrMissingPrerequisite) ||
		errors.Is(err, forecast.ErrDuplicatePrerequisite) ||
		errors.Is(err, forecast.ErrDependencyCycle) {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid forecast input", err.Error())
	}
	return err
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
