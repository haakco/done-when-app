package config

import (
	"slices"
	"testing"
)

func mapLookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		val, ok := values[key]
		return val, ok
	}
}

func TestLoadFrom_CustdHostingEnvAndClientCredentials(t *testing.T) {
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"DATABASE_URL":                      "postgres://user:pass@db:5432/donewhen",
		"CUSTD_ISSUER":                      "https://done-when.auth.custd.com/",
		"CUSTD_ENVIRONMENT_ID":              "01a1f40f-d09c-71b0-9300-a4ffd49fe5dd",
		"CUSTD_APPLICATION_AUDIENCE":        "app",
		"CUSTD_APPLICATION_NATIVE_AUDIENCE": "app-native",
		"CUSTD_API_URL":                     "https://custd.com/",
		"CUSTD_APP_SLUG":                    "done-when",
		"CUSTD_TOKEN_URL":                   "https://login.custd.com/oauth2/token",
		"CUSTD_APP_CLIENT_ID":               "app-server-client",
		"CUSTD_APP_CLIENT_SECRET":           "super-secret-value",
	}))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.AuthIssuer != "https://done-when.auth.custd.com" {
		t.Fatalf("AuthIssuer = %q", cfg.AuthIssuer)
	}
	if cfg.AuthEnvironmentID != "01a1f40f-d09c-71b0-9300-a4ffd49fe5dd" {
		t.Fatalf("AuthEnvironmentID = %q", cfg.AuthEnvironmentID)
	}
	if !slices.Equal(cfg.AuthAudiences, []string{"app", "app-native"}) {
		t.Fatalf("AuthAudiences = %v, want [app app-native]", cfg.AuthAudiences)
	}
	if cfg.RealtimeAPIURL != "https://custd.com" || cfg.RealtimeAppSlug != "done-when" {
		t.Fatalf("Realtime target = %q / %q", cfg.RealtimeAPIURL, cfg.RealtimeAppSlug)
	}
	if cfg.RealtimeAPIAudience != "custd" {
		t.Fatalf("RealtimeAPIAudience = %q, want default custd", cfg.RealtimeAPIAudience)
	}
	if !cfg.RealtimeEnabled() || !cfg.RealtimeClientCredsConfigured() || cfg.RealtimePartiallyConfigured() {
		t.Fatalf("unexpected realtime flags: enabled=%v creds=%v partial=%v",
			cfg.RealtimeEnabled(), cfg.RealtimeClientCredsConfigured(), cfg.RealtimePartiallyConfigured())
	}
}

func TestLoadFrom_LegacyAudiencesDeduplicated(t *testing.T) {
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"DATABASE_URL":               "postgres://user:pass@db:5432/donewhen",
		"CUSTD_ISSUER":               "https://done-when.auth.custd.com",
		"CUSTD_AUTH_ISSUER":          "https://ignored.example",
		"CUSTD_ENVIRONMENT_ID":       "env-1",
		"CUSTD_APPLICATION_AUDIENCE": "app",
		"CUSTD_APPLICATION_NATIVE_AUDIENCE": "app",
		"CUSTD_API_URL":              "https://custd.com",
		"CUSTD_APP_SLUG":             "done-when",
		"CUSTD_API_AUDIENCE":         "custom-aud",
		"CUSTD_TOKEN_URL":            "https://login.custd.com/oauth2/token",
		"CUSTD_APP_CLIENT_ID":        "client-id",
		"CUSTD_APP_CLIENT_SECRET":    "client-secret",
	}))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if !slices.Equal(cfg.AuthAudiences, []string{"app"}) {
		t.Fatalf("AuthAudiences = %v, want deduplicated [app]", cfg.AuthAudiences)
	}
	if cfg.RealtimeAPIAudience != "custom-aud" {
		t.Fatalf("RealtimeAPIAudience = %q, want custom-aud", cfg.RealtimeAPIAudience)
	}
}

func TestLoadFrom_FallbackAuthAndStaticRealtimeToken(t *testing.T) {
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"DATABASE_URL":             "postgres://user:pass@db:5432/donewhen",
		"CUSTD_AUTH_ISSUER":        "https://local.auth.custd.com/",
		"CUSTD_AUTH_ENVIRONMENT_ID": "env-local",
		"CUSTD_AUTH_AUDIENCES":     "web,native",
		"CUSTD_REALTIME_API_URL":   "http://127.0.0.1:8100/",
		"CUSTD_REALTIME_APP_SLUG":  "done-when",
		"CUSTD_REALTIME_TOKEN":     "static-dev-token",
	}))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.AuthIssuer != "https://local.auth.custd.com" || cfg.AuthEnvironmentID != "env-local" {
		t.Fatalf("unexpected auth fallback: %q / %q", cfg.AuthIssuer, cfg.AuthEnvironmentID)
	}
	if !slices.Equal(cfg.AuthAudiences, []string{"web", "native"}) {
		t.Fatalf("AuthAudiences = %v, want [web native]", cfg.AuthAudiences)
	}
	if !cfg.RealtimeEnabled() || cfg.RealtimeClientCredsConfigured() || cfg.RealtimePartiallyConfigured() {
		t.Fatalf("unexpected realtime flags: enabled=%v creds=%v partial=%v",
			cfg.RealtimeEnabled(), cfg.RealtimeClientCredsConfigured(), cfg.RealtimePartiallyConfigured())
	}
}

func TestLoadFrom_PartialRealtimeConfig(t *testing.T) {
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"DATABASE_URL":        "postgres://user:pass@db:5432/donewhen",
		"CUSTD_API_URL":       "https://custd.com",
		"CUSTD_APP_SLUG":      "done-when",
		"CUSTD_APP_CLIENT_ID": "only-id-no-secret",
	}))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.RealtimeEnabled() || !cfg.RealtimePartiallyConfigured() {
		t.Fatalf("expected partial realtime config: enabled=%v partial=%v",
			cfg.RealtimeEnabled(), cfg.RealtimePartiallyConfigured())
	}
}
