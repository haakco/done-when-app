package items_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/items"
)

func setupRealEnv(t *testing.T) *testEnv {
	t.Helper()
	env := setupTestEnv(t)
	env.svc = items.NewService(env.store, realForecaster{}, realModelCalc{}, func() time.Time {
		return time.Unix(0, env.nowNano.Load()).UTC()
	})
	env.handler = items.NewHandler(env.svc, items.HandlerConfig{
		WriteErrorHook: func(_ *http.Request, err error) { t.Logf("internal error: %v", err) },
		VerifyAccount:  testAccount,
	})
	return env
}

func bearer(token, user string) map[string]string {
	headers := map[string]string{}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	if user != "" {
		headers[items.UserTokenHeader] = user
	}
	return headers
}

func mustDo(t *testing.T, env *testEnv, method, path string, body any, headers map[string]string, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := doReq(t, env.handler, method, path, body, headers)
	if rec.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %T: %v: %s", out, err, rec.Body.String())
	}
	return out
}

func createPlan(t *testing.T, env *testEnv, name, user string) items.ItemCreatedDTO {
	t.Helper()
	return decode[items.ItemCreatedDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/items",
		items.CreateItemRequest{Kind: items.KindPlan, Name: name}, bearer("", user), http.StatusCreated))
}

func planPart(item items.ItemCreatedDTO, linkToken string) items.PlanUpdatePartRequest {
	return items.PlanUpdatePartRequest{
		ItemUUID: item.Item.Item.ItemUUID, Required: true, Prerequisites: []string{}, LinkToken: linkToken,
	}
}

func setPlanParts(t *testing.T, env *testEnv, headers map[string]string, revision int64, want int, parts ...items.PlanUpdatePartRequest) *httptest.ResponseRecorder {
	t.Helper()
	return mustDo(t, env, http.MethodPatch, "/api/v1/app/item/plan",
		items.PlanUpdateRequest{ExpectedRevision: revision, Parts: parts}, headers, want)
}

func addReadings(t *testing.T, env *testEnv, token string, values ...float64) items.MeasurementBulkResponseDTO {
	t.Helper()
	rows := make([]items.MeasurementRowRequest, 0, len(values))
	for i, value := range values {
		at := time.Date(2026, 12, 10+i, 12, 0, 0, 0, time.UTC)
		rows = append(rows, items.MeasurementRowRequest{ObservedAt: at.Format(time.RFC3339), Value: value})
	}
	return decode[items.MeasurementBulkResponseDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/item/measurements",
		items.MeasurementBulkRequest{Rows: rows}, bearer(token, ""), http.StatusOK))
}

func planForecast(t *testing.T, env *testEnv, headers map[string]string) items.PlanForecastDTO {
	t.Helper()
	return decode[items.PlanForecastDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, headers, http.StatusOK))
}

func TestPlanLinkOpensItsPartsReadOnly(t *testing.T) {
	env := setupRealEnv(t)
	linked := createCounter(t, env.handler, "Linked", 10, 86400, "acct-b")
	owned := createCounter(t, env.handler, "Owned", 10, 86400, "acct-a")
	outsider := createCounter(t, env.handler, "Outsider", 10, 86400, "acct-a")
	plan := createPlan(t, env, "Plan", "acct-a")
	setPlanParts(t, env, bearer(plan.OwnerToken, "acct-a"), 1, http.StatusOK, planPart(linked, linked.OwnerToken), planPart(owned, ""))
	addReadings(t, env, linked.OwnerToken, 1, 2, 3)
	mustDo(t, env, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, bearer(linked.OwnerToken, ""), http.StatusCreated)

	linkedQuery := "?item=" + linked.Item.Item.ItemUUID
	for _, token := range []string{plan.OwnerToken, plan.ShareToken} {
		headers := bearer(token, "")
		for _, part := range []items.ItemCreatedDTO{linked, owned} {
			read := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+part.Item.Item.ItemUUID, nil, headers, http.StatusOK))
			if read.Item.Role != items.RoleShare || len(read.Links) != 0 {
				t.Fatalf("plan part must be a share view, got role %q with links %+v", read.Item.Role, read.Links)
			}
		}
		mustDo(t, env, http.MethodGet, "/api/v1/app/item/measurements"+linkedQuery, nil, headers, http.StatusOK)
		mustDo(t, env, http.MethodGet, "/api/v1/app/forecast/latest"+linkedQuery, nil, headers, http.StatusOK)
		mustDo(t, env, http.MethodPatch, "/api/v1/app/item"+linkedQuery, map[string]any{"name": "x"}, headers, http.StatusForbidden)
		mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+outsider.Item.Item.ItemUUID, nil, headers, http.StatusNotFound)
	}

	links := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item", nil, bearer(linked.OwnerToken, ""), http.StatusOK)).Links
	for _, link := range links {
		if link.Role == items.RoleOwner {
			mustDo(t, env, http.MethodDelete, "/api/v1/app/item/links/"+link.LinkUUID, nil, bearer(linked.OwnerToken, "acct-b"), http.StatusNoContent)
		}
	}
	mustDo(t, env, http.MethodGet, "/api/v1/app/item"+linkedQuery, nil, bearer(plan.ShareToken, ""), http.StatusForbidden)

	setPlanParts(t, env, bearer(plan.OwnerToken, ""), 2, http.StatusOK)
	mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+owned.Item.Item.ItemUUID, nil, bearer(plan.ShareToken, ""), http.StatusNotFound)
}

