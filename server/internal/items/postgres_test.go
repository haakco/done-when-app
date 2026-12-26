package items_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/internal/testdb"
	"github.com/haakco/done-when-app/server/migrations"
)

type fakeForecaster struct{}

func (fakeForecaster) RunForecast(_ context.Context, in items.ForecastInput) (items.ForecastRunDTO, error) {
	deadlineProb := 0.42
	if len(in.Observations) >= 4 {
		deadlineProb = 0.88
	}
	counter, _ := json.Marshal(map[string]any{
		"deadlineProbability": deadlineProb,
		"completionInterval": map[string]string{
			"confidence": "0.9",
			"lower":      "2026-12-25T00:00:00Z",
			"upper":      "2026-12-28T00:00:00Z",
		},
		"pooledRunCount": in.PooledRuns,
		"detail": map[string]any{
			"arrivalHistogram": map[string]any{"bins": []any{}, "neverCount": 0},
			"posteriorLines":   []any{},
		},
	})
	return items.ForecastRunDTO{
		ForecastRunUUID: uuid.NewString(),
		ProjectUUID:     in.ProjectUUID,
		Status:          "completed",
		Method:          in.Method,
		GeneratedAt:     in.Now.UTC().Format(time.RFC3339Nano),
		InputCount:      len(in.Observations),
		SampleCount:     in.SampleCount,
		Seed:            in.Seed,
		Percentiles:     map[string]string{"p50": "2026-12-26T00:00:00Z"},
		Provenance:      map[string]string{"engine": "fake"},
		Counter:         counter,
	}, nil
}

type fakeModelCalc struct{}

func (fakeModelCalc) RunModel(_ context.Context, in items.ModelCalcInput) (items.ModelCalcOutput, error) {
	qty := json.RawMessage(`[{"name":"total","summary":{"mean":120,"stdDev":15,"percentiles":{"p5":90,"p25":110,"p50":120,"p75":130,"p95":150},"histogram":{"min":80,"max":160,"counts":[1,2,1]}}}]`)
	return items.ModelCalcOutput{
		Quantities:  qty,
		BoundInputs: []items.BoundInputDTO{},
	}, nil
}

type testEnv struct {
	pool    *pgxpool.Pool
	store   *items.Store
	svc     *items.Service
	handler *items.Handler
	nowNano atomic.Int64
}

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool := testdb.NewSchemaPool(t)
	if _, err := migrations.Apply(ctx, pool, time.Now().UTC()); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	env := &testEnv{pool: pool}
	baseNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	env.nowNano.Store(baseNow.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, env.nowNano.Load()).UTC() }
	env.store = items.NewStore(pool)
	env.svc = items.NewService(env.store, fakeForecaster{}, fakeModelCalc{}, nowFn)
	env.handler = items.NewHandler(env.svc, items.HandlerConfig{
		Now:            nowFn,
		WriteErrorHook: func(_ *http.Request, err error) { t.Logf("internal error: %v", err) },
		VerifyAccount:  testAccount,
	})
	return env
}

func testAccount(_ context.Context, tok string) (items.AccountIdentity, error) {
	switch tok {
	case "acct-a":
		return items.AccountIdentity{PrincipalID: "user-a"}, nil
	case "acct-b":
		return items.AccountIdentity{PrincipalID: "user-b"}, nil
	default:
		return items.AccountIdentity{}, items.ErrUserRefused
	}
}

func doReq(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func createCounter(t *testing.T, h http.Handler, name string, targetVal float64, expiry int, userTok string) items.ItemCreatedDTO {
	t.Helper()
	headers := map[string]string{}
	if userTok != "" {
		headers[items.UserTokenHeader] = userTok
	}
	rec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind:              items.KindMeasurementProject,
		IdleExpirySeconds: &expiry,
		MeasurementProject: &items.CreateMeasurementRequest{
			Kind: "deadline_forecast",
			Name: name,
			Series: []items.CreateSeriesRequest{{
				SeriesCode: "value", Name: "items", UnitSlug: "unitless", CompletionDirection: "increase", Source: "manual",
			}},
			Target: items.CreateTargetRequest{
				TargetCode: "done", Name: name, TargetValue: targetVal, TargetDate: "2026-12-30T00:00:00Z", State: "active",
			},
		},
	}, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create counter failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out items.ItemCreatedDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode created counter: %v", err)
	}
	return out
}

