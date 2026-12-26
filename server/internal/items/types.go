package items

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/haakco/done-when-app/server/internal/forecast"
)

// Item kinds stored in dw_items.kind.
const (
	KindMeasurementProject = "measurement_project"
	KindLinkCollection     = "link_collection"
	KindPlan               = "plan"
	KindUncertaintyModel   = "uncertainty_model"
)

// Link roles stored in dw_item_links.link_role.
const (
	RoleOwner = "owner"
	RoleShare = "share"
)

// Item ownership values returned to callers.
const (
	OwnershipUnowned = "unowned"
	OwnershipYours   = "yours"
	OwnershipOther   = "other"
)

// Forecast methods.
const (
	ForecastMethodBootstrap = "bootstrap_quantile"
	ForecastMethodBayesian  = "bayesian_linear_regression"
	ForecastMethodSeasonal7 = "seasonal_7_day"
)

// Alert rule types, channels, destinations, and outcomes.
const (
	AlertRuleDeadlineProbabilityBelow  = "deadline_probability_below"
	AlertRuleModelRangeAbove           = "model_range_above"
	AlertRuleTargetReached             = "target_reached"
	AlertRuleEstimateStale             = "estimate_stale"
	AlertRuleForecastMovedInsideTarget = "forecast_moved_inside_target"

	AlertChannelWebhook = "webhook"
	AlertChannelSlack   = "slack"
	AlertChannelEmail   = "email"

	AlertDestWebhook = "webhook"
	AlertDestSlack   = "slack"

	AlertOutcomePending = "pending"
	AlertOutcomeSent    = "sent"
	AlertOutcomeFailed  = "failed"
)

// SDK-compatible problem error codes.
const (
	CodeLinkRefused         = "app_link_refused"
	CodeReadOnlyLink        = "app_link_read_only"
	CodeNotFound            = "app_item_not_found"
	CodeWrongKind           = "app_item_wrong_kind"
	CodeMeasurementLimit    = "app_item_measurement_limit"
	CodeCollectionFull      = "app_item_collection_full"
	CodeNotCollectable      = "app_item_not_collectable"
	CodeInvalid             = "app_item_invalid"
	CodeClaimed             = "app_item_claimed"
	CodeUserRefused         = "app_user_refused"
	CodeUserCheckUnavail    = "app_user_check_unavailable"
	CodeSignInRequired      = "app_sign_in_required"
	CodeModelRunInvalid     = "uncertainty_model_run_invalid"
	CodeAlertNotFound       = "app_alert_not_found"
	CodeAlertLimit          = "app_alert_limit"
	CodeAlertNoVerifiedMail = "app_alert_no_verified_email"
	CodeAlertRuleInvalid    = "app_alert_rule_invalid"
	CodeAlertChannelUnavail = "app_alert_channel_unavailable"
	CodeTooManyRequests     = "too_many_requests"
	CodeConflict            = "conflict"
)

// Limits mirroring Custd app item contracts.
const (
	DefaultIdleExpirySeconds = 7 * 24 * 60 * 60
	MinIdleExpirySeconds     = 60
	MaxIdleExpirySeconds     = 365 * 24 * 60 * 60
	MaxStaleDays             = MaxIdleExpirySeconds/86400 - 1 // An idle item must outlive its stale alert by a day.
	MaxMeasurementsPerBatch  = 1000
	MaxForecastObservations  = 10000
	MaxEstimatesPerItem      = 1000
	DefaultRetainRunsPerItem = 50
	DefaultRunRetentionAge   = 90 * 24 * time.Hour
	MaxCollectionEntries     = 100
	MaxMyItemsList           = 200
	MaxAlertRulesPerItem     = 10
	MaxAlertWebhooksPerItem  = 5
	MaxAlertDeliveriesList   = 100
	DefaultPageLimit         = 200
	MaxPageLimit             = 1000
	MaxMeasurementAbsValue   = forecast.MaxAbsValue
)

// UserTokenHeader carries the signed-in user's access token beside a link token.
const UserTokenHeader = "X-Custd-User-Token"

// ProblemError represents an HTTP problem+json error matching the Done When SDK contract.
type ProblemError struct {
	Status            int
	Code              string
	Title             string
	Detail            string
	RetryAfterSeconds int
}

func (e *ProblemError) Error() string {
	if e.Detail != "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code
}

func newProblem(status int, code, title, detail string) *ProblemError {
	return &ProblemError{Status: status, Code: code, Title: title, Detail: detail}
}

// Sentinel errors returned by AccountVerifier.
var (
	ErrUserRefused     = errors.New("items: user token refused")
	ErrUserUnavailable = errors.New("items: user verifier unavailable")
)

// AccountIdentity describes a signed-in user principal and the access token that proved it.
type AccountIdentity struct {
	PrincipalID string
	AccessToken string
}

// AccountVerifier validates an account access token.
type AccountVerifier func(ctx context.Context, token string) (AccountIdentity, error)

// VerifiedEmailLookup returns the verified email address of a signed-in account, or "" when it has none.
// It returns ErrUserRefused or ErrUserUnavailable when the identity provider cannot answer.
type VerifiedEmailLookup func(ctx context.Context, account AccountIdentity) (string, error)

// ContextAccountExtractor reads an already-authenticated account from request context.
type ContextAccountExtractor func(ctx context.Context) (AccountIdentity, bool)

// Forecaster computes a forecast run from a measurement project's state and observations.
type Forecaster interface {
	RunForecast(ctx context.Context, in ForecastInput) (ForecastRunDTO, error)
}

// ForecastInput carries the inputs passed to Forecaster.
type ForecastInput struct {
	ProjectUUID         string
	ProjectCode         string
	ProjectKind         string
	ProjectName         string
	CompletionDirection string
	TargetValue         float64
	TargetDate          *time.Time
	Method              string
	Seed                int64
	SampleCount         int
	ForecastFrom        *time.Time
	Observations        []ObservationInput
	PriorRuns           [][]ObservationInput
	PooledRuns          int
	Now                 time.Time
}

// ObservationInput is a single timestamped observation passed to Forecaster.
type ObservationInput struct {
	ObservedAt time.Time
	Value      float64
}

// ModelCalculator computes Monte Carlo results for an uncertainty model version.
type ModelCalculator interface {
	RunModel(ctx context.Context, in ModelCalcInput) (ModelCalcOutput, error)
}

// ModelCalcInput carries inputs passed to ModelCalculator.
type ModelCalcInput struct {
	ModelUUID         string
	VersionNumber     int
	Seed              int64
	SampleCount       int
	Quantities        json.RawMessage
	BoundValues       []BoundInputDTO
	Overrides         []ModelInputOverrideDTO
	Outputs           []string
	SensitivityOutput string
	Decision          *ModelDecisionDTO
	Now               time.Time
}

