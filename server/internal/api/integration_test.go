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
	"slices"
	"strings"
	"sync"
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
	"github.com/haakco/done-when-app/server/internal/testdb"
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
	dsn := testdb.URL(t)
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

	// A device that was offline when someone else finished keeps its note; timing and roll call stay closed.
	noBase := int64(0)
	resp = doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-runs/"+runID+"/notes/late-note", webHeaders, api.UpsertNoteRequest{
		Kind: model.NoteKindMeeting, Body: "written offline", BaseRevision: &noBase,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("late note after finish = %d, want 200", resp.StatusCode)
	}
	resp = doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-runs/"+runID+"/roll-call", webHeaders, api.UpsertRollCallRequest{
		Data: model.RollCallData{Original: []string{"Late"}, Present: []string{"Late"}, Additional: []string{}}, BaseRevision: &noBase,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("roll call after finish = %d, want 409", resp.StatusCode)
	}
	// Summaries and exports are built from these two reads.
	for _, read := range []struct {
		url     string
		headers map[string]string
	}{
		{srv.URL + "/api/v1/meeting-runs/" + runID, webHeaders},
		{srv.URL + "/api/v1/share/" + shareResp.ShareToken, nil},
	} {
		resp = doJSON(t, http.MethodGet, read.url, read.headers, nil)
		var snap model.RunSnapshot
		_ = json.NewDecoder(resp.Body).Decode(&snap)
		_ = resp.Body.Close()
		hasLateNote := slices.ContainsFunc(snap.Notes, func(n model.RunNote) bool { return n.Body == "written offline" })
		if !hasLateNote || snap.Run.CompletedAt == nil || snap.Run.FinishSummary == nil || snap.Run.FinishSummary.ActualDurationSeconds != 1800 {
			t.Fatalf("GET %s after late note: %+v", read.url, snap)
		}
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

func TestClaimOwnerLinkRejectsOldAnonymousLinkAndConcurrencyHTTP(t *testing.T) {
	srv, mint := setupIntegrationServer(t)

	// Run 15 concurrent claim vs anonymous-link write rounds to prove zero lost writes.
	for round := range 15 {
		suffix := uuid.NewString()[:8]
		resp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/owner-links", nil, nil)
		var linkResp api.OwnerLinkResponse
		_ = json.NewDecoder(resp.Body).Decode(&linkResp)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("round %d mint owner link: %d", round, resp.StatusCode)
		}

		linkHeaders := map[string]string{auth.OwnerTokenHeader: linkResp.OwnerToken}
		acctHeaders := map[string]string{"Authorization": "Bearer " + mint("claim-race-"+suffix, "app")}
		claimHeaders := map[string]string{
			"Authorization":       acctHeaders["Authorization"],
			auth.OwnerTokenHeader: linkResp.OwnerToken,
		}

		const writers = 6
		type writeOutcome struct {
			typeID string
			status int
		}
		outcomes := make([]writeOutcome, writers)
		startGate := make(chan struct{})
		var wg sync.WaitGroup

		for w := range writers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startGate
				typeID := "race-type-" + suffix + "-" + string(rune('a'+idx))
				r := doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-types/"+typeID, linkHeaders, map[string]any{
					"title":       "Race Type",
					"yamlContent": "title: Race Type\n",
				})
				_ = r.Body.Close()
				outcomes[idx] = writeOutcome{typeID: typeID, status: r.StatusCode}
			}(w)
		}

		var claimStatus int
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			r := doJSON(t, http.MethodPost, srv.URL+"/api/v1/owner-links/claim", claimHeaders, nil)
			_ = r.Body.Close()
			claimStatus = r.StatusCode
		}()

		close(startGate)
		wg.Wait()

		if claimStatus != http.StatusOK {
			t.Fatalf("round %d claim failed: status=%d", round, claimStatus)
		}

		// Every anonymous write that succeeded (200) MUST now be owned by the signed-in account.
		// Every write that ran after claim MUST have been rejected with 401 Unauthorized.
		for _, out := range outcomes {
			switch out.status {
			case http.StatusOK:
				getResp := doJSON(t, http.MethodGet, srv.URL+"/api/v1/meeting-types/"+out.typeID, acctHeaders, nil)
				_ = getResp.Body.Close()
				if getResp.StatusCode != http.StatusOK {
					t.Fatalf("round %d LOST WORK: anonymous write for %s returned 200 but account GET returned %d", round, out.typeID, getResp.StatusCode)
				}
			case http.StatusUnauthorized:
				// Expected for post-claim writes so browser retries with Bearer token.
			default:
				t.Fatalf("round %d unexpected status %d for concurrent anonymous write %s", round, out.status, out.typeID)
			}
		}

		// Post-claim writes & reads using the old anonymous owner token MUST return 401.
		afterWrite := doJSON(t, http.MethodPut, srv.URL+"/api/v1/meeting-types/after-"+suffix, linkHeaders, map[string]any{
			"title":       "After Claim",
			"yamlContent": "title: After Claim\n",
		})
		_ = afterWrite.Body.Close()
		if afterWrite.StatusCode != http.StatusUnauthorized {
			t.Fatalf("round %d post-claim anonymous PUT status = %d, want 401", round, afterWrite.StatusCode)
		}
		afterRead := doJSON(t, http.MethodGet, srv.URL+"/api/v1/library", linkHeaders, nil)
		_ = afterRead.Body.Close()
		if afterRead.StatusCode != http.StatusUnauthorized {
			t.Fatalf("round %d post-claim anonymous GET /library status = %d, want 401", round, afterRead.StatusCode)
		}
	}
}