func TestOwnerShareAndCrossItemIsolation(t *testing.T) {
	env := setupTestEnv(t)
	a := createCounter(t, env.handler, "Counter A", 10, 3600, "")
	b := createCounter(t, env.handler, "Counter B", 20, 3600, "")

	// Owner reads with ETag and gets 304 on repeat.
	read1 := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + a.OwnerToken,
	})
	if read1.Code != http.StatusOK {
		t.Fatalf("owner read: %d %s", read1.Code, read1.Body.String())
	}
	etag := read1.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header")
	}
	read304 := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + a.OwnerToken,
		"If-None-Match": etag,
	})
	if read304.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", read304.Code)
	}

	// Share token can read, MUST get 403 on write.
	shareRead := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + a.ShareToken,
	})
	if shareRead.Code != http.StatusOK {
		t.Fatalf("share read: %d", shareRead.Code)
	}
	shareWrite := doReq(t, env.handler, http.MethodPatch, "/api/v1/app/item", map[string]any{"name": "Hack"}, map[string]string{
		"Authorization": "Bearer " + a.ShareToken,
	})
	if shareWrite.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for share write, got %d", shareWrite.Code)
	}

	// Link for item A MUST be refused when targeting item B.
	crossRead := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item?item="+b.Item.Item.ItemUUID, nil, map[string]string{
		"Authorization": "Bearer " + a.OwnerToken,
	})
	if crossRead.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-item read, got %d %s", crossRead.Code, crossRead.Body.String())
	}
	crossWrite := doReq(t, env.handler, http.MethodPatch, "/api/v1/app/item?item="+b.Item.Item.ItemUUID, map[string]any{"name": "Nope"}, map[string]string{
		"Authorization": "Bearer " + a.OwnerToken,
	})
	if crossWrite.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-item write, got %d", crossWrite.Code)
	}

	// Claim unowned item A as acct-a; repeat succeeds; acct-b gets 409 app_item_claimed and cannot read.
	c1 := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/claim", nil, map[string]string{
		"Authorization":       "Bearer " + a.OwnerToken,
		items.UserTokenHeader: "acct-a",
	})
	if c1.Code != http.StatusOK {
		t.Fatalf("claim by acct-a: %d %s", c1.Code, c1.Body.String())
	}
	cRepeat := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/claim", nil, map[string]string{
		"Authorization":       "Bearer " + a.OwnerToken,
		items.UserTokenHeader: "acct-a",
	})
	if cRepeat.Code != http.StatusOK {
		t.Fatalf("repeat claim by acct-a: %d", cRepeat.Code)
	}
	cOther := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/claim", nil, map[string]string{
		"Authorization":       "Bearer " + a.OwnerToken,
		items.UserTokenHeader: "acct-b",
	})
	if cOther.Code != http.StatusConflict {
		t.Fatalf("expected 409 for claim by acct-b, got %d %s", cOther.Code, cOther.Body.String())
	}
	otherRead := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item?item="+a.Item.Item.ItemUUID, nil, map[string]string{
		items.UserTokenHeader: "acct-b",
	})
	if otherRead.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when acct-b reads acct-a item, got %d", otherRead.Code)
	}

	// Link rotation invalidates old share token and activates new one.
	var shareLinkUUID string
	for _, l := range a.Item.Links {
		if l.Role == items.RoleShare {
			shareLinkUUID = l.LinkUUID
		}
	}
	rot := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/links/"+shareLinkUUID+"/rotate", nil, map[string]string{
		"Authorization": "Bearer " + a.OwnerToken,
	})
	if rot.Code != http.StatusOK {
		t.Fatalf("rotate link: %d %s", rot.Code, rot.Body.String())
	}
	var rotated items.ItemLinkRotatedDTO
	_ = json.Unmarshal(rot.Body.Bytes(), &rotated)
	oldCheck := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + a.ShareToken,
	})
	if oldCheck.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for rotated-away share token, got %d", oldCheck.Code)
	}
	newCheck := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + rotated.Token,
	})
	if newCheck.Code != http.StatusOK {
		t.Fatalf("expected 200 for new share token, got %d", newCheck.Code)
	}
}