// ModelCalcOutput carries the computed results returned by ModelCalculator.
type ModelCalcOutput struct {
	Quantities  json.RawMessage
	Sensitivity json.RawMessage
	Information json.RawMessage
	BoundInputs []BoundInputDTO
}

// AccessContext is the resolved caller access for an item operation.
type AccessContext struct {
	ItemID      int64
	ItemUUID    string
	Kind        string
	Role        string
	Ownership   string
	ViaLinkID   *int64
	OwnerUserID *string
	Account     *AccountIdentity
	IsReadOnly  bool
	// ViaPlan marks a part opened through its plan, which must never hand out tokens for other items.
	ViaPlan bool
}

// callerOwnsItem reports whether the signed-in caller owns the item, whatever link they also hold.
func (a AccessContext) callerOwnsItem() bool {
	return a.Account != nil && a.OwnerUserID != nil && *a.OwnerUserID != "" && a.Account.PrincipalID == *a.OwnerUserID
}

// ItemDTO mirrors AppItem.
type ItemDTO struct {
	ItemUUID          string `json:"itemUuid"`
	Kind              string `json:"kind"`
	Role              string `json:"role"`
	Ownership         string `json:"ownership"`
	Version           int64  `json:"version"`
	IdleExpirySeconds int    `json:"idleExpirySeconds"`
	UpdatedAt         string `json:"updatedAt"`
	ExpiresAt         string `json:"expiresAt"`
}

// ItemLinkDTO mirrors AppItemLink.
type ItemLinkDTO struct {
	LinkUUID   string `json:"linkUuid"`
	Role       string `json:"role"`
	ShareToken string `json:"shareToken,omitempty"`
	CreatedAt  string `json:"createdAt"`
}

// ItemSummaryDTO mirrors AppItemSummary.
type ItemSummaryDTO struct {
	ItemDTO
	Name       string `json:"name"`
	Status     string `json:"status"`
	SeriesCode string `json:"seriesCode,omitempty"`
}

// ItemListDTO mirrors AppItemList.
type ItemListDTO struct {
	Items []ItemSummaryDTO `json:"items"`
}

// MeasurementSeriesDTO mirrors AppMeasurementSeries.
type MeasurementSeriesDTO struct {
	SeriesUUID          string `json:"seriesUuid"`
	SeriesCode          string `json:"seriesCode"`
	Name                string `json:"name"`
	UnitSlug            string `json:"unitSlug"`
	UnitLabel           string `json:"unitLabel,omitempty"`
	CompletionDirection string `json:"completionDirection"`
	Source              string `json:"source"`
}

// MeasurementTargetDTO mirrors AppMeasurementTarget.
type MeasurementTargetDTO struct {
	TargetUUID  string  `json:"targetUuid"`
	TargetCode  string  `json:"targetCode"`
	Name        string  `json:"name"`
	TargetValue float64 `json:"targetValue"`
	TargetDate  string  `json:"targetDate,omitempty"`
	State       string  `json:"state"`
	CompletedAt string  `json:"completedAt,omitempty"`
}

// MeasurementDeliveryDTO mirrors delivery section of AppMeasurementProject.
type MeasurementDeliveryDTO struct {
	DefinitionOfDone string `json:"definitionOfDone"`
	TargetDate       string `json:"targetDate,omitempty"`
	CompletedAt      string `json:"completedAt,omitempty"`
}

// MeasurementRunMetaDTO mirrors run section of AppMeasurementProject.
type MeasurementRunMetaDTO struct {
	SeriesRootUUID string `json:"seriesRootUuid,omitempty"`
	Similar        bool   `json:"similar"`
	ForecastMethod string `json:"forecastMethod,omitempty"`
}

// MeasurementProjectDTO mirrors AppMeasurementProject.
type MeasurementProjectDTO struct {
	ProjectUUID     string                 `json:"projectUuid"`
	ProjectCode     string                 `json:"projectCode"`
	Kind            string                 `json:"kind"`
	Status          string                 `json:"status"`
	Name            string                 `json:"name"`
	Description     string                 `json:"description"`
	StartValue      *float64               `json:"startValue,omitempty"`
	StartedAt       string                 `json:"startedAt,omitempty"`
	ProgressPercent *float64               `json:"progressPercent,omitempty"`
	Series          []MeasurementSeriesDTO `json:"series,omitempty"`
	Target          *MeasurementTargetDTO  `json:"target,omitempty"`
	Delivery        MeasurementDeliveryDTO `json:"delivery"`
	Run             MeasurementRunMetaDTO  `json:"run"`
	CreatedAt       string                 `json:"createdAt"`
	UpdatedAt       string                 `json:"updatedAt"`
}

// ProjectEstimateDTO mirrors AppProjectEstimate.
type ProjectEstimateDTO struct {
	EstimateUUID string `json:"estimateUuid"`
	EstimatedAt  string `json:"estimatedAt"`
	LowDate      string `json:"lowDate"`
	HighDate     string `json:"highDate"`
	Note         string `json:"note"`
}

// LatestEstimateSummaryDTO mirrors estimates.latest.
type LatestEstimateSummaryDTO struct {
	Estimate               ProjectEstimateDTO `json:"estimate"`
	ChanceByDeliveryTarget *float64           `json:"chanceByDeliveryTarget,omitempty"`
	AgeDays                int                `json:"ageDays"`
	MovementDays           *int               `json:"movementDays,omitempty"`
}

// ProjectEstimateListDTO mirrors AppProjectEstimateList.
type ProjectEstimateListDTO struct {
	DeliveryTargetDate string                    `json:"deliveryTargetDate,omitempty"`
	Estimates          []ProjectEstimateDTO      `json:"estimates"`
	Latest             *LatestEstimateSummaryDTO `json:"latest,omitempty"`
}

// LinkCollectionEntryDTO mirrors AppLinkCollectionEntry.
type LinkCollectionEntryDTO struct {
	EntryUUID  string `json:"entryUuid"`
	ItemUUID   string `json:"itemUuid"`
	Kind       string `json:"kind"`
	Position   int    `json:"position"`
	ShareToken string `json:"shareToken,omitempty"`
	CreatedAt  string `json:"createdAt"`
}

// LinkCollectionDTO mirrors linkCollection section of AppItemRead.
type LinkCollectionDTO struct {
	Name    string                   `json:"name,omitempty"`
	Entries []LinkCollectionEntryDTO `json:"entries"`
}

// PlanPartDTO mirrors AppPlanPart.
type PlanPartDTO struct {
	ItemUUID      string   `json:"itemUuid"`
	Required      bool     `json:"required"`
	Prerequisites []string `json:"prerequisites"`
	Missing       bool     `json:"missing,omitempty"`
}

// PlanDTO mirrors AppPlan.
type PlanDTO struct {
	Name     string        `json:"name,omitempty"`
	Revision int64         `json:"revision"`
	Deadline string        `json:"deadline,omitempty"`
	Parts    []PlanPartDTO `json:"parts"`
}