func TestNoteAndRollCallSavesNeverOverwriteUnseenRevisions(t *testing.T) {
	srv, mint := setupIntegrationServer(t)
	suffix := uuid.NewString()[:8]
	headers := map[string]string{"Authorization": "Bearer " + mint("conflict-user-"+suffix, "app")}
	runID := "conflict-run-" + suffix

	resp := doJSON(t, http.MethodPost, srv.URL+"/api/v1/meeting-runs", headers, api.CreateRunRequest{
		ID: runID, TemplateID: "standup-" + suffix, ResolvedTemplateYAML: "title: Standup\n",
		StartedAt: time.Now().UTC().Truncate(time.Second), DurationMinutes: 15,
		InitialEventID: "init-" + suffix, InitialPath: "open/a",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create run: %d", resp.StatusCode)
	}

	base := func(rev int64) *int64 { return &rev }
	noteURL := srv.URL + "/api/v1/meeting-runs/" + runID + "/notes/note-1"
	rcURL := srv.URL + "/api/v1/meeting-runs/" + runID + "/roll-call"
	present := func(names ...string) model.RollCallData {
		return model.RollCallData{Original: names, Present: names, Additional: []string{}}
	}

	// Device A and B both start from revision 1. B saves; A then sends an edit made from revision 1,
	// having counted two offline saves of its own.
	steps := []struct {
		name     string
		text     string
		base     *int64
		revision int64
		status   int
		stored   string
		storedAt int64
	}{
		{name: "first save", text: "one", base: base(0), status: http.StatusOK, stored: "one", storedAt: 1},
		{name: "device B edits revision 1", text: "one+B", base: base(1), status: http.StatusOK, stored: "one+B", storedAt: 2},
		{name: "retry after a lost response", text: "one+B", base: base(1), status: http.StatusOK, stored: "one+B", storedAt: 2},
		{name: "device A edits revision 1 offline", text: "one+A", base: base(1), revision: 3, status: http.StatusConflict, stored: "one+B", storedAt: 2},
		{name: "client without baseRevision, stale", text: "old", revision: 2, status: http.StatusConflict, stored: "one+B", storedAt: 2},
		{name: "client without baseRevision, skipping ahead", text: "old", revision: 9, status: http.StatusConflict, stored: "one+B", storedAt: 2},
		{name: "client without baseRevision, current", text: "next", revision: 3, status: http.StatusOK, stored: "next", storedAt: 3},
		{name: "device A merges", text: "next+A", base: base(3), status: http.StatusOK, stored: "next+A", storedAt: 4},
	}
	for _, step := range steps {
		resp := doJSON(t, http.MethodPut, noteURL, headers, api.UpsertNoteRequest{
			Kind: model.NoteKindMeeting, Body: step.text, BaseRevision: step.base, Revision: step.revision,
		})
		var note api.NoteConflictResponse
		_ = json.NewDecoder(resp.Body).Decode(&note)
		_ = resp.Body.Close()
		if resp.StatusCode != step.status || note.Note.Body != step.stored || note.Note.Revision != step.storedAt {
			t.Fatalf("note, %s: status=%d note=%+v, want %d %q rev %d", step.name, resp.StatusCode, note.Note, step.status, step.stored, step.storedAt)
		}
		if (note.Error == "conflict") != (step.status == http.StatusConflict) {
			t.Fatalf("note, %s: error = %q", step.name, note.Error)
		}

		resp = doJSON(t, http.MethodPut, rcURL, headers, api.UpsertRollCallRequest{
			Data: present(step.text), BaseRevision: step.base, Revision: step.revision,
		})
		var rc api.RollCallConflictResponse
		_ = json.NewDecoder(resp.Body).Decode(&rc)
		_ = resp.Body.Close()
		if resp.StatusCode != step.status || len(rc.RollCall.Data.Present) != 1 || rc.RollCall.Data.Present[0] != step.stored || rc.RollCall.Revision != step.storedAt {
			t.Fatalf("roll call, %s: status=%d rollCall=%+v, want %d %q rev %d", step.name, resp.StatusCode, rc.RollCall, step.status, step.stored, step.storedAt)
		}
	}
}

func TestMeetingTypeOptimisticConcurrencyHTTP(t *testing.T) {
	srv, mint := setupIntegrationServer(t)
	suffix := uuid.NewString()[:8]
	headers := map[string]string{"Authorization": "Bearer " + mint("mt-occ-"+suffix, "app")}
	typeURL := srv.URL + "/api/v1/meeting-types/occ-" + suffix

	// Initial create -> version 1.
	resp1 := doJSON(t, http.MethodPut, typeURL, headers, map[string]any{
		"title":       "Version One",
		"yamlContent": "title: Version One\n",
	})
	var v1 api.MeetingTypeResponse
	_ = json.NewDecoder(resp1.Body).Decode(&v1)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || v1.Type.Version != 1 {
		t.Fatalf("initial save: status=%d type=%+v", resp1.StatusCode, v1.Type)
	}

	// Matching expectedVersion=1 -> succeeds as version 2.
	resp2 := doJSON(t, http.MethodPut, typeURL, headers, map[string]any{
		"title":           "Version Two",
		"yamlContent":     "title: Version Two\n",
		"expectedVersion": 1,
	})
	var v2 api.MeetingTypeResponse
	_ = json.NewDecoder(resp2.Body).Decode(&v2)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || v2.Type.Version != 2 {
		t.Fatalf("expectedVersion=1 save: status=%d type=%+v", resp2.StatusCode, v2.Type)
	}

	// Stale expectedVersion=1 -> 409 Conflict with current v2 meeting type.
	staleVerResp := doJSON(t, http.MethodPut, typeURL, headers, map[string]any{
		"title":           "Stale Device",
		"yamlContent":     "title: Stale Device\n",
		"expectedVersion": 1,
	})
	var verConflict struct {
		Error   string            `json:"error"`
		Message string            `json:"message"`
		Type    model.MeetingType `json:"type"`
	}
	_ = json.NewDecoder(staleVerResp.Body).Decode(&verConflict)
	_ = staleVerResp.Body.Close()
	if staleVerResp.StatusCode != http.StatusConflict {
		t.Fatalf("stale expectedVersion status = %d, want 409", staleVerResp.StatusCode)
	}
	if verConflict.Error != "conflict" || verConflict.Type.Version != 2 || verConflict.Type.Title != "Version Two" {
		t.Fatalf("stale expectedVersion payload = %+v, want current v2", verConflict)
	}

	// Stale expectedUpdatedAt=v1.Type.UpdatedAt -> 409 Conflict with current v2 meeting type.
	staleTsResp := doJSON(t, http.MethodPut, typeURL, headers, map[string]any{
		"title":             "Stale Timestamp",
		"yamlContent":       "title: Stale Timestamp\n",
		"expectedUpdatedAt": v1.Type.UpdatedAt,
	})
	var tsConflict struct {
		Error string            `json:"error"`
		Type  model.MeetingType `json:"type"`
	}
	_ = json.NewDecoder(staleTsResp.Body).Decode(&tsConflict)
	_ = staleTsResp.Body.Close()
	if staleTsResp.StatusCode != http.StatusConflict {
		t.Fatalf("stale expectedUpdatedAt status = %d, want 409", staleTsResp.StatusCode)
	}
	if tsConflict.Error != "conflict" || tsConflict.Type.Version != 2 {
		t.Fatalf("stale expectedUpdatedAt payload = %+v, want current v2", tsConflict)
	}

	// Matching expectedUpdatedAt=v2.Type.UpdatedAt -> succeeds as version 3.
	resp3 := doJSON(t, http.MethodPut, typeURL, headers, map[string]any{
		"title":             "Version Three",
		"yamlContent":       "title: Version Three\n",
		"expectedUpdatedAt": v2.Type.UpdatedAt,
	})
	var v3 api.MeetingTypeResponse
	_ = json.NewDecoder(resp3.Body).Decode(&v3)
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK || v3.Type.Version != 3 {
		t.Fatalf("matching expectedUpdatedAt save: status=%d type=%+v", resp3.StatusCode, v3.Type)
	}

	// Omitting guards keeps working for backward/CLI compatibility -> version 4.
	resp4 := doJSON(t, http.MethodPut, typeURL, headers, map[string]any{
		"title":       "Version Four",
		"yamlContent": "title: Version Four\n",
	})
	var v4 api.MeetingTypeResponse
	_ = json.NewDecoder(resp4.Body).Decode(&v4)
	_ = resp4.Body.Close()
	if resp4.StatusCode != http.StatusOK || v4.Type.Version != 4 {
		t.Fatalf("unguarded save: status=%d type=%+v", resp4.StatusCode, v4.Type)
	}
}
