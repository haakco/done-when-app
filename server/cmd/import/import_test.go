package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/migrations"
)

func TestImportIdempotentAndPreservesLinkTokens(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test postgres: %v", err)
	}
	defer pool.Close()
	if _, err := migrations.Apply(ctx, pool, time.Now().UTC()); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(24 * time.Hour)
	ownerTok := "legacy-owner-token-" + uuid.NewString()
	shareTok := "legacy-share-token-" + uuid.NewString()

	mpItemUUID := uuid.NewString()
	dashItemUUID := uuid.NewString()
	planItemUUID := uuid.NewString()
	modItemUUID := uuid.NewString()

	mpShareLinkUUID := uuid.NewString()
	mpOwnerLinkUUID := uuid.NewString()
	dashOwnerLinkUUID := uuid.NewString()
	planOwnerLinkUUID := uuid.NewString()
	modOwnerLinkUUID := uuid.NewString()

	projUUID := uuid.NewString()
	seriesUUID := uuid.NewString()
	runUUID := uuid.NewString()
	planUUID := uuid.NewString()
	modelUUID := uuid.NewString()
	verUUID := uuid.NewString()
	ruleUUID := uuid.NewString()
	whUUID := uuid.NewString()
	mpName := "Imported Counter"
	dashName := "Imported Dash"
	planName := "Imported Plan"
	modName := "Imported Model"
	ownerPrincipal := "legacy-user-1"
	thresh := 0.6

	bundle := items.ExportBundle{
		Items: []items.ExportItem{
			{UUID: mpItemUUID, Kind: items.KindMeasurementProject, OwnerPrincipalID: &ownerPrincipal, Name: &mpName, Revision: 3, IdleExpirySeconds: 86400, CreatedAt: now, UpdatedAt: now, ExpiresAt: expires},
			{UUID: dashItemUUID, Kind: items.KindLinkCollection, Name: &dashName, Revision: 1, IdleExpirySeconds: 86400, CreatedAt: now, UpdatedAt: now, ExpiresAt: expires},
			{UUID: planItemUUID, Kind: items.KindPlan, Name: &planName, Revision: 2, IdleExpirySeconds: 86400, CreatedAt: now, UpdatedAt: now, ExpiresAt: expires},
			{UUID: modItemUUID, Kind: items.KindUncertaintyModel, Name: &modName, Revision: 1, IdleExpirySeconds: 86400, CreatedAt: now, UpdatedAt: now, ExpiresAt: expires},
		},
		Links: []items.ExportItemLink{
			{UUID: mpOwnerLinkUUID, ItemUUID: mpItemUUID, LinkRole: items.RoleOwner, TokenHash: items.HashToken(ownerTok), CreatedAt: now},
			{UUID: mpShareLinkUUID, ItemUUID: mpItemUUID, LinkRole: items.RoleShare, TokenHash: items.HashToken(shareTok), ShareToken: &shareTok, CreatedAt: now},
			{UUID: dashOwnerLinkUUID, ItemUUID: dashItemUUID, LinkRole: items.RoleOwner, TokenHash: items.HashToken("dash-" + ownerTok), CreatedAt: now},
			{UUID: planOwnerLinkUUID, ItemUUID: planItemUUID, LinkRole: items.RoleOwner, TokenHash: items.HashToken("plan-" + ownerTok), CreatedAt: now},
			{UUID: modOwnerLinkUUID, ItemUUID: modItemUUID, LinkRole: items.RoleOwner, TokenHash: items.HashToken("mod-" + ownerTok), CreatedAt: now},
		},
		CollectionEntries: []items.ExportCollectionEntry{
			{UUID: uuid.NewString(), CollectionItemUUID: dashItemUUID, LinkUUID: mpShareLinkUUID, EntryOrder: 0, CreatedAt: now},
		},
		Projects: []items.ExportMeasurementProj{
			{UUID: projUUID, ItemUUID: mpItemUUID, ProjectCode: "imp-1", Kind: "deadline_forecast", Status: "active", Name: mpName, ForecastMethod: items.ForecastMethodBayesian, CreatedAt: now, UpdatedAt: now},
		},
		Series: []items.ExportMeasurementSeries{
			{UUID: seriesUUID, ItemUUID: mpItemUUID, ProjectUUID: projUUID, SeriesCode: "value", Name: "tasks", UnitSlug: "unitless", CompletionDirection: "increase", Source: "manual", CreatedAt: now},
		},
		Runs: []items.ExportMeasurementRun{
			{UUID: runUUID, ItemUUID: mpItemUUID, ProjectUUID: projUUID, ProjectCode: "imp-1", Name: mpName, Status: "active", CreatedAt: now, UpdatedAt: now},
		},
		Observations: []items.ExportObservation{
			{UUID: uuid.NewString(), ItemUUID: mpItemUUID, ProjectUUID: projUUID, SeriesUUID: seriesUUID, RunUUID: &runUUID, ObservedAt: now.Add(-time.Hour), Value: 4, CreatedAt: now},
		},
		Targets: []items.ExportTarget{
			{UUID: uuid.NewString(), ItemUUID: mpItemUUID, ProjectUUID: projUUID, TargetCode: "done", Name: mpName, TargetValue: 10, State: "active", CreatedAt: now, UpdatedAt: now},
		},
		ForecastRuns: []items.ExportForecastRun{
			{UUID: uuid.NewString(), ItemUUID: mpItemUUID, ProjectUUID: projUUID, Status: "completed", Method: items.ForecastMethodBayesian, Seed: 1, SampleCount: 100, InputCount: 1, GeneratedAt: now, ResultJSON: json.RawMessage(`{"forecastRunUuid":"` + uuid.NewString() + `","projectUuid":"` + projUUID + `","status":"completed","method":"bayesian_linear_regression","generatedAt":"` + now.Format(time.RFC3339) + `","inputCount":1,"sampleCount":100,"seed":1,"percentiles":{"p50":"2026-12-30T00:00:00Z"},"provenance":{}}`), CreatedAt: now},
		},
		Plans: []items.ExportPlan{
			{UUID: planUUID, ItemUUID: planItemUUID, Name: planName, Revision: 2, CreatedAt: now, UpdatedAt: now},
		},
		PlanParts: []items.ExportPlanPart{
			{UUID: uuid.NewString(), ItemUUID: planItemUUID, PlanUUID: planUUID, PartItemUUID: mpItemUUID, PartLinkUUID: &mpShareLinkUUID, Required: true, PartOrder: 0, CreatedAt: now},
		},
		Models: []items.ExportUncertaintyModel{
			{UUID: modelUUID, ItemUUID: modItemUUID, Name: modName, LatestVersion: 1, CreatedAt: now, UpdatedAt: now},
		},
		ModelVersions: []items.ExportModelVersion{
			{UUID: verUUID, ItemUUID: modItemUUID, ModelUUID: modelUUID, VersionNumber: 1, QuantitiesJSON: json.RawMessage(`[{"name":"x","kind":"input","input":{"shape":"point","value":5}}]`), CreatedAt: now},
		},
		AlertRules: []items.ExportAlertRule{
			{UUID: ruleUUID, ItemUUID: mpItemUUID, RuleType: items.AlertRuleDeadlineProbabilityBelow, Threshold: &thresh, CreatedAt: now, UpdatedAt: now},
		},
		AlertWebhooks: []items.ExportAlertWebhook{
			{UUID: whUUID, ItemUUID: mpItemUUID, Kind: items.AlertDestWebhook, Endpoint: "https://example.com/wh", SigningSecret: "sec", CreatedAt: now},
		},
		AlertDeliveries: []items.ExportAlertDelivery{
			{UUID: uuid.NewString(), ItemUUID: mpItemUUID, RuleUUID: ruleUUID, RuleType: items.AlertRuleDeadlineProbabilityBelow, Crossing: 1, Channel: items.AlertChannelWebhook, WebhookUUID: &whUUID, Outcome: items.AlertOutcomeSent, Attempts: 1, CreatedAt: now, UpdatedAt: now},
		},
	}

	raw, err := json.Marshal(bundle)
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}
	st := items.NewStore(pool)

	// First import.
	sum1, err := RunImport(ctx, st, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if sum1.ItemsImported != 4 || sum1.ItemsSkipped != 0 || sum1.LinksImported != 5 {
		t.Fatalf("unexpected first summary: %+v", sum1)
	}
	if sum1.CountsByKind[items.KindMeasurementProject] != 1 || sum1.CountsByKind[items.KindPlan] != 1 {
		t.Fatalf("unexpected countsByKind: %+v", sum1.CountsByKind)
	}

	// Second import writes nothing new.
	sum2, err := RunImport(ctx, st, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if sum2.ItemsImported != 0 || sum2.ItemsSkipped != 4 || sum2.LinksImported != 0 {
		t.Fatalf("expected idempotent second import, got: %+v", sum2)
	}

	// Preserved raw owner and share tokens open the exact same imported item.
	svc := items.NewService(st, nil, nil, func() time.Time { return now })
	h := items.NewHandler(svc, items.HandlerConfig{})

	read := func(tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/app/item", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	ownerRes := read(ownerTok)
	if ownerRes.Code != http.StatusOK {
		t.Fatalf("preserved owner token failed: %d %s", ownerRes.Code, ownerRes.Body.String())
	}
	var ownerDTO items.ItemReadDTO
	_ = json.Unmarshal(ownerRes.Body.Bytes(), &ownerDTO)
	if ownerDTO.Item.ItemUUID != mpItemUUID || ownerDTO.Item.Role != items.RoleOwner {
		t.Fatalf("unexpected owner read: %+v", ownerDTO.Item)
	}

	shareRes := read(shareTok)
	if shareRes.Code != http.StatusOK {
		t.Fatalf("preserved share token failed: %d %s", shareRes.Code, shareRes.Body.String())
	}
	var shareDTO items.ItemReadDTO
	_ = json.Unmarshal(shareRes.Body.Bytes(), &shareDTO)
	if shareDTO.Item.ItemUUID != mpItemUUID || shareDTO.Item.Role != items.RoleShare {
		t.Fatalf("unexpected share read: %+v", shareDTO.Item)
	}
}