// PlanProgressPointDTO mirrors AppPlanProgressPoint.
type PlanProgressPointDTO struct {
	At        string `json:"at"`
	Completed int    `json:"completed"`
}

// PlanProgressBandDTO mirrors AppPlanProgressBand.
type PlanProgressBandDTO struct {
	At     string  `json:"at"`
	Lower  float64 `json:"lower"`
	Median float64 `json:"median"`
	Upper  float64 `json:"upper"`
}

// PlanForecastDTO mirrors AppPlanForecast.
type PlanForecastDTO struct {
	Revision            int64                  `json:"revision"`
	AsOf                string                 `json:"asOf"`
	Horizon             string                 `json:"horizon"`
	Model               string                 `json:"model"`
	RequiredParts       int                    `json:"requiredParts"`
	CompletedParts      int                    `json:"completedParts"`
	MissingParts        []string               `json:"missingParts"`
	DeadlineProbability *float64               `json:"deadlineProbability,omitempty"`
	Median              string                 `json:"median,omitempty"`
	PreviousMedian      string                 `json:"previousMedian,omitempty"`
	Lower               string                 `json:"lower,omitempty"`
	Upper               string                 `json:"upper,omitempty"`
	HorizonMissFraction *float64               `json:"horizonMissFraction,omitempty"`
	ObservedProgress    []PlanProgressPointDTO `json:"observedProgress,omitempty"`
	ProjectedProgress   []PlanProgressBandDTO  `json:"projectedProgress,omitempty"`
}

// ModelVersionDTO mirrors AppModelVersion.
type ModelVersionDTO struct {
	VersionUUID   string          `json:"versionUuid"`
	VersionNumber int             `json:"versionNumber"`
	Note          string          `json:"note"`
	Quantities    json.RawMessage `json:"quantities"`
	CreatedAt     string          `json:"createdAt"`
}

// QueuedRunFailureDTO mirrors AppModelQueuedRunFailure.
type QueuedRunFailureDTO struct {
	Error    string `json:"error"`
	FailedAt string `json:"failedAt"`
	Attempts int    `json:"attempts"`
}

// UncertaintyModelDTO mirrors AppUncertaintyModel.
type UncertaintyModelDTO struct {
	ModelUUID        string               `json:"modelUuid"`
	Name             string               `json:"name"`
	Description      string               `json:"description"`
	LatestVersion    int                  `json:"latestVersion"`
	CreatedAt        string               `json:"createdAt"`
	UpdatedAt        string               `json:"updatedAt"`
	Version          *ModelVersionDTO     `json:"version,omitempty"`
	QueuedRunFailure *QueuedRunFailureDTO `json:"queuedRunFailure,omitempty"`
}

// ItemRunDTO mirrors AppItemRun.
type ItemRunDTO struct {
	RunUUID   string `json:"runUuid"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	CreatedAt string `json:"createdAt"`
}

// ItemRunPageDTO mirrors AppItemRunPage.
type ItemRunPageDTO struct {
	Runs       []ItemRunDTO `json:"runs"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

// ItemMeasurementDTO mirrors AppItemMeasurement.
type ItemMeasurementDTO struct {
	ObservationUUID string  `json:"observationUuid"`
	SeriesUUID      string  `json:"seriesUuid"`
	ObservedAt      string  `json:"observedAt"`
	Value           float64 `json:"value"`
}

// ItemMeasurementPageDTO mirrors AppItemMeasurementPage.
type ItemMeasurementPageDTO struct {
	RunUUID    string               `json:"runUuid"`
	Rows       []ItemMeasurementDTO `json:"rows"`
	NextCursor string               `json:"nextCursor,omitempty"`
}

// CounterProgressDTO mirrors AppItemCounterProgress.
type CounterProgressDTO struct {
	Start           *float64 `json:"start,omitempty"`
	Current         *float64 `json:"current,omitempty"`
	Target          *float64 `json:"target,omitempty"`
	Percent         *float64 `json:"percent,omitempty"`
	ProgressPercent *float64 `json:"progressPercent,omitempty"`
	ForecastP50     string   `json:"forecastP50,omitempty"`
}

// ModelPreviewDTO mirrors AppModelPreview.
type ModelPreviewDTO struct {
	Quantity string  `json:"quantity"`
	P5       float64 `json:"p5"`
	P50      float64 `json:"p50"`
	P95      float64 `json:"p95"`
}

// ItemReadDTO mirrors AppItemRead.
type ItemReadDTO struct {
	Item               ItemDTO                 `json:"item"`
	Links              []ItemLinkDTO           `json:"links,omitempty"`
	MeasurementProject *MeasurementProjectDTO  `json:"measurementProject,omitempty"`
	Estimates          *ProjectEstimateListDTO `json:"estimates,omitempty"`
	LinkCollection     *LinkCollectionDTO      `json:"linkCollection,omitempty"`
	Plan               *PlanDTO                `json:"plan,omitempty"`
	UncertaintyModel   *UncertaintyModelDTO    `json:"uncertaintyModel,omitempty"`
	MeasurementRuns    *ItemRunPageDTO         `json:"measurementRuns,omitempty"`
	CounterProgress    *CounterProgressDTO     `json:"counterProgress,omitempty"`
	ModelPreview       *ModelPreviewDTO        `json:"modelPreview,omitempty"`
}

// ItemCreatedDTO mirrors AppItemCreated.
type ItemCreatedDTO struct {
	Item           ItemReadDTO `json:"item"`
	OwnerToken     string      `json:"ownerToken"`
	ShareToken     string      `json:"shareToken"`
	RelinkRequired []string    `json:"relinkRequired,omitempty"`
}

// ItemLinkRotatedDTO mirrors AppItemLinkRotated.
type ItemLinkRotatedDTO struct {
	Link  ItemLinkDTO `json:"link"`
	Token string      `json:"token"`
}

// ForecastWarningDTO mirrors AppForecastWarning.
type ForecastWarningDTO struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// ForecastSeverityWarning is the severity of every forecast warning.
const ForecastSeverityWarning = "warning"

// ForecastCounterDTO mirrors AppForecastCounterResult, the JSON held in ForecastRunDTO.Counter.
type ForecastCounterDTO struct {
	CompletionInterval  *ForecastIntervalDTO `json:"completionInterval,omitempty"`
	DeadlineProbability *float64             `json:"deadlineProbability,omitempty"`
	Rate                ForecastRateDTO      `json:"rate"`
	PooledRunCount      int                  `json:"pooledRunCount"`
	Detail              ForecastDetailDTO    `json:"detail"`
}

// ForecastIntervalDTO mirrors AppForecastInterval.
type ForecastIntervalDTO struct {
	Confidence float64   `json:"confidence"`
	Lower      time.Time `json:"lower"`
	Upper      time.Time `json:"upper"`
}

// ForecastRateDTO is one rate expressed per unit of time.
type ForecastRateDTO struct {
	PerDay    float64 `json:"perDay"`
	PerHour   float64 `json:"perHour"`
	PerMinute float64 `json:"perMinute"`
	PerSecond float64 `json:"perSecond"`
}

// ForecastDetailDTO holds the chart data behind a counter forecast.
type ForecastDetailDTO struct {
	ArrivalHistogram ForecastHistogramDTO `json:"arrivalHistogram"`
	PosteriorLines   []ForecastLineDTO    `json:"posteriorLines"`
}

// ForecastHistogramDTO counts simulated finishes by date.
type ForecastHistogramDTO struct {
	Bins       []ForecastHistogramBinDTO `json:"bins"`
	NeverCount int                       `json:"neverCount"`
}

// ForecastHistogramBinDTO is one date range of ForecastHistogramDTO.
type ForecastHistogramBinDTO struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Count int       `json:"count"`
}