func TestMeasurementsForecastAlertsAndExpiry(t *testing.T) {
	env := setupTestEnv(t)
	c := createCounter(t, env.handler, "Expiring Counter", 10, 120, "")
	keep := createCounter(t, env.handler, "Live Counter", 100, 86400, "")
	authOwner := map[string]string{"Authorization": "Bearer " + c.OwnerToken}

	// Add webhook + target_reached alert rule + deadline_probability_below rule.
	wh := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/alerts/webhooks", items.CreateWebhookRequest{
		Endpoint: "https://example.com/hook",
	}, authOwner)
	if wh.Code != http.StatusCreated {
		t.Fatalf("add webhook: %d %s", wh.Code, wh.Body.String())
	}
	thresh := 0.5
	if r := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/alerts/rules", items.AlertRuleSpecDTO{
		Type: items.AlertRuleDeadlineProbabilityBelow, Threshold: &thresh,
	}, authOwner); r.Code != http.StatusCreated {
		t.Fatalf("add prob rule: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/alerts/rules", items.AlertRuleSpecDTO{
		Type: items.AlertRuleTargetReached,
	}, authOwner); r.Code != http.StatusCreated {
		t.Fatalf("add target rule: %d %s", r.Code, r.Body.String())
	}

	// Add 3 CSV measurements -> forecast prob 0.42 < 0.5 triggers delivery row.
	csvBody := "2026-12-20T00:00:00Z,1\n2026-12-20T12:00:00Z,2\n2026-12-21T00:00:00Z,3\n"
	csvRec := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/measurements/csv", items.MeasurementCSVRequest{CSV: csvBody}, authOwner)
	if csvRec.Code != http.StatusOK {
		t.Fatalf("csv measurements: %d %s", csvRec.Code, csvRec.Body.String())
	}
	fcRec := doReq(t, env.handler, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, authOwner)
	if fcRec.Code != http.StatusCreated {
		t.Fatalf("run forecast: %d %s", fcRec.Code, fcRec.Body.String())
	}

	// Add measurement reaching target=10 -> triggers target_reached delivery row.
	mRec := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-21T06:00:00Z", Value: 10}},
	}, authOwner)
	if mRec.Code != http.StatusOK {
		t.Fatalf("add target measurement: %d %s", mRec.Code, mRec.Body.String())
	}

	delivRec := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item/alerts/deliveries", nil, authOwner)
	if delivRec.Code != http.StatusOK {
		t.Fatalf("list deliveries: %d %s", delivRec.Code, delivRec.Body.String())
	}
	var delivs items.AlertDeliveryListDTO
	_ = json.Unmarshal(delivRec.Body.Bytes(), &delivs)
	if len(delivs.Deliveries) != 2 {
		t.Fatalf("expected 2 alert deliveries, got %d: %+v", len(delivs.Deliveries), delivs.Deliveries)
	}

	// Capture internal item ID before expiring so we can assert every child table cascaded to zero.
	var expiredItemID int64
	if err := env.pool.QueryRow(t.Context(), `SELECT id FROM dw_items WHERE uuid = $1::uuid`, c.Item.Item.ItemUUID).Scan(&expiredItemID); err != nil {
		t.Fatalf("lookup expired item id: %v", err)
	}
	var beforeChildren int
	if err := env.pool.QueryRow(t.Context(), `
		SELECT (SELECT COUNT(*) FROM dw_item_links WHERE item_id = $1)
		     + (SELECT COUNT(*) FROM dw_measurement_observations WHERE item_id = $1)
		     + (SELECT COUNT(*) FROM dw_measurement_forecast_runs WHERE item_id = $1)
		     + (SELECT COUNT(*) FROM dw_item_alert_deliveries WHERE item_id = $1)
	`, expiredItemID).Scan(&beforeChildren); err != nil {
		t.Fatalf("count children before expire: %v", err)
	}
	if beforeChildren == 0 {
		t.Fatal("expected child rows to exist before expire")
	}

	// Advance clock past c's 120s idle expiry; keep stays alive.
	env.nowNano.Store(env.svc.Now().Add(5 * time.Minute).UnixNano())
	deleted, err := env.svc.ExpireIdle(t.Context(), env.svc.Now())
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	if deleted < 1 {
		t.Fatalf("expected at least 1 expired item deleted, got %d", deleted)
	}

	// Expired item and all children are gone; live item remains accessible.
	var childCount int
	if err := env.pool.QueryRow(t.Context(), `
		SELECT (SELECT COUNT(*) FROM dw_items WHERE id = $1)
		     + (SELECT COUNT(*) FROM dw_item_links WHERE item_id = $1)
		     + (SELECT COUNT(*) FROM dw_measurement_observations WHERE item_id = $1)
		     + (SELECT COUNT(*) FROM dw_measurement_forecast_runs WHERE item_id = $1)
		     + (SELECT COUNT(*) FROM dw_item_alert_deliveries WHERE item_id = $1)
	`, expiredItemID).Scan(&childCount); err != nil {
		t.Fatalf("verify cascade: %v", err)
	}
	if childCount != 0 {
		t.Fatalf("expected expired item gone, count=%d", childCount)
	}
	if r := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item", nil, authOwner); r.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for expired item, got %d", r.Code)
	}
	if r := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item", nil, map[string]string{"Authorization": "Bearer " + keep.OwnerToken}); r.Code != http.StatusOK {
		t.Fatalf("expected live item still 200, got %d", r.Code)
	}
}

