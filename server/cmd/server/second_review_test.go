package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/haakco/done-when-app/server/internal/config"
	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/internal/testdb"
	"github.com/haakco/done-when-app/server/migrations"
)

const measurementsPath = "/api/v1/app/item/measurements"

type object = map[string]any

// appEnv runs the item API on real Postgres with the production forecast and model adapters.
type appEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	svc     *items.Service
	handler http.Handler
	now     atomic.Int64
}

func newAppEnv(t *testing.T) *appEnv {
	t.Helper()
	e := &appEnv{t: t, pool: testdb.NewSchemaPool(t)}
	if _, err := migrations.Apply(t.Context(), e.pool, time.Now().UTC()); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	e.now.Store(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC).UnixNano())
	e.svc = e.newService()
	e.serve(items.HandlerConfig{})
	return e
}

// newService stands for one server process on the shared database.
func (e *appEnv) newService() *items.Service {
	store := items.NewStore(e.pool)
	store.AllowInsecureWebhooksForTest(true)
	svc := items.NewService(store, forecastAdapter{}, modelCalcAdapter{}, e.clock)
	svc.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetAlertDispatcher(items.NewHTTPAlertDispatcherForTest(nil, nil, nil))
	return svc
}

func (e *appEnv) serve(cfg items.HandlerConfig) {
	cfg.Now = e.clock
	mux := http.NewServeMux()
	items.NewHandler(e.svc, cfg).Register(mux)
	e.handler = mux
}

func (e *appEnv) clock() time.Time        { return time.Unix(0, e.now.Load()).UTC() }
func (e *appEnv) advance(d time.Duration) { e.now.Add(int64(d)) }
func (e *appEnv) at(d time.Duration) string {
	return e.clock().Add(d).Format(time.RFC3339)
}

func (e *appEnv) request(ctx context.Context, token, method, path string, body any) *http.Request {
	e.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatal(err)
	}
	if body == nil {
		raw = nil
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw)).WithContext(ctx)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func (e *appEnv) do(token, method, path string, body any) (int, object) {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, e.request(e.t.Context(), token, method, path, body))
	var out object
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (e *appEnv) must(want int, token, method, path string, body any) object {
	e.t.Helper()
	code, out := e.do(token, method, path, body)
	if code != want {
		e.t.Fatalf("%s %s = %d %v, want %d", method, path, code, out, want)
	}
	return out
}

type testItem struct{ owner, share, uuid string }

func (e *appEnv) create(body object) testItem {
	e.t.Helper()
	body["idleExpirySeconds"] = 360 * 86400
	out := e.must(http.StatusCreated, "", http.MethodPost, "/api/v1/app/items", body)
	return testItem{
		owner: out["ownerToken"].(string), share: out["shareToken"].(string),
		uuid: out["item"].(object)["item"].(object)["itemUuid"].(string),
	}
}

// counter always declares "increase", as the web app does whatever the real direction is.
func (e *appEnv) counter(target float64, extra object) testItem {
	e.t.Helper()
	project := object{
		"kind": "deadline_forecast", "name": "c",
		"series": []object{{"seriesCode": "v", "name": "v", "unitSlug": "unitless", "completionDirection": "increase"}},
		"target": object{"targetCode": "done", "name": "d", "targetValue": target},
	}
	for k, v := range extra {
		project[k] = v
	}
	return e.create(object{"kind": "measurement_project", "measurementProject": project})
}

func (e *appEnv) add(token string, rows ...object) object {
	e.t.Helper()
	return e.must(http.StatusOK, token, http.MethodPost, measurementsPath, object{"rows": rows})
}

func (e *appEnv) state(token string) string {
	e.t.Helper()
	project := e.must(http.StatusOK, token, http.MethodGet, "/api/v1/app/item", nil)["measurementProject"].(object)
	return project["status"].(string) + "/" + project["target"].(object)["state"].(string)
}