// ForecastLineDTO is one possible path to the target.
type ForecastLineDTO struct {
	Points []ForecastPointDTO `json:"points"`
}

// ForecastPointDTO mirrors AppForecastPoint.
type ForecastPointDTO struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// ForecastRunDTO mirrors AppForecastRun.
type ForecastRunDTO struct {
	ForecastRunUUID string               `json:"forecastRunUuid"`
	ProjectUUID     string               `json:"projectUuid"`
	Status          string               `json:"status"`
	Method          string               `json:"method"`
	GeneratedAt     string               `json:"generatedAt"`
	InputCount      int                  `json:"inputCount"`
	SampleCount     int                  `json:"sampleCount"`
	Seed            int64                `json:"seed"`
	ForecastFrom    string               `json:"forecastFrom,omitempty"`
	Percentiles     map[string]string    `json:"percentiles"`
	Warnings        []ForecastWarningDTO `json:"warnings,omitempty"`
	Provenance      map[string]string    `json:"provenance"`
	Counter         json.RawMessage      `json:"counter,omitempty"`
}

// ForecastStoryDTO mirrors AppForecastStory.
type ForecastStoryDTO struct {
	ProjectUUID         string                 `json:"projectUuid"`
	ProjectName         string                 `json:"projectName"`
	ProjectKind         string                 `json:"projectKind"`
	State               string                 `json:"state"`
	CurrentSnapshotUUID string                 `json:"currentSnapshotUuid,omitempty"`
	Truncated           bool                   `json:"truncated"`
	Target              ForecastStoryTargetDTO `json:"target"`
	Observations        []StoryObservationDTO  `json:"observations"`
	Snapshots           []StorySnapshotDTO     `json:"snapshots"`
	Delivery            StoryDeliveryDTO       `json:"delivery"`
	Presentation        json.RawMessage        `json:"presentation"`
	Trust               StoryTrustDTO          `json:"trust"`
	Provenance          StoryProvenanceDTO     `json:"provenance"`
}

// ForecastStoryTargetDTO is target metadata inside ForecastStoryDTO.
type ForecastStoryTargetDTO struct {
	Available bool    `json:"available"`
	Label     string  `json:"label"`
	Value     float64 `json:"value"`
	Deadline  string  `json:"deadline,omitempty"`
}

// StoryObservationDTO is a single observation inside ForecastStoryDTO.
type StoryObservationDTO struct {
	ObservedAt string  `json:"observedAt"`
	Value      float64 `json:"value"`
}

// StorySnapshotDTO is a single forecast snapshot inside ForecastStoryDTO.
type StorySnapshotDTO struct {
	RunUUID           string               `json:"runUuid"`
	AsOfAt            string               `json:"asOfAt"`
	GeneratedAt       string               `json:"generatedAt"`
	InputCount        int                  `json:"inputCount"`
	IntervalState     string               `json:"intervalState"`
	Method            string               `json:"method"`
	Movement          string               `json:"movement"`
	OutputProbability *float64             `json:"outputProbability,omitempty"`
	Percentiles       map[string]string    `json:"percentiles"`
	SampleCount       int                  `json:"sampleCount"`
	Status            string               `json:"status"`
	Warnings          []ForecastWarningDTO `json:"warnings,omitempty"`
}

// StoryDeliveryDTO holds delivery estimates in ForecastStoryDTO.
type StoryDeliveryDTO struct {
	TargetDate string                   `json:"targetDate,omitempty"`
	Estimates  []StoryEstimateRecordDTO `json:"estimates"`
}

// StoryEstimateRecordDTO is an estimate row inside ForecastStoryDTO.
type StoryEstimateRecordDTO struct {
	EstimatedAt  string `json:"estimatedAt"`
	Low          string `json:"low"`
	High         string `json:"high"`
	Note         string `json:"note,omitempty"`
	WidthDays    int    `json:"widthDays"`
	MovementDays *int   `json:"movementDays,omitempty"`
}

// StoryTrustDTO summarizes story trust state.
type StoryTrustDTO struct {
	State            string `json:"state"`
	Evidence         string `json:"evidence"`
	ObservationCount int    `json:"observationCount"`
	SnapshotCount    int    `json:"snapshotCount"`
}

// StoryProvenanceDTO summarizes story provenance.
type StoryProvenanceDTO struct {
	Owner        string `json:"owner"`
	GeneratedAt  string `json:"generatedAt"`
	LatestEngine string `json:"latestEngine,omitempty"`
}

// ModelInputSourceDTO mirrors AppModelInputSource.
type ModelInputSourceDTO struct {
	Kind        string `json:"kind"`
	ProjectUUID string `json:"projectUuid"`
	Field       string `json:"field"`
}

// BoundInputDTO mirrors AppModelBoundInput.
type BoundInputDTO struct {
	Quantity            string              `json:"quantity"`
	Source              ModelInputSourceDTO `json:"source"`
	State               string              `json:"state"`
	Value               *float64            `json:"value,omitempty"`
	ForecastRunUUID     string              `json:"forecastRunUuid,omitempty"`
	ForecastGeneratedAt string              `json:"forecastGeneratedAt,omitempty"`
	Detail              string              `json:"detail,omitempty"`
}

// ModelDecisionDTO mirrors AppModelDecision.
type ModelDecisionDTO struct {
	Output            string   `json:"output"`
	Threshold         float64  `json:"threshold"`
	ValuePerUnit      float64  `json:"valuePerUnit"`
	MinimumWorthwhile *float64 `json:"minimumWorthwhile,omitempty"`
}

