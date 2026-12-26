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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/haakco/done-when-app/server/internal/forecast"
	"github.com/haakco/done-when-app/server/internal/modelcalc"
)

var groupedNumberPattern = regexp.MustCompile(`^[+-]?\d{1,3}(,\d{3})+(\.\d+)?$`)

const (
	defaultModelCalcGlobalMax = 4
	defaultModelCalcPerKeyMax = 2
	defaultModelCalcTimeout   = 5 * time.Second
	defaultRetryAfterSeconds  = 2
	afterCommitTimeout        = 15 * time.Second
	planForecastMaxWait       = 3 * time.Second
	planForecastRetryInterval = 100 * time.Millisecond
)

// Service enforces Done When item access control, validation, forecasting, model runs, and alerts.
type Service struct {
	store            *Store
	forecaster       Forecaster
	modelCalc        ModelCalculator
	now              func() time.Time
	limiter          *modelCalcLimiter
	modelCalcTimeout time.Duration
	alertMu          sync.RWMutex
	alertDispatcher  AlertDispatcher
	alertWorker      *alertWorker
	verifiedEmail    VerifiedEmailLookup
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
		alertWorker:      newAlertWorker(),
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
	s.alertMu.Lock()
	s.alertDispatcher = d
	s.alertMu.Unlock()
}

func (s *Service) getAlertDispatcher() AlertDispatcher {
	s.alertMu.RLock()
	d := s.alertDispatcher
	s.alertMu.RUnlock()
	return d
}