func (e *appEnv) wantState(token, when, want string) {
	e.t.Helper()
	if got := e.state(token); got != want {
		e.t.Fatalf("%s: project/target = %s, want %s", when, got, want)
	}
}

func (e *appEnv) estimate(token string, high time.Duration) {
	e.t.Helper()
	e.must(http.StatusCreated, token, http.MethodPost, "/api/v1/app/item/estimates", object{"lowDate": e.at(0), "highDate": e.at(high)})
}

func planPart(item testItem, linkToken string) object {
	part := object{"itemUuid": item.uuid, "required": true, "prerequisites": []string{}}
	if linkToken != "" {
		part["linkToken"] = linkToken
	}
	return part
}

func (e *appEnv) plan(deadline string, parts ...object) testItem {
	e.t.Helper()
	plan := e.create(object{"kind": "plan", "name": "p"})
	body := object{"expectedRevision": 1, "parts": parts}
	if deadline != "" {
		body["deadline"] = deadline
	}
	e.must(http.StatusOK, plan.owner, http.MethodPatch, "/api/v1/app/item/plan", body)
	return plan
}

func (e *appEnv) alertOnTarget(token, endpoint string) {
	e.t.Helper()
	e.must(http.StatusCreated, token, http.MethodPost, "/api/v1/app/item/alerts/webhooks", object{"endpoint": endpoint})
	e.must(http.StatusCreated, token, http.MethodPost, "/api/v1/app/item/alerts/rules", object{"type": "target_reached"})
}

func (e *appEnv) deliver(svc *items.Service) int {
	e.t.Helper()
	n, err := svc.DeliverDueAlerts(e.t.Context())
	if err != nil {
		e.t.Fatalf("deliver alerts: %v", err)
	}
	return n
}