// ModelInputOverrideDTO is a calculator input override.
type ModelInputOverrideDTO struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ModelRunDTO mirrors AppModelRun.
type ModelRunDTO struct {
	RunUUID               string               `json:"runUuid"`
	ModelUUID             string               `json:"modelUuid"`
	VersionNumber         int                  `json:"versionNumber"`
	Trigger               string               `json:"trigger"`
	SourceForecastRunUUID string               `json:"sourceForecastRunUuid,omitempty"`
	Seed                  int64                `json:"seed"`
	SampleCount           int                  `json:"sampleCount"`
	CreatedAt             string               `json:"createdAt"`
	SensitivityOutput     string               `json:"sensitivityOutput,omitempty"`
	Decision              *ModelDecisionDTO    `json:"decision,omitempty"`
	Quantities            json.RawMessage      `json:"quantities"`
	Sensitivity           json.RawMessage      `json:"sensitivity,omitempty"`
	Information           json.RawMessage      `json:"information,omitempty"`
	BoundInputs           []BoundInputDTO      `json:"boundInputs"`
	QueuedRunFailure      *QueuedRunFailureDTO `json:"queuedRunFailure,omitempty"`
}

// ModelCalculateResultDTO mirrors AppModelCalculateResult.
type ModelCalculateResultDTO struct {
	ModelUUID     string          `json:"modelUuid"`
	VersionNumber int             `json:"versionNumber"`
	Seed          int64           `json:"seed"`
	SampleCount   int             `json:"sampleCount"`
	Quantities    json.RawMessage `json:"quantities"`
}

// AlertRuleSpecDTO mirrors AppAlertRuleSpec.
type AlertRuleSpecDTO struct {
	Type        string   `json:"type"`
	Threshold   *float64 `json:"threshold,omitempty"`
	ModelOutput string   `json:"modelOutput,omitempty"`
	StaleDays   *int     `json:"staleDays,omitempty"`
}

// AlertRuleDTO mirrors AppAlertRule.
type AlertRuleDTO struct {
	AlertRuleSpecDTO
	RuleUUID     string `json:"ruleUuid"`
	ConditionMet bool   `json:"conditionMet"`
	Crossings    int    `json:"crossings"`
	CreatedAt    string `json:"createdAt"`
}

// AlertWebhookDTO mirrors AppAlertWebhook.
type AlertWebhookDTO struct {
	WebhookUUID string `json:"webhookUuid"`
	Kind        string `json:"kind"`
	Endpoint    string `json:"endpoint"`
	CreatedAt   string `json:"createdAt"`
}

// AlertWebhookCreatedDTO mirrors AppAlertWebhookCreated.
type AlertWebhookCreatedDTO struct {
	Webhook       AlertWebhookDTO `json:"webhook"`
	SigningSecret string          `json:"signingSecret"`
}

// AlertSubscriptionDTO mirrors AppAlertSubscription.
type AlertSubscriptionDTO struct {
	SubscriptionUUID string `json:"subscriptionUuid"`
	CreatedAt        string `json:"createdAt"`
}

// AlertSettingsDTO mirrors AppAlertSettings.
type AlertSettingsDTO struct {
	Rules             []AlertRuleDTO        `json:"rules"`
	Webhooks          []AlertWebhookDTO     `json:"webhooks"`
	Subscription      *AlertSubscriptionDTO `json:"subscription,omitempty"`
	DeliveryAvailable bool                  `json:"deliveryAvailable"`
}