func TestCollectionPlanAndModelFlows(t *testing.T) {
	env := setupTestEnv(t)
	part := createCounter(t, env.handler, "Plan Part", 5, 3600, "acct-a")

	// Dashboard (link_collection) add entry and read child via collection share token.
	dashRec := doReq(t, env.handler, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindLinkCollection, Name: "Dash",
	}, nil)
	if dashRec.Code != http.StatusCreated {
		t.Fatalf("create dashboard: %d", dashRec.Code)
	}
	var dash items.ItemCreatedDTO
	_ = json.Unmarshal(dashRec.Body.Bytes(), &dash)
	if r := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/entries", items.AddEntryRequest{Token: part.ShareToken}, map[string]string{
		"Authorization": "Bearer " + dash.OwnerToken,
	}); r.Code != http.StatusCreated {
		t.Fatalf("add entry: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item?item="+part.Item.Item.ItemUUID, nil, map[string]string{
		"Authorization": "Bearer " + dash.ShareToken,
	}); r.Code != http.StatusOK {
		t.Fatalf("read child via dashboard share: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, env.handler, http.MethodPatch, "/api/v1/app/item?item="+part.Item.Item.ItemUUID, map[string]any{"name": "No"}, map[string]string{
		"Authorization": "Bearer " + dash.OwnerToken,
	}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 mutating child via dashboard owner link, got %d", r.Code)
	}

	// Plan update + revision conflict + forecast.
	planRec := doReq(t, env.handler, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindPlan, Name: "Launch Plan",
	}, nil)
	if planRec.Code != http.StatusCreated {
		t.Fatalf("create plan: %d", planRec.Code)
	}
	var plan items.ItemCreatedDTO
	_ = json.Unmarshal(planRec.Body.Bytes(), &plan)
	planAuth := map[string]string{"Authorization": "Bearer " + plan.OwnerToken}
	if r := doReq(t, env.handler, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Parts:            []items.PlanUpdatePartRequest{{ItemUUID: part.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}, LinkToken: part.ShareToken}},
	}, planAuth); r.Code != http.StatusOK {
		t.Fatalf("update plan: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, env.handler, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1, Parts: []items.PlanUpdatePartRequest{},
	}, planAuth); r.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale plan revision, got %d", r.Code)
	}
	if r := doReq(t, env.handler, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, planAuth); r.Code != http.StatusOK {
		t.Fatalf("plan forecast: %d %s", r.Code, r.Body.String())
	}

	// Uncertainty model create + version + run + calculate + copy.
	modelRec := doReq(t, env.handler, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel,
		UncertaintyModel: &items.CreateModelRequest{
			Name:       "Budget",
			Quantities: json.RawMessage(`[{"name":"total","kind":"input","input":{"shape":"point","value":120}}]`),
		},
	}, nil)
	if modelRec.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", modelRec.Code, modelRec.Body.String())
	}
	var mod items.ItemCreatedDTO
	_ = json.Unmarshal(modelRec.Body.Bytes(), &mod)
	modAuth := map[string]string{"Authorization": "Bearer " + mod.OwnerToken}
	if r := doReq(t, env.handler, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 7}, modAuth); r.Code != http.StatusCreated {
		t.Fatalf("run model: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, env.handler, http.MethodPost, "/api/v1/app/models/calculate", items.ModelCalculateRequest{Outputs: []string{"total"}}, map[string]string{"Authorization": "Bearer " + mod.ShareToken}); r.Code != http.StatusOK {
		t.Fatalf("calculate model via share: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/model/copy", items.ModelCopyRequest{Name: "Budget Copy"}, map[string]string{"Authorization": "Bearer " + mod.ShareToken}); r.Code != http.StatusCreated {
		t.Fatalf("copy model: %d %s", r.Code, r.Body.String())
	}
}

func TestPlanAndDashboardReadersOpenTheItemsInside(t *testing.T) {
	env := setupTestEnv(t)
	h := env.handler
	part := createCounter(t, h, "Someone else's part", 5, 3600, "acct-a")
	other := createCounter(t, h, "Not included", 5, 3600, "acct-a")
	account := map[string]string{items.UserTokenHeader: "acct-b"}

	create := func(kind, name string) items.ItemCreatedDTO {
		t.Helper()
		rec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{Kind: kind, Name: name}, account)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", kind, rec.Code, rec.Body.String())
		}
		var out items.ItemCreatedDTO
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	link := func(token string) map[string]string { return map[string]string{"Authorization": "Bearer " + token} }
	read := func(item items.ItemCreatedDTO, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		return doReq(t, h, http.MethodGet, "/api/v1/app/item?item="+item.Item.Item.ItemUUID, nil, headers)
	}

	if r := read(part, account); r.Code != http.StatusForbidden {
		t.Fatalf("someone else's item before it is included: %d", r.Code)
	}
	plan := create(items.KindPlan, "Plan")
	if r := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Parts:            []items.PlanUpdatePartRequest{{ItemUUID: part.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}, LinkToken: part.ShareToken}},
	}, link(plan.OwnerToken)); r.Code != http.StatusOK {
		t.Fatalf("add part: %d %s", r.Code, r.Body.String())
	}

	for name, headers := range map[string]map[string]string{
		"owner link": link(plan.OwnerToken), "share link": link(plan.ShareToken), "plan owner's account": account,
	} {
		r := read(part, headers)
		var dto items.ItemReadDTO
		_ = json.Unmarshal(r.Body.Bytes(), &dto)
		if r.Code != http.StatusOK || dto.Item.Role != items.RoleShare || len(dto.Links) != 0 {
			t.Fatalf("%s: want a read-only part, got %d %s", name, r.Code, r.Body.String())
		}
		if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item?item="+part.Item.Item.ItemUUID, nil, headers); r.Code != http.StatusForbidden {
			t.Fatalf("%s: a part must not be deletable, got %d", name, r.Code)
		}
		if r := read(other, headers); r.Code != http.StatusNotFound && r.Code != http.StatusForbidden {
			t.Fatalf("%s: opened an item outside the plan: %d", name, r.Code)
		}
	}

	if _, err := env.pool.Exec(t.Context(), `DELETE FROM dw_item_links WHERE link_role = 'share' AND item_id = (SELECT id FROM dw_items WHERE uuid = $1::uuid)`, part.Item.Item.ItemUUID); err != nil {
		t.Fatal(err)
	}
	if r := read(part, link(plan.ShareToken)); r.Code != http.StatusForbidden {
		t.Fatalf("a part whose link was replaced must close: %d", r.Code)
	}

	dash := create(items.KindLinkCollection, "Dashboard")
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/entries", items.AddEntryRequest{Token: other.ShareToken}, link(dash.OwnerToken)); r.Code != http.StatusCreated {
		t.Fatalf("add entry: %d %s", r.Code, r.Body.String())
	}
	if r := read(other, account); r.Code != http.StatusOK {
		t.Fatalf("the dashboard owner's account must open its tiles: %d %s", r.Code, r.Body.String())
	}
}
