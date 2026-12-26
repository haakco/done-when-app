package items_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/items"
)

func counterWithStart(t *testing.T, env *testEnv, start, target float64) items.ItemCreatedDTO {
	t.Helper()
	return decode[items.ItemCreatedDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindMeasurementProject,
		MeasurementProject: &items.CreateMeasurementRequest{
			Kind: "deadline_forecast", Name: "Counter", StartValue: &start,
			Series: []items.CreateSeriesRequest{{SeriesCode: "v", Name: "v", UnitSlug: "unitless", CompletionDirection: "increase"}},
			Target: items.CreateTargetRequest{TargetValue: target},
		},
	}, nil, http.StatusCreated))
}

func readProject(t *testing.T, env *testEnv, token string) *items.MeasurementProjectDTO {
	t.Helper()
	return decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item", nil, bearer(token, ""), http.StatusOK)).MeasurementProject
}

func addTargetAlert(t *testing.T, env *testEnv, itemUUID, ownerToken string) {
	t.Helper()
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO dw_item_alert_subscriptions (uuid, item_id, principal_id, email, created_at)
		SELECT gen_random_uuid(), id, 'user-a', 'a@example.com', $2 FROM dw_items WHERE uuid = $1::uuid
	`, itemUUID, env.svc.Now()); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/alerts/rules", items.AlertRuleSpecDTO{Type: items.AlertRuleTargetReached}, bearer(ownerToken, ""), http.StatusCreated)
}

func deliveries(t *testing.T, env *testEnv, token string) []items.AlertDeliveryDTO {
	t.Helper()
	return decode[items.AlertDeliveryListDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item/alerts/deliveries", nil, bearer(token, ""), http.StatusOK)).Deliveries
}

func TestStartValueDecidesDirection(t *testing.T) {
	env := setupRealEnv(t)
	up := counterWithStart(t, env, 0, 10)
	if got := addReadings(t, env, up.OwnerToken, 12); got.CompletedTargetUUID == "" {
		t.Fatal("a first reading past the target must complete a counter that starts below it")
	}
	down := counterWithStart(t, env, 100, 10)
	if got := addReadings(t, env, down.OwnerToken, 60); got.CompletedTargetUUID != "" {
		t.Fatal("a countdown must not complete above its target")
	}

	// A later run uses its own start value, not the project's.
	start := 0.0
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/runs", items.CreateRunRequest{ProjectCode: "again", StartValue: &start}, bearer(down.OwnerToken, ""), http.StatusCreated)
	if got := addReadings(t, env, down.OwnerToken, 12); got.CompletedTargetUUID == "" {
		t.Fatal("the run's own start value must decide the direction")
	}
}

func TestForecastUsesStartValueDirection(t *testing.T) {
	env := setupRealEnv(t)
	up := counterWithStart(t, env, 0, 10)
	addReadings(t, env, up.OwnerToken, 12, 13, 14)
	run := decode[items.ForecastRunDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, bearer(up.OwnerToken, ""), http.StatusCreated))
	if run.Status == "stalled" {
		t.Fatalf("counter past its target must not be stalled: %+v", run)
	}
}

func TestDeletingReadingUndoesItsCompletion(t *testing.T) {
	env := setupRealEnv(t)
	counter := counterWithStart(t, env, 0, 100)
	addTargetAlert(t, env, counter.Item.Item.ItemUUID, counter.OwnerToken)
	added := addReadings(t, env, counter.OwnerToken, 20, 1000)
	owner := bearer(counter.OwnerToken, "")
	remove := func(id string) {
		mustDo(t, env, http.MethodDelete, "/api/v1/app/item/measurements/"+id, nil, owner, http.StatusNoContent)
	}
	remove(added.Results[1].ObservationUUID)
	if got := readProject(t, env, counter.OwnerToken); got.Status != "active" || got.Target.State != "active" || got.Delivery.CompletedAt != "" {
		t.Fatalf("deleting the mistyped reading must reopen the counter, got %+v target %+v", got, got.Target)
	}
	if got := addReadings(t, env, counter.OwnerToken, 100); got.CompletedTargetUUID == "" || len(deliveries(t, env, counter.OwnerToken)) != 2 {
		t.Fatal("reaching the target later must complete and alert again")
	}

	// A completion that the readings did not cause stays.
	manual := counterWithStart(t, env, 0, 100)
	added = addReadings(t, env, manual.OwnerToken, 20)
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/complete", map[string]string{"completedAt": "2026-12-20T00:00:00Z"}, bearer(manual.OwnerToken, ""), http.StatusOK)
	owner = bearer(manual.OwnerToken, "")
	remove(added.Results[0].ObservationUUID)
	if got := readProject(t, env, manual.OwnerToken); got.Status != "completed" {
		t.Fatalf("manual completion was undone: %q", got.Status)
	}
}

func TestPatchStatusReopensTarget(t *testing.T) {
	env := setupRealEnv(t)
	counter := counterWithStart(t, env, 0, 100)
	addReadings(t, env, counter.OwnerToken, 100)
	active, completed := "active", "completed"
	patch := func(status *string) {
		mustDo(t, env, http.MethodPatch, "/api/v1/app/item", items.UpdateSettingsRequest{Project: &items.UpdateProjectRequest{Status: status}}, bearer(counter.OwnerToken, ""), http.StatusOK)
	}
	patch(&active)
	if got := readProject(t, env, counter.OwnerToken); got.Target.State != "active" || got.Delivery.CompletedAt != "" {
		t.Fatalf("PATCH active must reopen the target, got %+v %+v", got.Target, got.Delivery)
	}
	patch(&completed)
	if got := readProject(t, env, counter.OwnerToken); got.Target.State != "completed" || got.Delivery.CompletedAt == "" {
		t.Fatalf("PATCH completed must complete the target, got %+v %+v", got.Target, got.Delivery)
	}
}

// recordingDispatcher records the alerts of one item, because a sweep takes every item in the shared database.
type recordingDispatcher struct {
	itemUUID string
	mu       sync.Mutex
	jobs     []items.AlertDeliveryJob
}

func (*recordingDispatcher) ChannelEnabled(string) bool { return true }

func (d *recordingDispatcher) Dispatch(_ context.Context, job items.AlertDeliveryJob) items.AlertDispatchResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	if job.ItemUUID == d.itemUUID {
		d.jobs = append(d.jobs, job)
	}
	return items.AlertDispatchResult{StatusCode: http.StatusOK}
}

func TestAlertIsSavedWithItsReadingAndSentAfterARestart(t *testing.T) {
	env := setupRealEnv(t)
	// A tick far from every other test keeps their pending rows out of this sweep.
	env.nowNano.Store(time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	counter := counterWithStart(t, env, 0, 10)
	addTargetAlert(t, env, counter.Item.Item.ItemUUID, counter.OwnerToken)

	// No dispatcher stands for a process that stopped between the commit and the send.
	addReadings(t, env, counter.OwnerToken, 10)
	if got := deliveries(t, env, counter.OwnerToken); len(got) != 1 || got[0].Outcome != items.AlertOutcomePending {
		t.Fatalf("delivery must be saved with the reading, got %+v", got)
	}
	sent := &recordingDispatcher{itemUUID: counter.Item.Item.ItemUUID}
	env.svc.SetAlertDispatcher(sent)
	sweep := func() {
		if _, err := env.svc.RequeuePendingAlerts(t.Context(), env.svc.Now()); err != nil {
			t.Fatalf("requeue: %v", err)
		}
		if err := env.svc.DrainAlerts(t.Context()); err != nil {
			t.Fatalf("drain: %v", err)
		}
	}
	sweep()
	if len(sent.jobs) != 0 {
		t.Fatal("a fresh delivery may still be in flight and must not be sent twice")
	}
	env.nowNano.Add(int64(16 * time.Minute))
	sweep()
	sweep()
	if len(sent.jobs) != 1 || sent.jobs[0].RecipientEmail != "a@example.com" {
		t.Fatalf("pending delivery must be sent once, got %+v", sent.jobs)
	}
	if got := deliveries(t, env, counter.OwnerToken); got[0].Outcome != items.AlertOutcomeSent {
		t.Fatalf("outcome = %q", got[0].Outcome)
	}
}

type failingForecaster struct{ realForecaster }

func (failingForecaster) RunForecast(context.Context, items.ForecastInput) (items.ForecastRunDTO, error) {
	return items.ForecastRunDTO{}, errors.New("no forecast")
}

func TestFailedRecomputeDropsStaleForecast(t *testing.T) {
	env := setupRealEnv(t)
	counter := forecastCounter(t, env, "Counter", "")
	broken := items.NewHandler(items.NewService(env.store, failingForecaster{}, realModelCalc{}, env.svc.Now), items.HandlerConfig{VerifyAccount: testAccount})
	date := "2027-02-01T00:00:00Z"
	if rec := doReq(t, broken, http.MethodPatch, "/api/v1/app/item", items.UpdateSettingsRequest{Project: &items.UpdateProjectRequest{DeliveryTargetDate: &date}}, bearer(counter.OwnerToken, "")); rec.Code != http.StatusOK {
		t.Fatalf("patch date: %d %s", rec.Code, rec.Body.String())
	}
	mustDo(t, env, http.MethodGet, "/api/v1/app/forecast/latest", nil, bearer(counter.OwnerToken, ""), http.StatusNotFound)
}

func TestCSVRejectsUnquotedThousands(t *testing.T) {
	env := setupRealEnv(t)
	counter := counterWithStart(t, env, 0, 100)
	raw := "date,value,\n2026-12-01,5,\n2026-12-02,1,200\n2026-12-03,\"1,200\"\n"
	req := map[string]string{"csv": raw}
	got := decode[items.MeasurementBulkResponseDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/item/measurements/csv", req, bearer(counter.OwnerToken, ""), http.StatusOK))
	if got.Accepted != 2 || got.Rejected != 1 || got.Results[1].Success {
		t.Fatalf("row with an extra value must be rejected, got %+v", got)
	}
}

func TestConcurrentWritesDoNotDeadlock(t *testing.T) {
	env := setupRealEnv(t)
	counter := counterWithStart(t, env, 0, 1e6)
	plan := createPlan(t, env, "Plan", "")
	row := func(key string) items.MeasurementRowRequest {
		return items.MeasurementRowRequest{ObservedAt: "2026-12-10T00:00:00Z", Value: 1, IdempotencyKey: key}
	}
	var wg sync.WaitGroup
	for i := range 60 {
		send := func(method, path string, body any, token string) {
			wg.Go(func() {
				if rec := doReq(t, env.handler, method, path, body, bearer(token, "")); rec.Code != http.StatusOK {
					t.Errorf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
				}
			})
		}
		a, b := row(fmt.Sprintf("a%d", i)), row(fmt.Sprintf("b%d", i))
		send(http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{Rows: []items.MeasurementRowRequest{a, b}}, counter.OwnerToken)
		send(http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{Rows: []items.MeasurementRowRequest{b, a}}, counter.OwnerToken)
		send(http.MethodPatch, "/api/v1/app/item", map[string]string{"name": "Renamed"}, plan.OwnerToken)
		send(http.MethodPatch, "/api/v1/app/item/plan", items.PlanUpdateRequest{Parts: []items.PlanUpdatePartRequest{}}, plan.OwnerToken)
	}
	wg.Wait()
}

func TestMeasurementPagingReachesEveryRowWhileDeleting(t *testing.T) {
	env := setupTestEnv(t)
	counter := counterWithStart(t, env, 0, 1e6)
	owner := bearer(counter.OwnerToken, "")
	const total = 2300
	for from := 0; from < total; from += items.MaxMeasurementsPerBatch {
		rows := make([]items.MeasurementRowRequest, 0, items.MaxMeasurementsPerBatch)
		for i := from; i < min(total, from+items.MaxMeasurementsPerBatch); i++ {
			// Three rows share each timestamp.
			at := time.Date(2026, 1, 1, 0, 0, i/3, 0, time.UTC)
			rows = append(rows, items.MeasurementRowRequest{ObservedAt: at.Format(time.RFC3339), Value: 1})
		}
		mustDo(t, env, http.MethodPost, "/api/v1/app/item/measurements", items.MeasurementBulkRequest{Rows: rows}, owner, http.StatusOK)
	}
	seen := map[string]bool{}
	after := ""
	for {
		page := decode[items.ItemMeasurementPageDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item/measurements?limit=1000&after="+url.QueryEscape(after), nil, owner, http.StatusOK))
		for _, row := range page.Rows {
			seen[row.ObservationUUID] = true
		}
		if _, err := env.pool.Exec(t.Context(), `DELETE FROM dw_measurement_observations WHERE uuid = $1::uuid`, page.Rows[len(page.Rows)-1].ObservationUUID); err != nil {
			t.Fatalf("delete between pages: %v", err)
		}
		if page.NextCursor == "" {
			break
		}
		after = page.NextCursor
	}
	if len(seen) != total {
		t.Fatalf("paged %d of %d rows", len(seen), total)
	}
}

func TestRunPagingFollowsCreationTime(t *testing.T) {
	env := setupTestEnv(t)
	counter := counterWithStart(t, env, 0, 100)
	// Imported runs can be older than rows with a lower id.
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO dw_measurement_runs (uuid, item_id, project_id, project_code, name, status, created_at, updated_at)
		SELECT gen_random_uuid(), p.item_id, p.id, 'old', 'old ' || n, 'completed',
		       $2::timestamptz - n * INTERVAL '1 day', $2
		FROM dw_measurement_projects p JOIN dw_items i ON i.id = p.item_id, generate_series(1, 5) n
		WHERE i.uuid = $1::uuid
	`, counter.Item.Item.ItemUUID, env.svc.Now()); err != nil {
		t.Fatalf("insert old runs: %v", err)
	}
	seen := map[string]bool{}
	after := ""
	for range 10 {
		page := decode[items.ItemRunPageDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item/runs?limit=2&after="+url.QueryEscape(after), nil, bearer(counter.OwnerToken, ""), http.StatusOK))
		for _, run := range page.Runs {
			seen[run.RunUUID] = true
		}
		if after = page.NextCursor; after == "" {
			break
		}
	}
	if len(seen) != 6 {
		t.Fatalf("paged %d of 6 runs", len(seen))
	}
}

func TestEstimatesPerItemAreCapped(t *testing.T) {
	env := setupTestEnv(t)
	counter := counterWithStart(t, env, 0, 100)
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO dw_measurement_estimates (uuid, item_id, project_id, estimated_at, low_date, high_date, created_at)
		SELECT gen_random_uuid(), p.item_id, p.id, $2, $2, $2, $2
		FROM dw_measurement_projects p JOIN dw_items i ON i.id = p.item_id, generate_series(1, $3)
		WHERE i.uuid = $1::uuid
	`, counter.Item.Item.ItemUUID, env.svc.Now(), items.MaxEstimatesPerItem-1); err != nil {
		t.Fatalf("insert estimates: %v", err)
	}
	req := items.CreateEstimateRequest{LowDate: "2027-01-01T00:00:00Z", HighDate: "2027-02-01T00:00:00Z"}
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/estimates", req, bearer(counter.OwnerToken, ""), http.StatusCreated)
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/estimates", req, bearer(counter.OwnerToken, ""), http.StatusUnprocessableEntity)
}