// AlertDeliveryDTO mirrors AppAlertDelivery.
type AlertDeliveryDTO struct {
	DeliveryUUID   string `json:"deliveryUuid"`
	RuleUUID       string `json:"ruleUuid"`
	RuleType       string `json:"ruleType"`
	Crossing       int    `json:"crossing"`
	Channel        string `json:"channel"`
	WebhookUUID    string `json:"webhookUuid,omitempty"`
	Outcome        string `json:"outcome"`
	Attempts       int    `json:"attempts"`
	LastErrorClass string `json:"lastErrorClass,omitempty"`
	LastStatusCode *int   `json:"lastStatusCode,omitempty"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
}

// AlertDeliveryListDTO mirrors AppAlertDeliveryList.
type AlertDeliveryListDTO struct {
	Deliveries []AlertDeliveryDTO `json:"deliveries"`
}

// Request DTOs.

// CreateItemRequest mirrors AppItemCreateRequest.
type CreateItemRequest struct {
	Kind               string                    `json:"kind"`
	IdleExpirySeconds  *int                      `json:"idleExpirySeconds,omitempty"`
	Name               string                    `json:"name,omitempty"`
	MeasurementProject *CreateMeasurementRequest `json:"measurementProject,omitempty"`
	UncertaintyModel   *CreateModelRequest       `json:"uncertaintyModel,omitempty"`
}

// CreateMeasurementRequest mirrors AppMeasurementProjectCreate.
type CreateMeasurementRequest struct {
	Kind        string                `json:"kind"`
	Name        string                `json:"name"`
	Description string                `json:"description,omitempty"`
	StartValue  *float64              `json:"startValue,omitempty"`
	StartedAt   string                `json:"startedAt,omitempty"`
	Series      []CreateSeriesRequest `json:"series"`
	Target      CreateTargetRequest   `json:"target"`
}

// CreateSeriesRequest mirrors AppMeasurementSeriesCreate.
type CreateSeriesRequest struct {
	SeriesCode          string `json:"seriesCode"`
	Name                string `json:"name"`
	UnitSlug            string `json:"unitSlug"`
	UnitLabel           string `json:"unitLabel,omitempty"`
	CompletionDirection string `json:"completionDirection"`
	Source              string `json:"source"`
}

// CreateTargetRequest mirrors AppMeasurementTargetCreate.
type CreateTargetRequest struct {
	TargetCode  string  `json:"targetCode"`
	Name        string  `json:"name"`
	TargetValue float64 `json:"targetValue"`
	TargetDate  string  `json:"targetDate,omitempty"`
	State       string  `json:"state"`
}

// CreateModelRequest mirrors AppModelCreate.
type CreateModelRequest struct {
	Name          string          `json:"name"`
	Description   string          `json:"description,omitempty"`
	Quantities    json.RawMessage `json:"quantities,omitempty"`
	Note          string          `json:"note,omitempty"`
	copyLinksFrom int64           // version whose source links a copy keeps
}

// UpdateSettingsRequest mirrors AppItemSettingsRequest.
type UpdateSettingsRequest struct {
	Name              *string               `json:"name,omitempty"`
	IdleExpirySeconds *int                  `json:"idleExpirySeconds,omitempty"`
	Project           *UpdateProjectRequest `json:"project,omitempty"`
}

// UpdateProjectRequest mirrors AppProjectUpdateRequest.
type UpdateProjectRequest struct {
	Name               *string  `json:"name,omitempty"`
	Description        *string  `json:"description,omitempty"`
	Status             *string  `json:"status,omitempty"`
	DefinitionOfDone   *string  `json:"definitionOfDone,omitempty"`
	DeliveryTargetDate *string  `json:"deliveryTargetDate,omitempty"`
	ForecastMethod     *string  `json:"forecastMethod,omitempty"`
	RunSimilar         *bool    `json:"runSimilar,omitempty"`
	StartValue         *float64 `json:"startValue,omitempty"`
	StartedAt          *string  `json:"startedAt,omitempty"`
}

// MeasurementRowRequest mirrors AppMeasurementRow.
type MeasurementRowRequest struct {
	SeriesUUID      string  `json:"seriesUuid,omitempty"`
	ObservedAt      string  `json:"observedAt"`
	Value           float64 `json:"value"`
	IdempotencyKey  string  `json:"idempotencyKey,omitempty"`
	ObservationUUID string  `json:"observationUuid,omitempty"`
}

// MeasurementBulkRequest mirrors AppMeasurementBulkRequest.
type MeasurementBulkRequest struct {
	Rows []MeasurementRowRequest `json:"rows"`
}

// MeasurementResultDTO mirrors AppMeasurementResult.
type MeasurementResultDTO struct {
	RowIndex        int    `json:"rowIndex"`
	Success         bool   `json:"success"`
	ObservationUUID string `json:"observationUuid,omitempty"`
	Status          int    `json:"status,omitempty"`
	Title           string `json:"title,omitempty"`
	Detail          string `json:"detail,omitempty"`
}

// MeasurementBulkResponseDTO mirrors AppMeasurementBulkResponse.
type MeasurementBulkResponseDTO struct {
	ImportID            string                 `json:"importId"`
	Accepted            int                    `json:"accepted"`
	Rejected            int                    `json:"rejected"`
	Results             []MeasurementResultDTO `json:"results"`
	CompletedTargetUUID string                 `json:"completedTargetUuid,omitempty"`
}

// MeasurementCSVRequest mirrors importMeasurementsCsv request body.
type MeasurementCSVRequest struct {
	CSV string `json:"csv"`
}

// CreateRunRequest mirrors AppRunCreateRequest.
type CreateRunRequest struct {
	ProjectCode string   `json:"projectCode"`
	Name        string   `json:"name,omitempty"`
	TargetDate  string   `json:"targetDate,omitempty"`
	StartValue  *float64 `json:"startValue,omitempty"`
	StartedAt   string   `json:"startedAt,omitempty"`
}

// CreateEstimateRequest mirrors AppEstimateCreateRequest.
type CreateEstimateRequest struct {
	EstimatedAt string `json:"estimatedAt,omitempty"`
	LowDate     string `json:"lowDate"`
	HighDate    string `json:"highDate"`
	Note        string `json:"note,omitempty"`
}

// CompleteProjectRequest mirrors AppProjectCompleteRequest.
type CompleteProjectRequest struct {
	CompletedAt string `json:"completedAt"`
}

// AddEntryRequest mirrors AppLinkCollectionEntryAddRequest.
type AddEntryRequest struct {
	Token string `json:"token"`
}

// RunForecastRequest mirrors AppForecastRunRequest.
type RunForecastRequest struct {
	Seed         *int64 `json:"seed,omitempty"`
	SampleCount  *int   `json:"sampleCount,omitempty"`
	Method       string `json:"method,omitempty"`
	ForecastFrom string `json:"forecastFrom,omitempty"`
}

// PlanUpdatePartRequest is a part inside PlanUpdateRequest.
type PlanUpdatePartRequest struct {
	ItemUUID      string   `json:"itemUuid"`
	Required      bool     `json:"required"`
	Prerequisites []string `json:"prerequisites"`
	LinkToken     string   `json:"linkToken,omitempty"`
}

// PlanUpdateRequest mirrors AppPlanUpdate.
type PlanUpdateRequest struct {
	ExpectedRevision int64                   `json:"expectedRevision"`
	Deadline         *string                 `json:"deadline,omitempty"`
	Parts            []PlanUpdatePartRequest `json:"parts"`
}

// ModelVersionCreateRequest mirrors AppModelVersionCreateRequest.
type ModelVersionCreateRequest struct {
	Quantities json.RawMessage `json:"quantities"`
	// CounterLinks adds links to the ones kept from the previous version. An empty list drops them all.
	CounterLinks []string `json:"counterLinks,omitempty"`
	// ExpectedVersion is the latest version the editor saw, 0 for none. Omitted skips the check.
	ExpectedVersion *int   `json:"expectedVersion,omitempty"`
	Note            string `json:"note,omitempty"`
}

// ModelCopyRequest mirrors AppModelCopyRequest.
type ModelCopyRequest struct {
	Name          string `json:"name,omitempty"`
	VersionNumber int    `json:"versionNumber,omitempty"`
}

// ModelRunRequest mirrors AppModelRunRequest.
type ModelRunRequest struct {
	VersionNumber     int               `json:"versionNumber,omitempty"`
	Seed              int64             `json:"seed"`
	SampleCount       int               `json:"sampleCount,omitempty"`
	SensitivityOutput string            `json:"sensitivityOutput,omitempty"`
	Decision          *ModelDecisionDTO `json:"decision,omitempty"`
}

// ModelCalculateRequest mirrors AppModelCalculateRequest.
type ModelCalculateRequest struct {
	VersionNumber int                     `json:"versionNumber,omitempty"`
	Seed          *int64                  `json:"seed,omitempty"`
	SampleCount   *int                    `json:"sampleCount,omitempty"`
	Inputs        []ModelInputOverrideDTO `json:"inputs,omitempty"`
	Outputs       []string                `json:"outputs"`
}

// CreateWebhookRequest mirrors AppAlertWebhookCreateRequest.
type CreateWebhookRequest struct {
	Endpoint string `json:"endpoint"`
}

// CreateSlackRequest mirrors AppAlertSlackCreateRequest.
type CreateSlackRequest struct {
	WebhookURL string `json:"webhookUrl"`
}

// ProblemResponse is the problem+json HTTP payload.
type ProblemResponse struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title,omitempty"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	Code   string `json:"code"`
}

// PruneRunsResult summarizes runs removed by retention pruning.
type PruneRunsResult struct {
	ForecastRunsDeleted     int64
	PlanForecastRunsDeleted int64
	ModelRunsDeleted        int64
}

// HandlerConfig configures the items HTTP Handler.
type HandlerConfig struct {
	VerifyAccount  AccountVerifier
	ContextAccount ContextAccountExtractor
	Now            func() time.Time
	Logger         *slog.Logger
	WriteErrorHook func(r *http.Request, err error)
}

// Export/Import (C2) bundle types.

// ExportBundle is the idempotent C2 import format preserving Custd UUIDs and link hashes.
type ExportBundle struct {
	Items              []ExportItem              `json:"items"`
	Links              []ExportItemLink          `json:"links"`
	CollectionEntries  []ExportCollectionEntry   `json:"collectionEntries,omitempty"`
	Projects           []ExportMeasurementProj   `json:"measurementProjects,omitempty"`
	Series             []ExportMeasurementSeries `json:"measurementSeries,omitempty"`
	Runs               []ExportMeasurementRun    `json:"measurementRuns,omitempty"`
	Observations       []ExportObservation       `json:"measurementObservations,omitempty"`
	Targets            []ExportTarget            `json:"measurementTargets,omitempty"`
	Estimates          []ExportEstimate          `json:"measurementEstimates,omitempty"`
	ForecastRuns       []ExportForecastRun       `json:"measurementForecastRuns,omitempty"`
	Plans              []ExportPlan              `json:"plans,omitempty"`
	PlanParts          []ExportPlanPart          `json:"planParts,omitempty"`
	PlanDependencies   []ExportPlanDependency    `json:"planDependencies,omitempty"`
	PlanForecastRuns   []ExportPlanForecastRun   `json:"planForecastRuns,omitempty"`
	Models             []ExportUncertaintyModel  `json:"uncertaintyModels,omitempty"`
	ModelVersions      []ExportModelVersion      `json:"uncertaintyModelVersions,omitempty"`
	ModelRuns          []ExportModelRun          `json:"uncertaintyModelRuns,omitempty"`
	ModelInputBindings []ExportModelInputBinding `json:"uncertaintyModelInputBindings,omitempty"`
	AlertRules         []ExportAlertRule         `json:"alertRules,omitempty"`
	AlertWebhooks      []ExportAlertWebhook      `json:"alertWebhooks,omitempty"`
	AlertSubscriptions []ExportAlertSubscription `json:"alertSubscriptions,omitempty"`
	AlertDeliveries    []ExportAlertDelivery     `json:"alertDeliveries,omitempty"`
}

// ExportItem is a single dw_items row in ExportBundle.
type ExportItem struct {
	UUID              string    `json:"uuid"`
	Kind              string    `json:"kind"`
	OwnerPrincipalID  *string   `json:"ownerPrincipalId,omitempty"`
	Name              *string   `json:"name,omitempty"`
	Revision          int64     `json:"revision"`
	IdleExpirySeconds int       `json:"idleExpirySeconds"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	ExpiresAt         time.Time `json:"expiresAt"`
}