func TestPlanPartRevokedLinkBeatsPlanOwnership(t *testing.T) {
	env := setupRealEnv(t)
	part := createCounter(t, env.handler, "Private", 10, 86400, "acct-a")
	plan := createPlan(t, env, "Plan", "acct-a")
	setPlanParts(t, env, bearer(plan.OwnerToken, ""), 1, http.StatusOK, planPart(part, part.ShareToken))
	for _, link := range part.Item.Links {
		if link.Role == items.RoleShare {
			mustDo(t, env, http.MethodPost, "/api/v1/app/item/links/"+link.LinkUUID+"/rotate", nil, bearer(part.OwnerToken, ""), http.StatusOK)
		}
	}
	query := "?item=" + part.Item.Item.ItemUUID
	mustDo(t, env, http.MethodGet, "/api/v1/app/item"+query, nil, bearer(plan.OwnerToken, ""), http.StatusForbidden)
	setPlanParts(t, env, bearer(plan.OwnerToken, ""), 2, http.StatusForbidden, planPart(part, ""))
}

func TestPlanPartDashboardHidesItsTokens(t *testing.T) {
	env := setupRealEnv(t)
	member := createCounter(t, env.handler, "Member", 10, 86400, "")
	dashboard := decode[items.ItemCreatedDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/items",
		items.CreateItemRequest{Kind: items.KindLinkCollection, Name: "Dash"}, nil, http.StatusCreated))
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/entries", map[string]string{"token": member.ShareToken}, bearer(dashboard.OwnerToken, ""), http.StatusCreated)
	plan := createPlan(t, env, "Plan", "")
	setPlanParts(t, env, bearer(plan.OwnerToken, ""), 1, http.StatusOK, planPart(dashboard, dashboard.ShareToken))
	read := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+dashboard.Item.Item.ItemUUID, nil, bearer(plan.ShareToken, ""), http.StatusOK))
	if len(read.LinkCollection.Entries) != 1 || read.LinkCollection.Entries[0].ShareToken != "" {
		t.Fatalf("plan part dashboard leaked member tokens: %+v", read.LinkCollection.Entries)
	}
}

func TestPlanUpdateKeepsStoredPartAccess(t *testing.T) {
	env := setupRealEnv(t)
	linked := createCounter(t, env.handler, "Linked", 10, 86400, "acct-b")
	owned := createCounter(t, env.handler, "Owned", 10, 86400, "acct-a")
	private := createCounter(t, env.handler, "Private", 10, 86400, "acct-a")
	plan := createPlan(t, env, "Plan", "acct-a")
	holder := bearer(plan.OwnerToken, "")
	setPlanParts(t, env, bearer(plan.OwnerToken, "acct-a"), 1, http.StatusOK, planPart(linked, linked.ShareToken), planPart(owned, ""))
	setPlanParts(t, env, holder, 2, http.StatusOK, planPart(owned, ""), planPart(linked, ""))
	mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+linked.Item.Item.ItemUUID, nil, holder, http.StatusOK)

	// A link holder cannot add another of the plan owner's items by UUID.
	setPlanParts(t, env, holder, 3, http.StatusForbidden, planPart(owned, ""), planPart(linked, ""), planPart(private, ""))
	setPlanParts(t, env, bearer(plan.OwnerToken, "acct-b"), 3, http.StatusForbidden, planPart(private, ""))
	// A removed part must be authorised again.
	setPlanParts(t, env, holder, 3, http.StatusOK, planPart(owned, ""))
	setPlanParts(t, env, holder, 4, http.StatusForbidden, planPart(owned, ""), planPart(linked, ""))
}

