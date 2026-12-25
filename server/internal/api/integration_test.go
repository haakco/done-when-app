package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/haakco/done-when-app/server/internal/api"
	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/realtime"
	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
	"github.com/haakco/done-when-app/server/migrations"
)

type fakeRealtimePublisher struct {
	grantCalls int
	grant      model.RealtimeGrant
	grantErr   error
}

func (f *fakeRealtimePublisher) PublishRunChange(context.Context, string, int64) error {
	return nil
}

func (f *fakeRealtimePublisher) CreateRunGrant(context.Context, string) (model.RealtimeGrant, error) {
	f.grantCalls++
	if f.grantErr != nil {
		return model.RealtimeGrant{}, f.grantErr
	}
	return f.grant, nil
}

func setupIntegrationServer(t *testing.T, svcOpts ...service.Option) (*httptest.Server, func(subject, audience string) string) {
	t.Helper()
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
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping test postgres: %v", err)
	}
	if _, err := migrations.Apply(ctx, pool, time.Now().UTC()); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
	jwksRaw, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "k1", "n": n, "e": e}},
	})
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksRaw)
	}))
	t.Cleanup(jwksSrv.Close)

	envID := "env-api-test"
	verifier, err := auth.NewMultiAudienceVerifier(auth.VerifierConfig{
		Issuer:        jwksSrv.URL,
		EnvironmentID: envID,
		Audiences:     []string{"app", "app-native"},
		JWKSURL:       jwksSrv.URL + "/jwks",
		HTTPClient:    jwksSrv.Client(),
	})
	if err != nil {
		t.Fatalf("new verifier: %v", err)
	}

	st := store.New(pool)
	svc := service.New(st, nil, svcOpts...)
	srv := httptest.NewServer(api.NewServer(svc, auth.NewMiddleware(verifier), st, nil).Handler())
	t.Cleanup(srv.Close)

	mint := func(subject, audience string) string {
		h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
		c, _ := json.Marshal(map[string]any{
			"iss": jwksSrv.URL,
			"sub": subject,
			"aud": audience,
			"exp": time.Now().Add(5 * time.Minute).Unix(),
			"ext": map[string]any{
				"environment_id":           envID,
				"organisation_id":          "org-1",
				"principal_kind":           "application",
				"application_principal_id": subject,
				"token_purpose":            "application_access",
				"groups":                   []string{"custd-group-" + envID + "-" + audience},
			},
		})
		in := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
		sum := sha256.Sum256([]byte(in))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, 5, sum[:])
		if err != nil {
			t.Fatalf("sign token: %v", err)
		}
		return in + "." + base64.RawURLEncoding.EncodeToString(sig)
	}
	return srv, mint
}

func doJSON(t *testing.T, method, url string, headers map[string]string, body any) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request %s %s: %v", method, url, err)
	}
	return resp
}