// SetVerifiedEmailLookup configures how email alerts find the signed-in user's verified address.
func (s *Service) SetVerifiedEmailLookup(lookup VerifiedEmailLookup) {
	s.verifiedEmail = lookup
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

// AccessRequest says who asks for which item. ViaUUID names the caller's own dashboard or plan that contains the
// item. It matters only without a link token, because a token already names its container.
type AccessRequest struct {
	LinkToken    string
	Account      *AccountIdentity
	ItemUUID     string
	ViaUUID      string
	RequireWrite bool
}

// ResolveAccess authenticates an item operation from a link token and/or signed-in account.
func (s *Service) ResolveAccess(ctx context.Context, req AccessRequest) (AccessContext, error) {
	now := s.Now()
	if req.LinkToken != "" {
		link, item, err := s.store.GetLinkByTokenHash(ctx, HashToken(req.LinkToken), now)
		if err != nil {
			return AccessContext{}, err
		}
		return s.resolveLinkAccess(ctx, link, item, req, now)
	}
	if req.Account == nil || req.Account.PrincipalID == "" {
		return AccessContext{}, newProblem(401, CodeSignInRequired, "Sign in required", "Present a link token or sign in.")
	}
	if req.ItemUUID == "" {
		return AccessContext{}, newProblem(400, CodeInvalid, "Item required", "Provide the item UUID query parameter.")
	}
	if req.ViaUUID == "" {
		return s.ownItemAccess(ctx, req.Account, req.ItemUUID, req.RequireWrite, now)
	}
	container, err := s.store.GetItemByUUID(ctx, req.ViaUUID, now)
	if err != nil {
		return AccessContext{}, err
	}
	if !accountOwns(req.Account, container) {
		return AccessContext{}, newProblem(403, CodeLinkRefused, "Access refused", "You do not own the item given as via.")
	}
	return s.memberAccess(ctx, container, req, now)
}

func (s *Service) ownItemAccess(ctx context.Context, account *AccountIdentity, itemUUID string, requireWrite bool, now time.Time) (AccessContext, error) {
	item, err := s.store.GetItemByUUID(ctx, itemUUID, now)
	if err != nil {
		return AccessContext{}, err
	}
	if !accountOwns(account, item) {
		return s.resolveOwnedContainerAccess(ctx, account, item, requireWrite, now)
	}
	return AccessContext{
		ItemID:      item.ID,
		ItemUUID:    item.UUID,
		Kind:        item.Kind,
		Role:        RoleOwner,
		Ownership:   OwnershipYours,
		OwnerUserID: item.OwnerPrincipalID,
		Account:     account,
	}, nil
}

// resolveOwnedContainerAccess lets an account read someone else's item that is on its own dashboard or plan.
func (s *Service) resolveOwnedContainerAccess(ctx context.Context, account *AccountIdentity, item ItemRecord, requireWrite bool, now time.Time) (AccessContext, error) {
	refused := newProblem(403, CodeLinkRefused, "Access refused", "You do not own this item.")
	if requireWrite {
		return AccessContext{}, refused
	}
	target, viaPlan, err := s.store.ItemThroughContainer(ctx, nil, &account.PrincipalID, item.UUID, now)
	if isNotFoundProblem(err) {
		return AccessContext{}, refused
	}
	if err != nil {
		return AccessContext{}, err
	}
	return AccessContext{
		ItemID:      target.ID,
		ItemUUID:    target.UUID,
		Kind:        target.Kind,
		Role:        RoleShare,
		Ownership:   ownershipFor(target.OwnerPrincipalID, account),
		OwnerUserID: target.OwnerPrincipalID,
		Account:     account,
		IsReadOnly:  true,
		ViaPlan:     viaPlan,
	}, nil
}

func (s *Service) resolveLinkAccess(ctx context.Context, link LinkRecord, item ItemRecord, req AccessRequest, now time.Time) (AccessContext, error) {
	if req.ItemUUID != "" && req.ItemUUID != item.UUID {
		access, err := s.memberAccess(ctx, item, req, now)
		access.ViaLinkID = &link.ID
		return access, err
	}
	if req.RequireWrite && link.LinkRole != RoleOwner {
		return AccessContext{}, newProblem(403, CodeReadOnlyLink, "Read-only link", "This share link cannot make changes.")
	}
	return AccessContext{
		ItemID:      item.ID,
		ItemUUID:    item.UUID,
		Kind:        item.Kind,
		Role:        link.LinkRole,
		Ownership:   ownershipFor(item.OwnerPrincipalID, req.Account),
		ViaLinkID:   &link.ID,
		OwnerUserID: item.OwnerPrincipalID,
		Account:     req.Account,
		IsReadOnly:  link.LinkRole != RoleOwner,
	}, nil
}

// memberAccess opens an item inside a dashboard or plan that the caller may read, always as a read-only share view.
func (s *Service) memberAccess(ctx context.Context, container ItemRecord, req AccessRequest, now time.Time) (AccessContext, error) {
	member, err := s.memberItem(ctx, container, req.Account, req.ItemUUID, now)
	if err != nil {
		return AccessContext{}, err
	}
	if req.RequireWrite {
		return AccessContext{}, newProblem(403, CodeReadOnlyLink, "Read-only access", "An item opened through its dashboard or plan cannot be changed.")
	}
	return AccessContext{
		ItemID:      member.ID,
		ItemUUID:    member.UUID,
		Kind:        member.Kind,
		Role:        RoleShare,
		Ownership:   ownershipFor(member.OwnerPrincipalID, req.Account),
		OwnerUserID: member.OwnerPrincipalID,
		Account:     req.Account,
		IsReadOnly:  true,
		ViaPlan:     container.Kind == KindPlan,
	}, nil
}

// memberItem finds an item that a dashboard or plan opens besides itself.
func (s *Service) memberItem(ctx context.Context, container ItemRecord, account *AccountIdentity, itemUUID string, now time.Time) (ItemRecord, error) {
	switch container.Kind {
	case KindLinkCollection:
		return s.store.CollectionContainsItem(ctx, container.ID, itemUUID, now)
	case KindPlan:
		return s.store.PlanPart(ctx, container, account, itemUUID, now)
	default:
		return ItemRecord{}, newProblem(403, CodeLinkRefused, "Wrong item", "Only a dashboard or plan opens other items.")
	}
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
	if err := req.validateTexts(); err != nil {
		return err
	}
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
	if access.ViaPlan && dto.LinkCollection != nil {
		for i := range dto.LinkCollection.Entries {
			dto.LinkCollection.Entries[i].ShareToken = ""
		}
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
		plan, err := s.store.readPlanDTO(ctx, rec.ID, now)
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
	if err := req.validateTexts(); err != nil {
		return ItemReadDTO{}, err
	}
	if req.IdleExpirySeconds != nil {
		v := *req.IdleExpirySeconds
		if v < MinIdleExpirySeconds || v > MaxIdleExpirySeconds {
			return ItemReadDTO{}, newProblem(400, CodeInvalid, "Invalid idleExpirySeconds", "Must be between 60 and 31536000 seconds.")
		}
	}
	now := s.Now()
	recorded, err := s.store.UpdateItemSettings(ctx, access.ItemID, access.Kind, req, now)
	if err != nil {
		return ItemReadDTO{}, err
	}
	if recorded > 0 {
		s.wakeAlertWorker()
	}
	if access.Kind == KindMeasurementProject && req.Project != nil && req.Project.DeliveryTargetDate != nil && s.forecaster != nil {
		if err := s.recomputeLatestForecastIfPresent(ctx, access); err != nil {
			s.logger.Warn("forecast_recompute_after_date_change_failed", "item_uuid", access.ItemUUID, "err", err)
			if delErr := s.store.DeleteCurrentRunForecasts(context.WithoutCancel(ctx), access.ItemID); delErr != nil {
				s.logger.Error("stale_forecast_removal_failed", "item_uuid", access.ItemUUID, "err", delErr)
			}
		}
	}
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

// recomputeLatestForecastIfPresent replaces the stored forecast after its inputs changed. The change is already
// saved, so it finishes even if the client left.
func (s *Service) recomputeLatestForecastIfPresent(ctx context.Context, access AccessContext) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), afterCommitTimeout)
	defer cancel()
	prev, found, err := s.store.GetLatestForecastRun(ctx, access.ItemID)
	if err != nil || !found {
		return err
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
	_, err = s.RunForecast(ctx, access, req)
	return err
}

// DeleteItem deletes an item of any kind.
func (s *Service) DeleteItem(ctx context.Context, access AccessContext) error {
	return s.store.DeleteItem(ctx, access.ItemID)
}

// DeleteMeasurement removes a measurement observation and refreshes the latest forecast. When the
// forecast cannot be refreshed, the ones that may include the deleted value are removed instead.
func (s *Service) DeleteMeasurement(ctx context.Context, access AccessContext, obsUUID string) error {
	savedAt, err := s.store.DeleteMeasurement(ctx, access.ItemID, obsUUID, s.Now())
	if err != nil {
		return err
	}
	if s.forecaster != nil {
		err := s.recomputeLatestForecastIfPresent(ctx, access)
		if err == nil {
			return nil
		}
		s.logger.Warn("forecast_recompute_after_delete_failed", "item_uuid", access.ItemUUID, "err", err)
	}
	return s.store.DeleteForecastsSince(context.WithoutCancel(ctx), access.ItemID, savedAt)
}

// CompleteProject marks a measurement project completed and evaluates target_reached alerts.
func (s *Service) CompleteProject(ctx context.Context, access AccessContext, completedAt time.Time) (ItemReadDTO, error) {
	now := s.Now()
	at := completedAt.UTC()
	if err := s.store.SetProjectStatus(ctx, access.ItemID, projectCompleted, &at, now); err != nil {
		return ItemReadDTO{}, err
	}
	s.wakeAlertWorker()
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

// CancelProject marks a measurement project canceled.
func (s *Service) CancelProject(ctx context.Context, access AccessContext) (ItemReadDTO, error) {
	now := s.Now()
	if err := s.store.SetProjectStatus(ctx, access.ItemID, projectCanceled, nil, now); err != nil {
		return ItemReadDTO{}, err
	}
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

// ReopenProject reopens a measurement project and resets target_reached alert trigger state.
func (s *Service) ReopenProject(ctx context.Context, access AccessContext) (ItemReadDTO, error) {
	now := s.Now()
	if err := s.store.SetProjectStatus(ctx, access.ItemID, projectActive, nil, now); err != nil {
		return ItemReadDTO{}, err
	}
	read, _, err := s.ReadItem(ctx, access)
	return read, err
}

// CreateEstimate stores a delivery estimate and resets any estimate_stale alert rules.
func (s *Service) CreateEstimate(ctx context.Context, access AccessContext, req CreateEstimateRequest) (ProjectEstimateDTO, error) {
	est, err := s.store.CreateEstimate(ctx, access.ItemID, req, s.Now())
	if err != nil {
		return ProjectEstimateDTO{}, err
	}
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
// Only a calculation takes a concurrency slot. A viewer who finds the slots busy waits briefly,
// because another viewer of the same plan is usually computing the result they need.
func (s *Service) PlanForecast(ctx context.Context, access AccessContext) (PlanForecastDTO, error) {
	deadline := time.Now().Add(planForecastMaxWait)
	for {
		in, err := s.store.gatherPlanForecast(ctx, access, s.Now())
		if err != nil {
			return PlanForecastDTO{}, err
		}
		if cached, ok := s.store.cachedPlanForecast(ctx, in); ok {
			return cached, nil
		}
		release, err := s.acquireModelCalcSlot(access)
		if err == nil {
			defer release()
			calcCtx, cancel := context.WithTimeout(ctx, s.modelCalcTimeout)
			defer cancel()
			return s.store.computePlanForecast(calcCtx, in)
		}
		if time.Now().After(deadline) {
			return PlanForecastDTO{}, err
		}
		select {
		case <-ctx.Done():
			return PlanForecastDTO{}, ctx.Err()
		case <-time.After(planForecastRetryInterval):
		}
	}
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

// AddMeasurements inserts rows; reaching the target records target_reached alerts in the same save.
func (s *Service) AddMeasurements(ctx context.Context, access AccessContext, rows []MeasurementRowRequest) (MeasurementBulkResponseDTO, error) {
	resp, err := s.store.AddMeasurements(ctx, access.ItemID, rows, s.Now())
	if err != nil {
		return MeasurementBulkResponseDTO{}, err
	}
	if resp.CompletedTargetUUID != "" {
		s.wakeAlertWorker()
	}
	return resp, nil
}

// AddMeasurementsCSV parses a two-column CSV (observedAt,value), supports formatted numbers
// like "1,200", inserts valid rows, and explicitly reports every rejected row with its index and reason.
func (s *Service) AddMeasurementsCSV(ctx context.Context, access AccessContext, rawCSV string) (MeasurementBulkResponseDTO, error) {
	reader := csv.NewReader(strings.NewReader(rawCSV))
	reader.FieldsPerRecord = -1

	var validRows []MeasurementRowRequest
	var validIndices []int
	var rejectedResults []MeasurementResultDTO
	dataIdx := 0
	sawAnyRow := false

	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return MeasurementBulkResponseDTO{}, newProblem(400, CodeInvalid, "Invalid CSV", err.Error())
		}
		if isEmptyCSVRecord(rec) {
			continue
		}
		if !sawAnyRow {
			sawAnyRow = true
			if isCSVHeaderRow(rec) {
				continue
			}
		}
		rowIdx := dataIdx
		dataIdx++
		if len(rec) < 2 || !isEmptyCSVRecord(rec[2:]) {
			rejectedResults = append(rejectedResults, MeasurementResultDTO{
				RowIndex: rowIdx,
				Success:  false,
				Status:   400,
				Title:    "Invalid CSV row",
				Detail:   fmt.Sprintf("row %d: expected 2 columns (observedAt,value), got %d; put quotes around a number that contains commas", rowIdx, len(rec)),
			})
			continue
		}
		rawDate := strings.TrimSpace(rec[0])
		rawVal := strings.TrimSpace(rec[1])
		obsAt, dateErr := parseTimeRFC3339(rawDate)
		if dateErr != nil {
			rejectedResults = append(rejectedResults, MeasurementResultDTO{
				RowIndex: rowIdx,
				Success:  false,
				Status:   400,
				Title:    "Invalid observedAt",
				Detail:   fmt.Sprintf("row %d: %s", rowIdx, dateErr.Error()),
			})
			continue
		}
		if err := validateMeasurementTime(obsAt, "observedAt"); err != nil {
			rejectedResults = append(rejectedResults, MeasurementResultDTO{
				RowIndex: rowIdx,
				Success:  false,
				Status:   400,
				Title:    "Invalid observedAt",
				Detail:   fmt.Sprintf("row %d: %s", rowIdx, err.Error()),
			})
			continue
		}
		val, valErr := parseCSVNumber(rawVal)
		if valErr != nil {
			rejectedResults = append(rejectedResults, MeasurementResultDTO{
				RowIndex: rowIdx,
				Success:  false,
				Status:   400,
				Title:    "Invalid value",
				Detail:   fmt.Sprintf("row %d: could not parse number %q", rowIdx, rawVal),
			})
			continue
		}
		if err := validateMeasurementNumber(val, "value"); err != nil {
			rejectedResults = append(rejectedResults, MeasurementResultDTO{
				RowIndex: rowIdx,
				Success:  false,
				Status:   400,
				Title:    "Invalid value",
				Detail:   fmt.Sprintf("row %d: %s", rowIdx, err.Error()),
			})
			continue
		}
		validRows = append(validRows, MeasurementRowRequest{ObservedAt: rawDate, Value: val})
		validIndices = append(validIndices, rowIdx)
	}

	if len(validRows)+len(rejectedResults) > MaxMeasurementsPerBatch {
		return MeasurementBulkResponseDTO{}, newProblem(400, CodeMeasurementLimit, "Too many measurements", "At most 1000 rows per request.")
	}

	out := MeasurementBulkResponseDTO{
		ImportID: uuid.NewString(),
		Rejected: len(rejectedResults),
		Results:  make([]MeasurementResultDTO, 0, len(validRows)+len(rejectedResults)),
	}
	if len(validRows) > 0 {
		added, err := s.AddMeasurements(ctx, access, validRows)
		if err != nil {
			return MeasurementBulkResponseDTO{}, err
		}
		out.ImportID = added.ImportID
		out.Accepted = added.Accepted
		out.Rejected += added.Rejected
		out.CompletedTargetUUID = added.CompletedTargetUUID
		for i, r := range added.Results {
			if i < len(validIndices) {
				r.RowIndex = validIndices[i]
			}
			out.Results = append(out.Results, r)
		}
	}
	out.Results = append(out.Results, rejectedResults...)
	sort.Slice(out.Results, func(i, j int) bool {
		return out.Results[i].RowIndex < out.Results[j].RowIndex
	})
	return out, nil
}

func isEmptyCSVRecord(rec []string) bool {
	for _, field := range rec {
		if strings.TrimSpace(field) != "" {
			return false
		}
	}
	return true
}

func isCSVHeaderRow(rec []string) bool {
	if len(rec) < 2 {
		return false
	}
	c0 := strings.TrimSpace(rec[0])
	c1 := strings.TrimSpace(rec[1])
	if _, err := parseTimeRFC3339(c0); err == nil {
		return false
	}
	if _, err := parseCSVNumber(c1); err == nil {
		return false
	}
	// A header names its columns: letters in both and no digits. A mistyped first data row such as
	// "1 Dec 2026,12kg" has digits, so it is reported as rejected instead of being skipped.
	return !strings.ContainsAny(c0+c1, "0123456789") &&
		strings.ContainsAny(c0, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") &&
		strings.ContainsAny(c1, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

func parseCSVNumber(raw string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if v, err := strconv.ParseFloat(trimmed, 64); err == nil {
		return v, nil
	}
	if groupedNumberPattern.MatchString(trimmed) {
		return strconv.ParseFloat(strings.ReplaceAll(trimmed, ",", ""), 64)
	}
	return 0, fmt.Errorf("invalid number %q", raw)
}

// RunForecast invokes the configured Forecaster under the shared concurrency limiter, stores the result, and evaluates alert rules.
func (s *Service) RunForecast(ctx context.Context, access AccessContext, req RunForecastRequest) (ForecastRunDTO, error) {
	if s.forecaster == nil {
		return ForecastRunDTO{}, newProblem(503, "forecast_unavailable", "Forecaster unavailable", "No forecaster is configured.")
	}
	release, err := s.acquireModelCalcSlot(access)
	if err != nil {
		return ForecastRunDTO{}, err
	}
	now := s.Now()
	in, projID, err := s.store.LoadForecastInput(ctx, access.ItemID, req, now)
	if err != nil {
		release()
		return ForecastRunDTO{}, err
	}
	calcCtx, cancel := context.WithTimeout(ctx, s.modelCalcTimeout)
	run, err := s.forecaster.RunForecast(calcCtx, in)
	cancel()
	release()
	if err != nil {
		return ForecastRunDTO{}, translateForecastErr(err)
	}
	stored, err := s.store.SaveForecastRun(ctx, access.ItemID, projID, run, in.ForecastFrom, forecastAlertEvent(run, in.TargetDate), now)
	if err != nil {
		return ForecastRunDTO{}, err
	}
	s.wakeAlertWorker()
	return stored, nil
}

// forecastAlertEvent reads the alert inputs a stored forecast provides.
func forecastAlertEvent(run ForecastRunDTO, targetDate *time.Time) AlertEvent {
	var parsed struct {
		DeadlineProbability *float64 `json:"deadlineProbability"`
		CompletionInterval  *struct {
			Upper string `json:"upper"`
		} `json:"completionInterval"`
	}
	if len(run.Counter) == 0 || json.Unmarshal(run.Counter, &parsed) != nil {
		return AlertEvent{}
	}
	ev := AlertEvent{DeadlineProbability: parsed.DeadlineProbability}
	if targetDate != nil && parsed.CompletionInterval != nil && parsed.CompletionInterval.Upper != "" {
		if upper, err := parseTimeRFC3339(parsed.CompletionInterval.Upper); err == nil {
			inside := !upper.After(*targetDate)
			ev.MovedInsideTarget = &inside
		}
	}
	return ev
}

// CopyModel copies a model version into a brand-new uncertainty_model item,
// preserving live link-based bindings and reporting any bindings that require relinking.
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
	var srcVersionID int64
	if verNum > 0 {
		ver, vid, err := s.store.loadModelVersionWithID(ctx, src.ID, verNum)
		if err != nil {
			return ItemCreatedDTO{}, err
		}
		quantities = ver.Quantities
		note = ver.Note
		srcVersionID = vid
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Copy of " + src.Name
	}
	relink, err := s.store.quantitiesToRelink(ctx, srcVersionID, access.Account, s.Now())
	if err != nil {
		return ItemCreatedDTO{}, err
	}
	created, err := s.CreateItem(ctx, CreateItemRequest{
		Kind: KindUncertaintyModel,
		UncertaintyModel: &CreateModelRequest{
			Name:        name,
			Description: src.Description,
			Quantities:  quantities,
			Note:        note,

			copyLinksFrom: srcVersionID,
		},
	}, access.Account)
	if err != nil {
		return ItemCreatedDTO{}, err
	}
	created.RelinkRequired = relink
	return created, nil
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

	now := s.Now()
	in, modelID, err := s.store.LoadModelCalcInput(ctx, access, req.VersionNumber, req.Seed, req.SampleCount, nil, nil, req.SensitivityOutput, req.Decision, now)
	if err != nil {
		release()
		return ModelRunDTO{}, err
	}
	calcCtx, cancel := context.WithTimeout(ctx, s.modelCalcTimeout)
	out, err := s.modelCalc.RunModel(calcCtx, in)
	cancel()
	release()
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
	s.wakeAlertWorker()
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
	d := s.getAlertDispatcher()
	available := d != nil && (d.ChannelEnabled(AlertChannelWebhook) || d.ChannelEnabled(AlertChannelEmail))
	return s.store.GetAlertSettings(ctx, access.ItemID, principalID, available)
}

// AddAlertWebhook registers a webhook or Slack destination if that channel is enabled.
func (s *Service) AddAlertWebhook(ctx context.Context, access AccessContext, kind, endpoint string) (AlertWebhookCreatedDTO, error) {
	channel := AlertChannelWebhook
	if kind == AlertDestSlack {
		channel = AlertChannelSlack
	}
	d := s.getAlertDispatcher()
	if d != nil && !d.ChannelEnabled(channel) {
		return AlertWebhookCreatedDTO{}, newProblem(http.StatusServiceUnavailable, CodeAlertChannelUnavail, "Alert channel unavailable", fmt.Sprintf("%s alert delivery is not configured on this server.", channel))
	}
	return s.store.AddAlertWebhook(ctx, access.ItemID, kind, endpoint, s.Now())
}

// SubscribeAlertEmail subscribes the caller's verified email when email transport is configured.
func (s *Service) SubscribeAlertEmail(ctx context.Context, access AccessContext) (AlertSubscriptionDTO, error) {
	if access.Account == nil || access.Account.PrincipalID == "" {
		return AlertSubscriptionDTO{}, newProblem(401, CodeSignInRequired, "Sign in required", "Sign in to subscribe to email alerts.")
	}
	d := s.getAlertDispatcher()
	if d == nil || !d.ChannelEnabled(AlertChannelEmail) {
		return AlertSubscriptionDTO{}, newProblem(http.StatusServiceUnavailable, CodeAlertChannelUnavail, "Email alerts unavailable", "Email alert delivery is not configured on this server.")
	}
	email, err := s.lookupVerifiedEmail(ctx, *access.Account)
	if err != nil {
		return AlertSubscriptionDTO{}, err
	}
	return s.store.UpsertAlertSubscription(ctx, access.ItemID, access.Account.PrincipalID, email, s.Now())
}

func (s *Service) lookupVerifiedEmail(ctx context.Context, account AccountIdentity) (string, error) {
	if s.verifiedEmail == nil || account.AccessToken == "" {
		return "", newProblem(503, CodeUserCheckUnavail, "Sign-in unavailable", "Your email address could not be checked right now.")
	}
	email, err := s.verifiedEmail(ctx, account)
	switch {
	case errors.Is(err, ErrUserUnavailable):
		return "", newProblem(503, CodeUserCheckUnavail, "Sign-in unavailable", "Your email address could not be checked right now.")
	case errors.Is(err, ErrUserRefused):
		return "", newProblem(401, CodeUserRefused, "Sign-in refused", "Your sign-in token was refused.")
	case err != nil:
		return "", err
	case email == "":
		return "", newProblem(422, CodeAlertNoVerifiedMail, "Verified email required", "Email alerts need a verified email address on your account. Verify it, then sign in again.")
	}
	return email, nil
}

// EvaluateStaleEstimateAlerts sweeps all live items with estimate_stale rules and returns how many
// deliveries the newly stale ones recorded.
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
		recorded, err := s.store.EvaluateAlerts(ctx, c.ItemID, AlertEvent{EstimateAgeDays: &c.AgeDays}, now.UTC())
		if err != nil {
			s.logger.Error("evaluate_stale_estimate_alert_failed", "item_id", c.ItemID, "err", err)
			continue
		}
		triggered += recorded
	}
	if triggered > 0 {
		s.wakeAlertWorker()
	}
	return triggered, nil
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
		errors.Is(err, forecast.ErrValueOutOfRange) ||
		errors.Is(err, forecast.ErrInvalidDateRange) ||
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