func TestSubPlanCountsInParent(t *testing.T) {
	env := setupRealEnv(t)
	step := createCounter(t, env.handler, "Step", 10, 86400*200, "")
	addReadings(t, env, step.OwnerToken, 1, 2, 3)
	mustDo(t, env, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, bearer(step.OwnerToken, ""), http.StatusCreated)
	child, parent := createPlan(t, env, "Child", ""), createPlan(t, env, "Parent", "")
	setPlanParts(t, env, bearer(child.OwnerToken, ""), 1, http.StatusOK, planPart(step, step.ShareToken))
	setPlanParts(t, env, bearer(parent.OwnerToken, ""), 1, http.StatusOK, planPart(child, child.ShareToken))

	// The child's own forecast was never opened.
	if got := planForecast(t, env, bearer(parent.ShareToken, "")); len(got.MissingParts) != 0 || got.Median == "" {
		t.Fatalf("parent must compute the child plan on demand, got %+v", got)
	}
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{
		Rows: []items.MeasurementRowRequest{{ObservedAt: "2026-12-20T12:00:00Z", Value: 10}},
	}, bearer(step.OwnerToken, ""), http.StatusOK)
	got := planForecast(t, env, bearer(parent.ShareToken, ""))
	if got.CompletedParts != 1 || got.RequiredParts != 1 || len(got.ObservedProgress) != 1 {
		t.Fatalf("finished child must finish its parent, got %+v", got)
	}

	// Plans that contain each other must still answer.
	setPlanParts(t, env, bearer(child.OwnerToken, ""), 2, http.StatusOK, planPart(step, ""), planPart(parent, parent.ShareToken))
	if got := planForecast(t, env, bearer(parent.ShareToken, "")); got.CompletedParts != 0 || len(got.MissingParts) != 1 {
		t.Fatalf("cyclic child must be reported missing, got %+v", got)
	}
}

func TestPlanForecastRefreshesDaily(t *testing.T) {
	env := setupRealEnv(t)
	step := createCounter(t, env.handler, "Step", 10, 86400*200, "")
	addReadings(t, env, step.OwnerToken, 1, 2, 3)
	mustDo(t, env, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, bearer(step.OwnerToken, ""), http.StatusCreated)
	plan := createPlan(t, env, "Plan", "")
	setPlanParts(t, env, bearer(plan.OwnerToken, ""), 1, http.StatusOK, planPart(step, step.ShareToken))
	first := planForecast(t, env, bearer(plan.ShareToken, ""))
	env.nowNano.Add(int64(24 * time.Hour))
	if second := planForecast(t, env, bearer(plan.ShareToken, "")); second.AsOf == first.AsOf {
		t.Fatalf("plan forecast is still frozen at %s a day later", first.AsOf)
	}
}

func TestCachedPlanForecastNeedsNoCalculationSlot(t *testing.T) {
	env := setupRealEnv(t)
	step := createCounter(t, env.handler, "Step", 10, 86400, "")
	addReadings(t, env, step.OwnerToken, 1, 2, 3)
	plan := createPlan(t, env, "Plan", "")
	setPlanParts(t, env, bearer(plan.OwnerToken, ""), 1, http.StatusOK, planPart(step, step.ShareToken))
	planForecast(t, env, bearer(plan.ShareToken, ""))

	var wg sync.WaitGroup
	codes := make(chan int, 40)
	for range 40 {
		wg.Go(func() {
			codes <- doReq(t, env.handler, http.MethodGet, "/api/v1/app/item/plan/forecast", nil, bearer(plan.ShareToken, "")).Code
		})
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusOK {
			t.Fatalf("viewer of a cached plan got %d", code)
		}
	}
}

func TestFarFutureEstimatesNeverFinishThePast(t *testing.T) {
	env := setupRealEnv(t)
	step := createCounter(t, env.handler, "Step", 10, 86400, "")
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/estimates", items.CreateEstimateRequest{
		LowDate: "2500-01-01T00:00:00Z", HighDate: "2600-01-01T00:00:00Z",
	}, bearer(step.OwnerToken, ""), http.StatusBadRequest)

	// Rows stored before the date check must not overflow either.
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO dw_measurement_estimates (uuid, item_id, project_id, estimated_at, low_date, high_date, created_at)
		SELECT gen_random_uuid(), p.item_id, p.id, $2, '2500-01-01', '2600-01-01', $2
		FROM dw_measurement_projects p JOIN dw_items i ON i.id = p.item_id WHERE i.uuid = $1::uuid
	`, step.Item.Item.ItemUUID, env.svc.Now()); err != nil {
		t.Fatalf("insert old estimate: %v", err)
	}
	plan := createPlan(t, env, "Plan", "")
	setPlanParts(t, env, bearer(plan.OwnerToken, ""), 1, http.StatusOK, planPart(step, step.ShareToken))
	got := planForecast(t, env, bearer(plan.ShareToken, ""))
	if got.Median != "" || got.HorizonMissFraction == nil || *got.HorizonMissFraction != 1 {
		t.Fatalf("far-future estimate must miss the horizon, got %s", fmt.Sprintf("%+v", got))
	}
}