func TestFullHTTPFlow(t *testing.T) {
	srv, mint := setupIntegrationServer(t)
	suffix := uuid.NewString()[:8]

	// Health & readiness.
	for _, path := range []string{"/healthz", "/readyz"} {
		resp := doJSON(t, http.MethodGet, srv.URL+path, nil, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s returned %d", path, resp.StatusCode)
		}
	}

	// Mint owner link.
	resp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/owner-links", nil, nil)
	var linkResp api.OwnerLinkResponse
	if err := json.NewDecoder(resp.Body).Decode(&linkResp); err != nil {
		t.Fatalf("decode owner link: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || linkResp.OwnerToken == "" {
		t.Fatalf("unexpected owner link response: %d %+v", resp.StatusCode, linkResp)
	}
	linkHeaders := map[string]string{auth.OwnerTokenHeader: linkResp.OwnerToken}

	// Strict JSON decoding rejects unknown fields.
	resp = doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-types/bad-"+suffix, linkHeaders, map[string]any{
		"yamlContent": "title: Bad\n",
		"extraField":  true,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field, got %d", resp.StatusCode)
	}

	// Import meeting type under owner link and export it as YAML.
	typeID := "review-" + suffix
	yamlDoc := "title: Sprint Review\ndurationMinutes: 45\n"
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-types/import", linkHeaders, api.ImportMeetingTypesRequest{
		Items: []api.ImportMeetingTypeItem{{ID: typeID, YAMLContent: yamlDoc}},
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("import meeting type: %d", resp.StatusCode)
	}

	expResp := doJSON(t, http.MethodGet, srv.URL+"/api/v1/meeting-types/"+typeID+"/export", linkHeaders, nil)
	expBody, _ := io.ReadAll(expResp.Body)
	_ = expResp.Body.Close()
	if expResp.StatusCode != http.StatusOK || !strings.HasPrefix(expResp.Header.Get("Content-Type"), "text/yaml") || string(expBody) != yamlDoc {
		t.Fatalf("export mismatch: %d %q %q", expResp.StatusCode, expResp.Header.Get("Content-Type"), string(expBody))
	}

	// Create run under owner link.
	runID := "run-" + suffix
	now := time.Now().UTC().Truncate(time.Second)
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs", linkHeaders, api.CreateRunRequest{
		ID: runID, TemplateID: typeID, ResolvedTemplateYAML: yamlDoc,
		StartedAt: now, DurationMinutes: 45, InitialEventID: "init-" + suffix, InitialPath: "demos/section",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create run: %d", resp.StatusCode)
	}

	// Claim owner link into account authenticated with "app-native" audience.
	acctToken := mint("user-"+suffix, "app-native")
	claimHeaders := map[string]string{
		"Authorization":       "Bearer " + acctToken,
		auth.OwnerTokenHeader: linkResp.OwnerToken,
	}
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/owner-links/claim", claimHeaders, nil)
	var claimResp api.ClaimOwnerLinkResponse
	_ = json.NewDecoder(resp.Body).Decode(&claimResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || claimResp.Result.MovedTypes != 1 || claimResp.Result.MovedRuns != 1 {
		t.Fatalf("claim failed: %d %+v", resp.StatusCode, claimResp)
	}

	// Now operate using web "app" audience token on the same account!
	webHeaders := map[string]string{"Authorization": "Bearer " + mint("user-"+suffix, "app")}

	// Append batch twice -> second write is idempotent.
	evBatch := api.AppendEventsRequest{
		Events: []api.AppendEventItem{
			{ID: "e2-" + suffix, Path: "demos/api", EventType: model.EventActivated, Timestamp: now.Add(time.Minute)},
			{ID: "e3-" + suffix, Path: "demos/api", EventType: model.EventCompleted, Timestamp: now.Add(2 * time.Minute)},
		},
	}
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/events", webHeaders, evBatch)
	var evResp1 api.AppendEventsResponse
	_ = json.NewDecoder(resp.Body).Decode(&evResp1)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(evResp1.Events) != 2 || evResp1.Events[0].Seq != 2 || evResp1.Events[1].Seq != 3 {
		t.Fatalf("append batch 1 failed: %d %+v", resp.StatusCode, evResp1)
	}
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/events", webHeaders, evBatch)
	var evResp2 api.AppendEventsResponse
	_ = json.NewDecoder(resp.Body).Decode(&evResp2)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || evResp2.ChangeSeq != evResp1.ChangeSeq || evResp2.Events[0].Seq != 2 || evResp2.Events[1].Seq != 3 {
		t.Fatalf("append batch retry failed: %d %+v (first changeSeq=%d)", resp.StatusCode, evResp2, evResp1.ChangeSeq)
	}

	// Mint share link and verify public read-only view with ?sinceSeq=2 omits owner info.
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/share-link", webHeaders, nil)
	var shareResp api.ShareLinkResponse
	_ = json.NewDecoder(resp.Body).Decode(&shareResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || shareResp.ShareToken == "" {
		t.Fatalf("share link failed: %d", resp.StatusCode)
	}
	pubResp := doJSON(t, http.MethodGet, srv.URL+"/api/v1/share/"+shareResp.ShareToken+"?sinceSeq=2", nil, nil)
	pubRaw, _ := io.ReadAll(pubResp.Body)
	_ = pubResp.Body.Close()
	if pubResp.StatusCode != http.StatusOK || strings.Contains(string(pubRaw), "ownerId") || strings.Contains(string(pubRaw), "shareTokenHash") {
		t.Fatalf("unexpected share response: %d %s", pubResp.StatusCode, string(pubRaw))
	}
	var pubSnap model.RunSnapshot
	_ = json.Unmarshal(pubRaw, &pubSnap)
	if len(pubSnap.Events) != 1 || pubSnap.Events[0].Seq != 3 || pubSnap.ServerTime.IsZero() {
		t.Fatalf("sinceSeq filter failed on share read: %+v", pubSnap)
	}

	// Finish run -> subsequent mutations return 409 Conflict.
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/finish", webHeaders, api.FinishRunRequest{
		Summary: model.FinishSummary{
			ActualDurationSeconds: 1800,
			SectionElapsedSeconds: map[string]int64{"demos": 1800},
			LeafElapsedSeconds:    map[string]int64{"demos/api": 120},
		},
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("finish failed: %d", resp.StatusCode)
	}
	resp = doJSON(t, http.MethodPatch, srv.URL+"/api/v1/meeting-runs/"+runID+"/bounds", webHeaders, api.UpdateBoundsRequest{
		StartedAt: now, DurationMinutes: 60,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 after finish, got %d", resp.StatusCode)
	}

	// Library returns completed run & averages.
	resp = doJSON(t, http.MethodGet, srv.URL+"/api/v1/library", webHeaders, nil)
	var lib model.LibraryView
	_ = json.NewDecoder(resp.Body).Decode(&lib)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(lib.Completed) != 1 || lib.Current == nil || lib.ServerTime.IsZero() {
		t.Fatalf("unexpected library response: %d %+v", resp.StatusCode, lib)
	}

	// Delete run.
	resp = doJSON(t, http.MethodDelete, srv.URL+"/api/v1/meeting-runs/"+runID, webHeaders, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete run failed: %d", resp.StatusCode)
	}
}

func TestRealtimeGrantEndpoints(t *testing.T) {
	suffix := uuid.NewString()[:8]
	runID := "rt-run-" + suffix
	expiresAt := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Second)
	fakePub := &fakeRealtimePublisher{
		grant: model.RealtimeGrant{
			Channel:   realtime.ChannelForRun(runID),
			Token:     "v1.test.grant",
			ExpiresAt: expiresAt,
		},
	}

	srv, mint := setupIntegrationServer(t, service.WithPublisher(fakePub))
	ownerAHeaders := map[string]string{"Authorization": "Bearer " + mint("owner-a-"+suffix, "app")}
	ownerBHeaders := map[string]string{"Authorization": "Bearer " + mint("owner-b-"+suffix, "app")}

	resp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs", ownerAHeaders, api.CreateRunRequest{
		ID: runID, TemplateID: "standup-" + suffix, ResolvedTemplateYAML: "title: Standup\n",
		StartedAt: time.Now().UTC().Truncate(time.Second), DurationMinutes: 15,
		InitialEventID: "init-" + suffix, InitialPath: "open",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create run: %d", resp.StatusCode)
	}

	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/share-link", ownerAHeaders, nil)
	var shareResp api.ShareLinkResponse
	_ = json.NewDecoder(resp.Body).Decode(&shareResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || shareResp.ShareToken == "" {
		t.Fatalf("share link: %d", resp.StatusCode)
	}

	// Owner A gets 200 with grant and serverTime.
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/realtime-grant", ownerAHeaders, nil)
	var ownerGrant api.RealtimeGrantResponse
	_ = json.NewDecoder(resp.Body).Decode(&ownerGrant)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || ownerGrant.Channel != realtime.ChannelForRun(runID) || ownerGrant.Token != "v1.test.grant" || ownerGrant.ServerTime.IsZero() {
		t.Fatalf("owner grant failed: %d %+v", resp.StatusCode, ownerGrant)
	}

	// Share holder gets 200 with grant and serverTime.
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/share/"+shareResp.ShareToken+"/realtime-grant", nil, nil)
	var shareGrant api.RealtimeGrantResponse
	_ = json.NewDecoder(resp.Body).Decode(&shareGrant)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || shareGrant.Channel != realtime.ChannelForRun(runID) || shareGrant.Token != "v1.test.grant" || shareGrant.ServerTime.IsZero() {
		t.Fatalf("share grant failed: %d %+v", resp.StatusCode, shareGrant)
	}

	// Other owner and bad share token get 404 without minting grants.
	callsBefore := fakePub.grantCalls
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/realtime-grant", ownerBHeaders, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("other owner status = %d, want 404", resp.StatusCode)
	}
	resp = doJSON(t, http.MethodPost, srv.URL+"/api/v1/share/bad-share-token-00000/realtime-grant", nil, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bad share token status = %d, want 404", resp.StatusCode)
	}
	if fakePub.grantCalls != callsBefore {
		t.Fatalf("unauthorized requests called CreateRunGrant: before=%d after=%d", callsBefore, fakePub.grantCalls)
	}

	// Unconfigured NoopPublisher returns 503 realtime_unavailable on both routes.
	noopSrv, noopMint := setupIntegrationServer(t)
	noopHeaders := map[string]string{"Authorization": "Bearer " + noopMint("owner-n-"+suffix, "app")}
	noopRunID := "noop-run-" + suffix
	resp = doJSON(t, http.MethodPost, noopSrv.URL+"/api/v1/meeting-runs", noopHeaders, api.CreateRunRequest{
		ID: noopRunID, TemplateID: "standup-" + suffix, ResolvedTemplateYAML: "title: Standup\n",
		StartedAt: time.Now().UTC().Truncate(time.Second), DurationMinutes: 15,
		InitialEventID: "noop-init-" + suffix, InitialPath: "open",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("noop create run: %d", resp.StatusCode)
	}
	resp = doJSON(t, http.MethodPost, noopSrv.URL+"/api/v1/meeting-runs/"+noopRunID+"/share-link", noopHeaders, nil)
	var noopShare api.ShareLinkResponse
	_ = json.NewDecoder(resp.Body).Decode(&noopShare)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || noopShare.ShareToken == "" {
		t.Fatalf("noop share link: %d", resp.StatusCode)
	}

	for _, tc := range []struct {
		name    string
		url     string
		headers map[string]string
	}{
		{"owner", noopSrv.URL + "/api/v1/meeting-runs/" + noopRunID + "/realtime-grant", noopHeaders},
		{"share", noopSrv.URL + "/api/v1/share/" + noopShare.ShareToken + "/realtime-grant", nil},
	} {
		resp = doJSON(t, http.MethodPost, tc.url, tc.headers, nil)
		var errBody api.ErrorResponse
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || errBody.Error != "realtime_unavailable" {
			t.Fatalf("noop %s grant = %d %+v, want 503 realtime_unavailable", tc.name, resp.StatusCode, errBody)
		}
	}
}