func (e *appEnv) deliveries() []string {
	e.t.Helper()
	rows, err := e.pool.Query(e.t.Context(), `SELECT outcome || '/' || attempts FROM dw_item_alert_deliveries ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

type webhookStub struct {
	*httptest.Server
	mu     sync.Mutex
	ids    []string
	status atomic.Int32
}

func newWebhookStub(t *testing.T) *webhookStub {
	stub := &webhookStub{}
	stub.status.Store(http.StatusOK)
	stub.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		stub.ids = append(stub.ids, r.Header.Get("X-DoneWhen-Delivery"))
		stub.mu.Unlock()
		w.WriteHeader(int(stub.status.Load()))
	}))
	t.Cleanup(stub.Close)
	return stub
}

func (w *webhookStub) seen() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ids)
}

func TestAlertSurvivesOutageAndRestart(t *testing.T) {
	e := newAppEnv(t)
	hook := newWebhookStub(t)
	hook.status.Store(http.StatusServiceUnavailable)
	c := e.counter(100, object{"startValue": 0})
	e.alertOnTarget(c.owner, hook.URL)
	e.add(c.owner, object{"observedAt": e.at(0), "value": 100})

	e.deliver(e.svc)
	e.advance(time.Hour)
	e.deliver(e.svc)
	if got := e.deliveries(); !slices.Equal(got, []string{"pending/2"}) {
		t.Fatalf("after an hour of receiver errors: %v, want it still pending", got)
	}
	hook.status.Store(http.StatusOK)
	if n := e.deliver(e.svc); n != 0 {
		t.Fatalf("retried %d deliveries before the backoff ended", n)
	}

	// A new process, with nothing in memory, finishes the job.
	e.advance(time.Hour)
	e.deliver(e.newService())
	if got := e.deliveries(); !slices.Equal(got, []string{"sent/3"}) {
		t.Fatalf("after recovery: %v, want sent on attempt 3", got)
	}
	ids := hook.seen()
	if len(ids) != 3 || ids[0] == "" || ids[1] != ids[0] || ids[2] != ids[0] {
		t.Fatalf("delivery ids = %v, want one id repeated three times", ids)
	}
}

func TestAlertGivesUpAfterLastRetry(t *testing.T) {
	e := newAppEnv(t)
	hook := newWebhookStub(t)
	hook.status.Store(http.StatusServiceUnavailable)
	c := e.counter(100, object{"startValue": 0})
	e.alertOnTarget(c.owner, hook.URL)
	e.add(c.owner, object{"observedAt": e.at(0), "value": 100})
	for range 20 {
		e.deliver(e.svc)
		e.advance(13 * time.Hour)
	}
	if got := e.deliveries(); !slices.Equal(got, []string{"failed/8"}) {
		t.Fatalf("deliveries = %v, want failed after 8 attempts", got)
	}
}

func TestAlertIsReclaimedWhenItsWorkerDies(t *testing.T) {
	e := newAppEnv(t)
	hook := newWebhookStub(t)
	c := e.counter(100, object{"startValue": 0})
	e.alertOnTarget(c.owner, hook.URL)
	e.add(c.owner, object{"observedAt": e.at(0), "value": 100})

	const lease = time.Minute
	dead, ok, err := e.svc.Store().ClaimDueAlertDelivery(t.Context(), e.clock(), lease)
	if err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	if n := e.deliver(e.svc); n != 0 {
		t.Fatalf("another worker sent %d leased deliveries", n)
	}
	e.advance(lease)
	if n := e.deliver(e.svc); n != 1 {
		t.Fatalf("sent %d deliveries after the lease ended, want 1", n)
	}
	// The first worker was only slow. Its late result must not undo the newer one.
	if err := e.svc.Store().FinishAlertDelivery(t.Context(), dead, items.AlertOutcomeFailed, items.AlertDispatchResult{}, e.clock(), e.clock()); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveries(); !slices.Equal(got, []string{"sent/2"}) {
		t.Fatalf("deliveries = %v, want sent/2", got)
	}
}

func TestStaleSweepDeliversEveryAlertOnceAcrossWorkers(t *testing.T) {
	e := newAppEnv(t)
	hook := newWebhookStub(t)
	const counters = 140 // more than the old in-memory queue held
	for range counters {
		c := e.counter(100, nil)
		e.must(http.StatusCreated, c.owner, http.MethodPost, "/api/v1/app/item/alerts/webhooks", object{"endpoint": hook.URL})
		e.must(http.StatusCreated, c.owner, http.MethodPost, "/api/v1/app/item/alerts/rules", object{"type": "estimate_stale", "staleDays": 3})
		e.estimate(c.owner, 240*time.Hour)
	}
	e.advance(4 * 24 * time.Hour)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	second := e.newService()
	e.svc.StartAlertWorker(ctx)
	second.StartAlertWorker(ctx)
	if n, err := e.svc.EvaluateStaleEstimateAlerts(t.Context(), e.clock()); err != nil || n != counters {
		t.Fatalf("sweep = %d, %v; want %d", n, err, counters)
	}
	deadline := time.Now().Add(30 * time.Second)
	for len(hook.seen()) < counters && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	for _, svc := range []*items.Service{e.svc, second} {
		if err := svc.WaitAlertWorker(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ids := hook.seen()
	slices.Sort(ids)
	if unique := len(slices.Compact(slices.Clone(ids))); len(ids) != counters || unique != counters {
		t.Fatalf("webhook got %d calls for %d alerts, want %d of each", len(ids), unique, counters)
	}
}

func TestSaveAndItsAlertCommitTogether(t *testing.T) {
	e := newAppEnv(t)
	hook := newWebhookStub(t)
	c := e.counter(100, object{"startValue": 0})
	e.alertOnTarget(c.owner, hook.URL)

	// Hold the rule so the visitor leaves while the alert is being recorded.
	hold, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(t.Context(), `SELECT 1 FROM dw_item_alert_rules FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, leave := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer leave()
	rows := object{"rows": []object{{"observedAt": e.at(0), "value": 100}}}
	e.handler.ServeHTTP(httptest.NewRecorder(), e.request(ctx, c.owner, http.MethodPost, measurementsPath, rows))
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.wantState(c.owner, "save abandoned by the visitor", "active/active")

	e.add(c.owner, object{"observedAt": e.at(0), "value": 100})
	e.deliver(e.svc)
	if got := e.deliveries(); !slices.Equal(got, []string{"sent/1"}) {
		t.Fatalf("deliveries after the retry = %v, want sent/1", got)
	}
}

// custdIssuer stands in for Custd: access tokens never carry an email, and userinfo returns the
// identity claims for the bearer token.
type custdIssuer struct {
	*httptest.Server
	key      *rsa.PrivateKey
	mu       sync.Mutex
	userinfo map[string]object
}

func newCustdIssuer(t *testing.T) *custdIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ci := &custdIssuer{key: key, userinfo: map[string]object{}}
	encode := base64.RawURLEncoding.EncodeToString
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(object{"keys": []object{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
			"n": encode(key.N.Bytes()), "e": encode(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		ci.mu.Lock()
		claims, ok := ci.userinfo[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		ci.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(claims)
	})
	ci.Server = httptest.NewServer(mux)
	t.Cleanup(ci.Close)
	return ci
}

func (ci *custdIssuer) accessToken(t *testing.T, subject string, identity object) string {
	t.Helper()
	claims := object{
		"iss": ci.URL, "sub": subject, "aud": []string{"app"}, "scp": []string{"openid", "profile", "email"},
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(),
		"ext": object{
			"project_id": "project-1", "environment_id": "env-1", "identity_pool_id": "pool-1", "organisation_id": "org-1",
			"principal_kind": "application", "application_principal_id": subject, "application_role": "member",
			"provider_issuer": "https://provider.example", "provider_subject": "provider-" + subject,
			"token_purpose": "application_access", "groups": []string{"custd-group-env-1-app"},
		},
	}
	encode := base64.RawURLEncoding.EncodeToString
	header, _ := json.Marshal(object{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	payload, _ := json.Marshal(claims)
	signed := encode(header) + "." + encode(payload)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, ci.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	token := signed + "." + encode(signature)
	if identity != nil {
		identity["sub"] = subject
		identity["token_purpose"] = "application_identity"
		ci.mu.Lock()
		ci.userinfo[token] = identity
		ci.mu.Unlock()
	}
	return token
}

func TestEmailAlertUsesVerifiedAddressFromCustdUserinfo(t *testing.T) {
	e := newAppEnv(t)
	issuer := newCustdIssuer(t)
	cfg := config.Config{
		AuthIssuer: issuer.URL, AuthEnvironmentID: "env-1", AuthAudiences: []string{"app"},
		AuthJWKSURL: issuer.URL + "/.well-known/jwks.json",
	}
	verifier, err := buildVerifier(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.SetVerifiedEmailLookup(buildVerifiedEmailLookup(cfg))
	var sentTo []string
	e.svc.SetAlertDispatcher(items.NewHTTPAlertDispatcher(nil, func(_ context.Context, job items.AlertDeliveryJob) error {
		sentTo = append(sentTo, job.RecipientEmail)
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil))))
	e.serve(items.HandlerConfig{VerifyAccount: buildAccountVerifier(verifier)})

	c := e.counter(100, object{"startValue": 0})
	e.must(http.StatusCreated, c.owner, http.MethodPost, "/api/v1/app/item/alerts/rules", object{"type": "target_reached"})
	subscribe := func(token string) (int, object) {
		req := e.request(t.Context(), c.owner, http.MethodPost, "/api/v1/app/item/alerts/subscription", nil)
		req.Header.Set(items.UserTokenHeader, token)
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)
		var out object
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	for _, tc := range []struct {
		name  string
		token string
		want  int
		code  any
	}{
		{"unverified", issuer.accessToken(t, "u1", object{"email": "bob@example.com", "email_verified": false}), 422, items.CodeAlertNoVerifiedMail},
		{"no email scope", issuer.accessToken(t, "u2", object{}), 422, items.CodeAlertNoVerifiedMail},
		{"refused by userinfo", issuer.accessToken(t, "u3", nil), 401, items.CodeUserRefused},
		{"verified", issuer.accessToken(t, "u4", object{"email": "alice@example.com", "email_verified": true}), 201, nil},
	} {
		if code, out := subscribe(tc.token); code != tc.want || out["code"] != tc.code {
			t.Fatalf("%s: %d %v, want %d %v", tc.name, code, out, tc.want, tc.code)
		}
	}
	e.add(c.owner, object{"observedAt": e.at(0), "value": 100})
	e.deliver(e.svc)
	if !slices.Equal(sentTo, []string{"alice@example.com"}) {
		t.Fatalf("alert sent to %v, want alice only", sentTo)
	}

	last := issuer.accessToken(t, "u5", nil)
	e.svc.SetVerifiedEmailLookup(func(context.Context, items.AccountIdentity) (string, error) { return "", items.ErrUserUnavailable })
	if code, _ := subscribe(last); code != http.StatusServiceUnavailable {
		t.Fatalf("userinfo down = %d, want 503", code)
	}
}

func TestCompletionFollowsCurrentRunDirection(t *testing.T) {
	e := newAppEnv(t)
	type step struct {
		value float64
		want  string
	}
	const active, done = "active/active", "completed/completed"
	for _, tc := range []struct {
		name         string
		projectStart any
		runStart     any
		steps        []step
	}{
		{name: "first value passes the target", projectStart: 0, steps: []step{{120, done}}},
		{name: "count down", projectStart: 500, steps: []step{{450, active}, {90, done}}},
		{name: "second run counts up", projectStart: 500, runStart: 0, steps: []step{{5, active}, {100, done}}},
		{name: "second run counts down", projectStart: 0, runStart: 500, steps: []step{{450, active}, {100, done}}},
		{name: "no start value", steps: []step{{300, active}, {200, active}, {100, done}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := object{}
			if tc.projectStart != nil {
				extra["startValue"] = tc.projectStart
			}
			c := e.counter(100, extra)
			e.advance(time.Hour)
			if tc.runStart != nil {
				e.must(http.StatusCreated, c.owner, http.MethodPost, "/api/v1/app/item/runs", object{"projectCode": "r2", "startValue": tc.runStart})
			}
			for i, s := range tc.steps {
				e.add(c.owner, object{"observedAt": e.at(time.Duration(i) * time.Minute), "value": s.value})
				e.wantState(c.owner, "after value", s.want)
			}
		})
	}
}

func TestDeletingMistypedValueReopensCounter(t *testing.T) {
	e := newAppEnv(t)
	c := e.counter(100, object{"startValue": 0})
	hook := newWebhookStub(t)
	e.alertOnTarget(c.owner, hook.URL)
	e.add(c.owner, object{"observedAt": e.at(-72 * time.Hour), "value": 10}, object{"observedAt": e.at(-48 * time.Hour), "value": 20})
	addOne := func(value float64) string {
		out := e.add(c.owner, object{"observedAt": e.at(0), "value": value})
		return out["results"].([]any)[0].(object)["observationUuid"].(string)
	}
	remove := func(id string) {
		e.must(http.StatusNoContent, c.owner, http.MethodDelete, measurementsPath+"/"+id, nil)
	}

	typo := addOne(900)
	e.wantState(c.owner, "after typo", "completed/completed")
	remove(typo)
	e.wantState(c.owner, "after delete", "active/active")
	var runStatus string
	if err := e.pool.QueryRow(t.Context(), `SELECT status FROM dw_measurement_runs`).Scan(&runStatus); err != nil || runStatus != "active" {
		t.Fatalf("run status = %q, %v; want active", runStatus, err)
	}

	first, second := addOne(100), addOne(101)
	remove(second)
	e.wantState(c.owner, "another value still reaches the target", "completed/completed")
	remove(first)
	e.wantState(c.owner, "last reaching value deleted", "active/active")
	var crossings int
	if err := e.pool.QueryRow(t.Context(), `SELECT crossings FROM dw_item_alert_rules`).Scan(&crossings); err != nil || crossings != 2 {
		t.Fatalf("target_reached crossings = %d, %v; want 2 (once per real completion)", crossings, err)
	}
}

type failingForecaster struct {
	forecastAdapter
	fail atomic.Bool
}

func (f *failingForecaster) RunForecast(ctx context.Context, in items.ForecastInput) (items.ForecastRunDTO, error) {
	if f.fail.Load() {
		return items.ForecastRunDTO{}, context.DeadlineExceeded
	}
	return f.forecastAdapter.RunForecast(ctx, in)
}

func TestDeleteDropsForecastThatCannotBeRefreshed(t *testing.T) {
	e := newAppEnv(t)
	forecaster := &failingForecaster{}
	e.svc = items.NewService(items.NewStore(e.pool), forecaster, modelCalcAdapter{}, e.clock)
	e.svc.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.serve(items.HandlerConfig{})
	c := e.counter(100, object{"startValue": 0})
	forecast := func() string {
		out := e.must(http.StatusCreated, c.owner, http.MethodPost, "/api/v1/app/forecast/runs", object{"seed": 1})
		return out["forecastRunUuid"].(string)
	}
	e.add(c.owner, object{"observedAt": e.at(-72 * time.Hour), "value": 10}, object{"observedAt": e.at(-48 * time.Hour), "value": 20})
	before := forecast()
	e.advance(time.Minute)
	out := e.add(c.owner, object{"observedAt": e.at(0), "value": 90})
	e.advance(time.Minute)
	forecast()

	forecaster.fail.Store(true)
	e.must(http.StatusNoContent, c.owner, http.MethodDelete,
		measurementsPath+"/"+out["results"].([]any)[0].(object)["observationUuid"].(string), nil)
	latest := e.must(http.StatusOK, c.owner, http.MethodGet, "/api/v1/app/forecast/latest", nil)
	if latest["forecastRunUuid"] != before {
		t.Fatalf("latest forecast = %v, want %s made before the deleted value", latest["forecastRunUuid"], before)
	}
}

func TestResentMeasurementsNeverChangeOrCompleteAnything(t *testing.T) {
	e := newAppEnv(t)
	c := e.counter(100, object{"startValue": 0})
	row := object{"observedAt": e.at(0), "value": 100, "observationUuid": "11111111-1111-4111-8111-111111111111"}
	e.add(c.owner, row)
	e.wantState(c.owner, "run 1", "completed/completed")
	e.advance(time.Hour)
	e.must(http.StatusCreated, c.owner, http.MethodPost, "/api/v1/app/item/runs", object{"projectCode": "r2", "startValue": 0})

	out := e.add(c.owner, row)
	if out["accepted"] != 1.0 || out["completedTargetUuid"] != nil {
		t.Fatalf("resend = %v, want accepted without completing", out)
	}
	e.wantState(c.owner, "run 1 value resent during run 2", "active/active")

	changed := object{"observedAt": row["observedAt"], "value": 55, "observationUuid": row["observationUuid"]}
	fresh := object{"observedAt": e.at(time.Minute), "value": 7}
	e.must(http.StatusConflict, c.owner, http.MethodPost, measurementsPath, object{"rows": []object{fresh, changed}})
	var count int
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM dw_measurement_observations`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("stored observations = %d, %v; want 1", count, err)
	}
}

func TestCSVReportsRowsItCannotRead(t *testing.T) {
	e := newAppEnv(t)
	for _, tc := range []struct {
		name, csv          string
		accepted, rejected float64
		stored             []float64
	}{
		{"unquoted thousands", "observedAt,value\n2026-12-01,1,200\n2026-12-02,1300\n", 1, 1, []float64{1300}},
		{"quoted thousands", "observedAt,value\n2026-12-01,\"1,200\"\n", 1, 0, []float64{1200}},
		{"trailing comma", "date,value,\n2026-12-01,5,\n", 1, 0, []float64{5}},
		{"unreadable first row", "1 Dec 2026,12kg\n2026-12-02,13\n", 1, 1, []float64{13}},
	} {
		c := e.counter(100000, nil)
		out := e.must(http.StatusOK, c.owner, http.MethodPost, measurementsPath+"/csv", object{"csv": tc.csv})
		var stored []float64
		err := e.pool.QueryRow(t.Context(), `
			SELECT array_agg(o.value ORDER BY o.observed_at) FROM dw_measurement_observations o
			JOIN dw_items i ON i.id = o.item_id WHERE i.uuid = $1::uuid`, c.uuid).Scan(&stored)
		if err != nil {
			t.Fatal(err)
		}
		if out["accepted"] != tc.accepted || out["rejected"] != tc.rejected || !slices.Equal(stored, tc.stored) {
			t.Errorf("%s: accepted=%v rejected=%v stored=%v, want %v %v %v", tc.name, out["accepted"], out["rejected"], stored, tc.accepted, tc.rejected, tc.stored)
		}
	}
}

func TestLargeValuesAreAcceptedUpToTheLimit(t *testing.T) {
	e := newAppEnv(t)
	c := e.counter(4e12, object{"startValue": 0}) // 4 TB in bytes
	for i := range 5 {
		e.add(c.owner, object{"observedAt": e.at(time.Duration(i-5) * 24 * time.Hour), "value": float64(i+1) * 0.5e12})
	}
	out := e.must(http.StatusCreated, c.owner, http.MethodPost, "/api/v1/app/forecast/runs", object{"seed": 1})
	if out["status"] != "ok" {
		t.Fatalf("forecast status = %v, want ok", out["status"])
	}
	e.must(http.StatusBadRequest, c.owner, http.MethodPost, measurementsPath, object{"rows": []object{{"observedAt": e.at(0), "value": 1.1e15}}})
}

func TestPlanForecastFollowsTheDate(t *testing.T) {
	e := newAppEnv(t)
	c := e.counter(100, nil)
	e.estimate(c.owner, 240*time.Hour)
	plan := e.plan(e.at(120*time.Hour), planPart(c, c.share))
	forecast := func() object {
		return e.must(http.StatusOK, plan.owner, http.MethodGet, "/api/v1/app/item/plan/forecast", nil)
	}
	first := forecast()
	e.advance(5 * time.Minute)
	if again := forecast(); again["asOf"] != first["asOf"] {
		t.Fatalf("same-day forecast was recomputed: %v then %v", first["asOf"], again["asOf"])
	}
	// The deadline falls on day 5 at noon; the same UTC day has a forecast from just before it.
	e.advance(120*time.Hour - 10*time.Minute)
	if before := forecast(); before["deadlineProbability"] == 0.0 {
		t.Fatalf("chance before the deadline = %v, want above 0", before["deadlineProbability"])
	}
	e.advance(time.Hour)
	if after := forecast(); after["deadlineProbability"] != 0.0 {
		t.Fatalf("chance after a missed deadline = %v, want 0", after["deadlineProbability"])
	}
	e.advance(4 * 24 * time.Hour)
	if median := forecast()["median"].(string); median < e.at(0) {
		t.Fatalf("day 9 median = %s, which is in the past (now %s)", median, e.at(0))
	}
}

func TestPlanForecastServesManyViewers(t *testing.T) {
	e := newAppEnv(t)
	c := e.counter(100, nil)
	e.estimate(c.owner, 240*time.Hour)
	plan := e.plan("", planPart(c, c.share))
	for _, when := range []string{"first view", "stored result"} {
		var wg sync.WaitGroup
		codes := make([]int, 24)
		for i := range codes {
			wg.Go(func() {
				codes[i], _ = e.do(plan.share, http.MethodGet, "/api/v1/app/item/plan/forecast", nil)
			})
		}
		wg.Wait()
		if slices.ContainsFunc(codes, func(code int) bool { return code != http.StatusOK }) {
			t.Fatalf("%s by %d viewers = %v, want all 200", when, len(codes), codes)
		}
	}
}

func TestPlanStaysEditableWhenAPartIsGone(t *testing.T) {
	e := newAppEnv(t)
	gone, kept, other := e.counter(100, nil), e.counter(100, nil), e.counter(100, nil)
	e.estimate(gone.owner, 240*time.Hour)
	e.estimate(kept.owner, 240*time.Hour)
	plan := e.plan("", planPart(gone, gone.share), planPart(kept, kept.share))
	e.must(http.StatusNoContent, gone.owner, http.MethodDelete, "/api/v1/app/item", nil)

	edit := func(revision int, parts ...object) (int, object) {
		return e.do(plan.owner, http.MethodPatch, "/api/v1/app/item/plan",
			object{"expectedRevision": revision, "deadline": e.at(999 * time.Hour), "parts": parts})
	}
	if code, out := edit(2, planPart(gone, ""), planPart(kept, "")); code != http.StatusOK {
		t.Fatalf("edit with a deleted part = %d %v, want 200", code, out)
	}
	forecast := e.must(http.StatusOK, plan.owner, http.MethodGet, "/api/v1/app/item/plan/forecast", nil)
	if missing := forecast["missingParts"].([]any); len(missing) != 1 {
		t.Fatalf("missingParts = %v, want only the deleted one", missing)
	}
	if code, _ := edit(3, planPart(kept, other.share)); code != http.StatusForbidden {
		t.Fatalf("saved part with another item's token = %d, want 403", code)
	}
	if code, _ := edit(3, planPart(kept, ""), planPart(other, "")); code != http.StatusForbidden {
		t.Fatalf("new part without access = %d, want 403", code)
	}
}

func TestLatestReadsAnswerNoContentBeforeTheFirstRun(t *testing.T) {
	e := newAppEnv(t)
	model := e.create(object{"kind": "uncertainty_model", "uncertaintyModel": object{
		"name": "m", "quantities": []object{{"name": "x", "kind": "input", "input": object{"shape": "fixed", "value": 10}}},
	}})
	for _, tc := range []struct {
		item         testItem
		latest, runs string
	}{
		{e.counter(100, object{"startValue": 0}), "/api/v1/app/forecast/latest", "/api/v1/app/forecast/runs"},
		{model, "/api/v1/app/models/latest", "/api/v1/app/models/runs"},
	} {
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, e.request(t.Context(), tc.item.owner, http.MethodGet, tc.latest, nil))
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("%s before a run = %d %q, want empty 204", tc.latest, rec.Code, rec.Body.String())
		}
		e.must(http.StatusCreated, tc.item.owner, http.MethodPost, tc.runs, object{"seed": 1, "sampleCount": 50})
		e.must(http.StatusOK, tc.item.owner, http.MethodGet, tc.latest, nil)
		other := e.counter(100, nil)
		e.must(http.StatusNoContent, other.owner, http.MethodDelete, "/api/v1/app/item", nil)
		if code, out := e.do(other.owner, http.MethodGet, tc.latest, nil); code < 400 || code >= 500 {
			t.Fatalf("%s for a deleted item = %d %v, want 4xx", tc.latest, code, out)
		} else {
			t.Logf("%s for a deleted item = %d", tc.latest, code)
		}
	}
}