// ExportItemLink preserves exact token_hash and recoverable share_token.
type ExportItemLink struct {
	UUID       string    `json:"uuid"`
	ItemUUID   string    `json:"itemUuid"`
	LinkRole   string    `json:"linkRole"`
	TokenHash  string    `json:"tokenHash"`
	ShareToken *string   `json:"shareToken,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// ExportCollectionEntry is a dw_link_collection_entries row.
type ExportCollectionEntry struct {
	UUID               string    `json:"uuid"`
	CollectionItemUUID string    `json:"collectionItemUuid"`
	LinkUUID           string    `json:"linkUuid"`
	EntryOrder         int       `json:"entryOrder"`
	CreatedAt          time.Time `json:"createdAt"`
}

// ExportMeasurementProj is a dw_measurement_projects row.
type ExportMeasurementProj struct {
	UUID               string     `json:"uuid"`
	ItemUUID           string     `json:"itemUuid"`
	ProjectCode        string     `json:"projectCode"`
	Kind               string     `json:"kind"`
	Status             string     `json:"status"`
	Name               string     `json:"name"`
	Description        string     `json:"description"`
	DefinitionOfDone   string     `json:"definitionOfDone"`
	DeliveryTargetDate *time.Time `json:"deliveryTargetDate,omitempty"`
	CompletedAt        *time.Time `json:"completedAt,omitempty"`
	SeriesRootUUID     *string    `json:"seriesRootUuid,omitempty"`
	RunSimilar         bool       `json:"runSimilar"`
	ForecastMethod     string     `json:"forecastMethod"`
	CreatedAt          time.Time  `json:"createdAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
}

// ExportMeasurementSeries is a dw_measurement_series row.
type ExportMeasurementSeries struct {
	UUID                string    `json:"uuid"`
	ItemUUID            string    `json:"itemUuid"`
	ProjectUUID         string    `json:"projectUuid"`
	SeriesCode          string    `json:"seriesCode"`
	Name                string    `json:"name"`
	UnitSlug            string    `json:"unitSlug"`
	UnitLabel           *string   `json:"unitLabel,omitempty"`
	CompletionDirection string    `json:"completionDirection"`
	Source              string    `json:"source"`
	CreatedAt           time.Time `json:"createdAt"`
}