func TestShareLinkReuseAndRotateHTTP(t *testing.T) {
	srv, mint := setupIntegrationServer(t)
	suffix := uuid.NewString()[:8]
	headers := map[string]string{"Authorization": "Bearer " + mint("share-user-"+suffix, "app")}
	runID := "share-run-" + suffix

	resp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs", headers, api.CreateRunRequest{
		ID: runID, TemplateID: "standup-" + suffix, ResolvedTemplateYAML: "title: Standup\n",
		StartedAt: time.Now().UTC().Truncate(time.Second), DurationMinutes: 15,
		InitialEventID: "init-" + suffix, InitialPath: "open/a",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create run: %d", resp.StatusCode)
	}

	// Calling POST /share-link twice returns the SAME share token.
	resp1 := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/share-link", headers, nil)
	var s1 api.ShareLinkResponse
	_ = json.NewDecoder(resp1.Body).Decode(&s1)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || s1.ShareToken == "" {
		t.Fatalf("first share link failed: %d %+v", resp1.StatusCode, s1)
	}

	resp2 := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/share-link", headers, nil)
	var s2 api.ShareLinkResponse
	_ = json.NewDecoder(resp2.Body).Decode(&s2)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || s2.ShareToken != s1.ShareToken {
		t.Fatalf("second share link must return same token: first=%q second=%q status=%d", s1.ShareToken, s2.ShareToken, resp2.StatusCode)
	}

	// POST /share-link/rotate issues a new token and invalidates the old one.
	resp3 := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/share-link/rotate", headers, nil)
	var s3 api.ShareLinkResponse
	_ = json.NewDecoder(resp3.Body).Decode(&s3)
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK || s3.ShareToken == "" || s3.ShareToken == s1.ShareToken {
		t.Fatalf("rotate share link failed: status=%d old=%q new=%q", resp3.StatusCode, s1.ShareToken, s3.ShareToken)
	}

	oldRead := doJSON(t, http.MethodGet, srv.URL+"/api/v1/share/"+s1.ShareToken, nil, nil)
	_ = oldRead.Body.Close()
	if oldRead.StatusCode != http.StatusNotFound {
		t.Fatalf("old share token must be invalidated after rotate, got %d", oldRead.StatusCode)
	}
	newRead := doJSON(t, http.MethodGet, srv.URL+"/api/v1/share/"+s3.ShareToken, nil, nil)
	_ = newRead.Body.Close()
	if newRead.StatusCode != http.StatusOK {
		t.Fatalf("new rotated share token must work, got %d", newRead.StatusCode)
	}

	// POST /share-link?rotate=true also rotates cleanly.
	resp4 := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+runID+"/share-link?rotate=true", headers, nil)
	var s4 api.ShareLinkResponse
	_ = json.NewDecoder(resp4.Body).Decode(&s4)
	_ = resp4.Body.Close()
	if resp4.StatusCode != http.StatusOK || s4.ShareToken == "" || s4.ShareToken == s3.ShareToken {
		t.Fatalf("query rotate share link failed: status=%d prev=%q next=%q", resp4.StatusCode, s3.ShareToken, s4.ShareToken)
	}
	prevRead := doJSON(t, http.MethodGet, srv.URL+"/api/v1/share/"+s3.ShareToken, nil, nil)
	_ = prevRead.Body.Close()
	if prevRead.StatusCode != http.StatusNotFound {
		t.Fatalf("previous share token must be invalidated after ?rotate=true, got %d", prevRead.StatusCode)
	}
}

