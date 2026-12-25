package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	custd "github.com/haakco/custd-sdk-go/v3"

	"github.com/haakco/done-when-app/server/internal/model"
)

func TestNoopPublisher(t *testing.T) {
	var pub NoopPublisher
	if err := pub.PublishRunChange(t.Context(), "run-1", 1); err != nil {
		t.Fatalf("PublishRunChange returned unexpected error: %v", err)
	}
	if _, err := pub.CreateRunGrant(t.Context(), "run-1"); !errors.Is(err, model.ErrRealtimeUnavailable) {
		t.Fatalf("CreateRunGrant err = %v, want ErrRealtimeUnavailable", err)
	}
}

func TestCustdPublisherWireContract(t *testing.T) {
	expiresAt := time.Date(2026, 12, 21, 12, 5, 0, 0, time.UTC)
	var publishAuth string
	var publishPath string
	var publishBatch custd.AppRealtimePublishBatch
	var grantPath string
	var grantReq custd.AppRealtimeGrantRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/realtime/environments/env-done-when/changes":
			publishAuth = r.Header.Get("Authorization")
			publishPath = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&publishBatch); err != nil {
				t.Errorf("decode publish body: %v", err)
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(custd.AppRealtimePublishResult{Accepted: 1})
		case "/api/v1/realtime/environments/env-done-when/grants":
			grantPath = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&grantReq); err != nil {
				t.Errorf("decode grant body: %v", err)
			}
			_ = json.NewEncoder(w).Encode(custd.AppRealtimeGrant{
				Token:     "v1.grant.token",
				ExpiresAt: expiresAt,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	pub, err := NewCustdPublisher(srv.URL+"/", "env-done-when", "secret-server-token")
	if err != nil {
		t.Fatalf("NewCustdPublisher: %v", err)
	}
	t.Cleanup(func() { _ = pub.Close(context.Background()) })

	if err := pub.PublishRunChange(t.Context(), "run-42", 7); err != nil {
		t.Fatalf("PublishRunChange: %v", err)
	}
	if publishPath != "/api/v1/realtime/environments/env-done-when/changes" || publishAuth != "Bearer secret-server-token" {
		t.Fatalf("unexpected publish request: path=%q auth=%q", publishPath, publishAuth)
	}
	if len(publishBatch.Changes) != 1 || publishBatch.Changes[0].Channel != "run.run-42" || publishBatch.Changes[0].Revision != 7 {
		t.Fatalf("unexpected publish batch: %+v", publishBatch)
	}

	grant, err := pub.CreateRunGrant(t.Context(), "run-42")
	if err != nil {
		t.Fatalf("CreateRunGrant: %v", err)
	}
	if grantPath != "/api/v1/realtime/environments/env-done-when/grants" {
		t.Fatalf("unexpected grant path: %q", grantPath)
	}
	if len(grantReq.Channels) != 1 || grantReq.Channels[0] != "run.run-42" || grantReq.TTLSeconds != DefaultGrantTTLSeconds {
		t.Fatalf("unexpected grant request: %+v", grantReq)
	}
	if grant.Channel != "run.run-42" || grant.Token != "v1.grant.token" || !grant.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("unexpected grant response: %+v", grant)
	}
}

func TestNewCustdPublisherValidation(t *testing.T) {
	_, err := NewCustdPublisher("", "done-when", "secret-token")
	if err == nil {
		t.Fatal("expected error for missing base URL")
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error leaked token: %v", err)
	}
	_, err = NewCustdPublisherFromConfig(CustdPublisherConfig{
		BaseURL:      "https://custd.com",
		AppSlug:      "done-when",
		ClientID:     "client-1",
		ClientSecret: "super-secret-oauth",
	})
	if err == nil {
		t.Fatal("expected error for incomplete OAuth2 config")
	}
	if strings.Contains(err.Error(), "super-secret-oauth") {
		t.Fatalf("error leaked client secret: %v", err)
	}
}

func TestCustdPublisherClientCredentialsWireContract(t *testing.T) {
	expiresAt := time.Date(2026, 12, 21, 12, 5, 0, 0, time.UTC)
	var tokenGrantType string
	var tokenScope string
	var tokenAudience string
	var publishAuth string
	var grantAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth2/token":
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse token form: %v", err)
			}
			tokenGrantType = r.FormValue("grant_type")
			tokenScope = r.FormValue("scope")
			tokenAudience = r.FormValue("audience")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "minted-bearer-token",
				"token_type":   "bearer",
				"expires_in":   3600,
			})
		case "/api/v1/realtime/environments/env-done-when/changes":
			publishAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(custd.AppRealtimePublishResult{Accepted: 1})
		case "/api/v1/realtime/environments/env-done-when/grants":
			grantAuth = r.Header.Get("Authorization")
			_ = json.NewEncoder(w).Encode(custd.AppRealtimeGrant{
				Token:     "v1.oauth.grant",
				ExpiresAt: expiresAt,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	pub, err := NewCustdPublisherFromConfig(CustdPublisherConfig{
		BaseURL:       srv.URL,
		EnvironmentID: "env-done-when",
		AppSlug:       "done-when",
		TokenURL:      srv.URL + "/oauth2/token",
		Audience:      "custd",
		ClientID:      "app-server-client",
		ClientSecret:  "app-server-secret",
	})
	if err != nil {
		t.Fatalf("NewCustdPublisherFromConfig: %v", err)
	}
	t.Cleanup(func() { _ = pub.Close(context.Background()) })

	if err := pub.PublishRunChange(t.Context(), "run-99", 3); err != nil {
		t.Fatalf("PublishRunChange: %v", err)
	}
	grant, err := pub.CreateRunGrant(t.Context(), "run-99")
	if err != nil {
		t.Fatalf("CreateRunGrant: %v", err)
	}
	if tokenGrantType != "client_credentials" || tokenScope != RealtimePublishScope || tokenAudience != "custd" {
		t.Fatalf("unexpected token request: grant=%q scope=%q aud=%q", tokenGrantType, tokenScope, tokenAudience)
	}
	if publishAuth != "Bearer minted-bearer-token" || grantAuth != "Bearer minted-bearer-token" {
		t.Fatalf("unexpected bearer headers: publish=%q grant=%q", publishAuth, grantAuth)
	}
	if grant.Token != "v1.oauth.grant" {
		t.Fatalf("unexpected grant token: %q", grant.Token)
	}
}