// ExportMeasurementRun is a dw_measurement_runs row.
type ExportMeasurementRun struct {
	UUID        string     `json:"uuid"`
	ItemUUID    string     `json:"itemUuid"`
	ProjectUUID string     `json:"projectUuid"`
	ProjectCode string     `json:"projectCode"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	TargetDate  *time.Time `json:"targetDate,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// ExportObservation is a dw_measurement_observations row.
type ExportObservation struct {
	UUID           string    `json:"uuid"`
	ItemUUID       string    `json:"itemUuid"`
	ProjectUUID    string    `json:"projectUuid"`
	SeriesUUID     string    `json:"seriesUuid"`
	RunUUID        *string   `json:"runUuid,omitempty"`
	IdempotencyKey *string   `json:"idempotencyKey,omitempty"`
	ObservedAt     time.Time `json:"observedAt"`
	Value          float64   `json:"value"`
	CreatedAt      time.Time `json:"createdAt"`
}

// ExportTarget is a dw_measurement_targets row.
type ExportTarget struct {
	UUID        string     `json:"uuid"`
	ItemUUID    string     `json:"itemUuid"`
	ProjectUUID string     `json:"projectUuid"`
	TargetCode  string     `json:"targetCode"`
	Name        string     `json:"name"`
	TargetValue float64    `json:"targetValue"`
	TargetDate  *time.Time `json:"targetDate,omitempty"`
	State       string     `json:"state"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// ExportEstimate is a dw_measurement_estimates row.
type ExportEstimate struct {
	UUID        string    `json:"uuid"`
	ItemUUID    string    `json:"itemUuid"`
	ProjectUUID string    `json:"projectUuid"`
	EstimatedAt time.Time `json:"estimatedAt"`
	LowDate     time.Time `json:"lowDate"`
	HighDate    time.Time `json:"highDate"`
	Note        string    `json:"note"`
	CreatedAt   time.Time `json:"createdAt"`
}

// ExportForecastRun is a dw_measurement_forecast_runs row.
type ExportForecastRun struct {
	UUID         string          `json:"uuid"`
	ItemUUID     string          `json:"itemUuid"`
	ProjectUUID  string          `json:"projectUuid"`
	Status       string          `json:"status"`
	Method       string          `json:"method"`
	Seed         int64           `json:"seed"`
	SampleCount  int             `json:"sampleCount"`
	InputCount   int             `json:"inputCount"`
	ForecastFrom *time.Time      `json:"forecastFrom,omitempty"`
	GeneratedAt  time.Time       `json:"generatedAt"`
	ResultJSON   json.RawMessage `json:"resultJson"`
	StoryJSON    json.RawMessage `json:"storyJson,omitempty"`
	CreatedAt    time.Time       `json:"createdAt"`
}

// ExportPlan is a dw_plans row.
type ExportPlan struct {
	UUID      string     `json:"uuid"`
	ItemUUID  string     `json:"itemUuid"`
	Name      string     `json:"name"`
	Revision  int64      `json:"revision"`
	Deadline  *time.Time `json:"deadline,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// ExportPlanPart is a dw_plan_parts row.
type ExportPlanPart struct {
	UUID         string    `json:"uuid"`
	ItemUUID     string    `json:"itemUuid"`
	PlanUUID     string    `json:"planUuid"`
	PartItemUUID string    `json:"partItemUuid"`
	PartLinkUUID *string   `json:"partLinkUuid,omitempty"`
	Required     bool      `json:"required"`
	PartOrder    int       `json:"partOrder"`
	CreatedAt    time.Time `json:"createdAt"`
}

// ExportPlanDependency is a dw_plan_dependencies row.
type ExportPlanDependency struct {
	UUID             string    `json:"uuid"`
	ItemUUID         string    `json:"itemUuid"`
	PlanUUID         string    `json:"planUuid"`
	PartItemUUID     string    `json:"partItemUuid"`
	PrerequisiteUUID string    `json:"prerequisiteUuid"`
	CreatedAt        time.Time `json:"createdAt"`
}

// ExportPlanForecastRun is a dw_plan_forecast_runs row.
type ExportPlanForecastRun struct {
	UUID       string          `json:"uuid"`
	ItemUUID   string          `json:"itemUuid"`
	PlanUUID   string          `json:"planUuid"`
	Revision   int64           `json:"revision"`
	AsOf       time.Time       `json:"asOf"`
	ResultJSON json.RawMessage `json:"resultJson"`
	CreatedAt  time.Time       `json:"createdAt"`
}

// ExportUncertaintyModel is a dw_uncertainty_models row.
type ExportUncertaintyModel struct {
	UUID              string          `json:"uuid"`
	ItemUUID          string          `json:"itemUuid"`
	Name              string          `json:"name"`
	Description       string          `json:"description"`
	LatestVersion     int             `json:"latestVersion"`
	QueuedFailureJSON json.RawMessage `json:"queuedFailureJson,omitempty"`
	CreatedAt         time.Time       `json:"createdAt"`
	UpdatedAt         time.Time       `json:"updatedAt"`
}

// ExportModelVersion is a dw_uncertainty_model_versions row.
type ExportModelVersion struct {
	UUID           string          `json:"uuid"`
	ItemUUID       string          `json:"itemUuid"`
	ModelUUID      string          `json:"modelUuid"`
	VersionNumber  int             `json:"versionNumber"`
	Note           string          `json:"note"`
	QuantitiesJSON json.RawMessage `json:"quantitiesJson"`
	CreatedAt      time.Time       `json:"createdAt"`
}

// ExportModelRun is a dw_uncertainty_model_runs row.
type ExportModelRun struct {
	UUID                  string          `json:"uuid"`
	ItemUUID              string          `json:"itemUuid"`
	ModelUUID             string          `json:"modelUuid"`
	VersionNumber         int             `json:"versionNumber"`
	Trigger               string          `json:"trigger"`
	SourceForecastRunUUID *string         `json:"sourceForecastRunUuid,omitempty"`
	Seed                  int64           `json:"seed"`
	SampleCount           int             `json:"sampleCount"`
	ResultJSON            json.RawMessage `json:"resultJson"`
	CreatedAt             time.Time       `json:"createdAt"`
}

// ExportModelInputBinding is a dw_uncertainty_model_input_bindings row.
type ExportModelInputBinding struct {
	UUID              string    `json:"uuid"`
	ItemUUID          string    `json:"itemUuid"`
	ModelUUID         string    `json:"modelUuid"`
	VersionUUID       string    `json:"versionUuid"`
	QuantityName      string    `json:"quantityName"`
	SourceKind        string    `json:"sourceKind"`
	SourceProjectUUID string    `json:"sourceProjectUuid"`
	SourceField       string    `json:"sourceField"`
	SourceLinkUUID    *string   `json:"sourceLinkUuid,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
}

// ExportAlertRule is a dw_item_alert_rules row.
type ExportAlertRule struct {
	UUID         string    `json:"uuid"`
	ItemUUID     string    `json:"itemUuid"`
	RuleType     string    `json:"ruleType"`
	Threshold    *float64  `json:"threshold,omitempty"`
	ModelOutput  *string   `json:"modelOutput,omitempty"`
	StaleDays    *int      `json:"staleDays,omitempty"`
	ConditionMet bool      `json:"conditionMet"`
	Crossings    int       `json:"crossings"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// ExportAlertWebhook is a dw_item_alert_webhooks row.
type ExportAlertWebhook struct {
	UUID          string    `json:"uuid"`
	ItemUUID      string    `json:"itemUuid"`
	Kind          string    `json:"kind"`
	Endpoint      string    `json:"endpoint"`
	SigningSecret string    `json:"signingSecret"`
	CreatedAt     time.Time `json:"createdAt"`
}

// ExportAlertSubscription is a dw_item_alert_subscriptions row.
type ExportAlertSubscription struct {
	UUID        string    `json:"uuid"`
	ItemUUID    string    `json:"itemUuid"`
	PrincipalID string    `json:"principalId"`
	Email       string    `json:"email"`
	CreatedAt   time.Time `json:"createdAt"`
}

// ExportAlertDelivery is a dw_item_alert_deliveries row.
type ExportAlertDelivery struct {
	UUID           string    `json:"uuid"`
	ItemUUID       string    `json:"itemUuid"`
	RuleUUID       string    `json:"ruleUuid"`
	RuleType       string    `json:"ruleType"`
	Crossing       int       `json:"crossing"`
	Channel        string    `json:"channel"`
	WebhookUUID    *string   `json:"webhookUuid,omitempty"`
	Outcome        string    `json:"outcome"`
	Attempts       int       `json:"attempts"`
	LastErrorClass *string   `json:"lastErrorClass,omitempty"`
	LastStatusCode *int      `json:"lastStatusCode,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// ImportSummary is printed by cmd/import after an idempotent import run.
type ImportSummary struct {
	ItemsImported int            `json:"itemsImported"`
	ItemsSkipped  int            `json:"itemsSkipped"`
	LinksImported int            `json:"linksImported"`
	CountsByKind  map[string]int `json:"countsByKind"`
}