func TestBadInputPagingAndActivePathHTTP(t *testing.T) {
	srv, mint := setupIntegrationServer(t)
	suffix := uuid.NewString()[:8]
	headers := map[string]string{"Authorization": "Bearer " + mint("edge-user-"+suffix, "app")}

	// F23: Bad inputs return 400 (never 500).
	badTypeResp := doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-types/bad-yaml-"+suffix, headers, api.SaveMeetingTypeRequest{
		YAMLContent: "title: [unclosed",
	})
	_ = badTypeResp.Body.Close()
	if badTypeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad YAML status = %d, want 400", badTypeResp.StatusCode)
	}

	nulTypeResp := doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-types/nul-"+suffix, headers, api.SaveMeetingTypeRequest{
		Title:       "Bad\x00Title",
		YAMLContent: "title: Ok\n",
	})
	_ = nulTypeResp.Body.Close()
	if nulTypeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("NUL byte title status = %d, want 400", nulTypeResp.StatusCode)
	}

	overflowRunResp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs", headers, api.CreateRunRequest{
		ID: "overflow-" + suffix, TemplateID: "t1", ResolvedTemplateYAML: "title: T1\n",
		StartedAt: time.Now().UTC(), DurationMinutes: 999999999999,
		InitialEventID: "init-ov-" + suffix, InitialPath: "s/a",
	})
	_ = overflowRunResp.Body.Close()
	if overflowRunResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("overflow durationMinutes status = %d, want 400", overflowRunResp.StatusCode)
	}

	// F25: Create 3 meeting types & 3 runs, verify paging and invalid limit/offset -> 400.
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 3 {
		typeID := "pg-type-" + string(rune('a'+i)) + "-" + suffix
		r := doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-types/"+typeID, headers, api.SaveMeetingTypeRequest{
			YAMLContent: "title: Type " + string(rune('A'+i)) + "\n",
		})
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("save type %d: %d", i, r.StatusCode)
		}
		runID := "pg-run-" + string(rune('a'+i)) + "-" + suffix
		cr := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs", headers, api.CreateRunRequest{
			ID: runID, TemplateID: typeID, ResolvedTemplateYAML: "title: Type\n",
			StartedAt: now.Add(time.Duration(i) * time.Minute), DurationMinutes: 15,
			InitialEventID: "pg-init-" + string(rune('a'+i)) + "-" + suffix, InitialPath: "s/a",
		})
		_ = cr.Body.Close()
		if cr.StatusCode != http.StatusCreated {
			t.Fatalf("create run %d: %d", i, cr.StatusCode)
		}
	}

	// Paged meeting-types: limit=2&offset=1 -> 2 items.
	mtResp := doJSON(t, http.MethodGet, srv.URL+"/api/v1/meeting-types?limit=2&offset=1", headers, nil)
	var mtList api.MeetingTypeListResponse
	_ = json.NewDecoder(mtResp.Body).Decode(&mtList)
	_ = mtResp.Body.Close()
	if mtResp.StatusCode != http.StatusOK || len(mtList.Types) != 2 {
		t.Fatalf("paged meeting-types failed: status=%d len=%d", mtResp.StatusCode, len(mtList.Types))
	}

	// Paged library: limit=2&offset=1 -> 2 unfinished runs & 2 types.
	libResp := doJSON(t, http.MethodGet, srv.URL+"/api/v1/library?limit=2&offset=1", headers, nil)
	var lib model.LibraryView
	_ = json.NewDecoder(libResp.Body).Decode(&lib)
	_ = libResp.Body.Close()
	if libResp.StatusCode != http.StatusOK || len(lib.Unfinished) != 2 || len(lib.Types) != 2 || lib.Current == nil {
		t.Fatalf("paged library failed: status=%d unfinished=%d types=%d current=%v", libResp.StatusCode, len(lib.Unfinished), len(lib.Types), lib.Current)
	}

	// Invalid paging params return 400.
	for _, q := range []string{"limit=-1", "limit=0", "limit=201", "offset=-1", "limit=abc"} {
		for _, ep := range []string{"/api/v1/library?", "/api/v1/meeting-types?"} {
			bad := doJSON(t, http.MethodGet, srv.URL+ep+q, headers, nil)
			_ = bad.Body.Close()
			if bad.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s%s status = %d, want 400", ep, q, bad.StatusCode)
			}
		}
	}

	// F6: activePath matches between owner GET and share GET after appending events.
	targetRun := "pg-run-a-" + suffix
	evResp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+targetRun+"/events", headers, api.AppendEventsRequest{
		Events: []api.AppendEventItem{
			{ID: "ev-a1-" + suffix, Path: "s/a", EventType: model.EventCompleted, Timestamp: now.Add(time.Minute)},
			{ID: "ev-a2-" + suffix, Path: "s/b", EventType: model.EventActivated, Timestamp: now.Add(time.Minute)},
		},
	})
	_ = evResp.Body.Close()
	if evResp.StatusCode != http.StatusOK {
		t.Fatalf("append events: %d", evResp.StatusCode)
	}
	shResp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs/"+targetRun+"/share-link", headers, nil)
	var sh api.ShareLinkResponse
	_ = json.NewDecoder(shResp.Body).Decode(&sh)
	_ = shResp.Body.Close()
	if shResp.StatusCode != http.StatusOK {
		t.Fatalf("share link: %d", shResp.StatusCode)
	}
	ownerGet := doJSON(t, http.MethodGet, srv.URL+"/api/v1/meeting-runs/"+targetRun, headers, nil)
	var ownerSnap model.RunSnapshot
	_ = json.NewDecoder(ownerGet.Body).Decode(&ownerSnap)
	_ = ownerGet.Body.Close()
	shareGet := doJSON(t, http.MethodGet, srv.URL+"/api/v1/share/"+sh.ShareToken, nil, nil)
	var shareSnap model.RunSnapshot
	_ = json.NewDecoder(shareGet.Body).Decode(&shareSnap)
	_ = shareGet.Body.Close()
	if ownerSnap.Run.ActivePath == nil || *ownerSnap.Run.ActivePath != "s/b" {
		t.Fatalf("owner GET activePath = %v, want s/b", ownerSnap.Run.ActivePath)
	}
	if shareSnap.Run.ActivePath == nil || *shareSnap.Run.ActivePath != "s/b" {
		t.Fatalf("share GET activePath = %v, want s/b", shareSnap.Run.ActivePath)
	}
}
