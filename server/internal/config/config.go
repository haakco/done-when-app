package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPort              = "8080"
	defaultDBMaxConns        = 10
	defaultDBMinConns        = 2
	defaultDBMaxConnLifetime = 30 * time.Minute
	defaultDBMaxConnIdleTime = 5 * time.Minute
	defaultAuthAudiences     = "app,app-native"
)

// Config holds runtime configuration parsed from environment variables.
type Config struct {
	Port                 string
	DatabaseURL          string
	DBMaxConns           int32
	DBMinConns           int32
	DBMaxConnLifetime    time.Duration
	DBMaxConnIdleTime    time.Duration
	AuthIssuer           string
	AuthEnvironmentID    string
	AuthAudiences        []string
	AuthJWKSURL          string
	RealtimeAPIURL       string
	RealtimeAppSlug      string
	RealtimeToken        string
	InternalToken        string
	RunMigrationsOnStart bool
}

// RealtimeEnabled reports whether all three Custd realtime settings are configured.
func (c Config) RealtimeEnabled() bool {
	return c.RealtimeAPIURL != "" && c.RealtimeAppSlug != "" && c.RealtimeToken != ""
}

// RealtimePartiallyConfigured reports whether only some realtime settings were provided.
func (c Config) RealtimePartiallyConfigured() bool {
	set := 0
	if c.RealtimeAPIURL != "" {
		set++
	}
	if c.RealtimeAppSlug != "" {
		set++
	}
	if c.RealtimeToken != "" {
		set++
	}
	return set > 0 && set < 3
}

// Load parses and validates server configuration from environment variables.
func Load() (Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LoadFrom parses and validates server configuration using the provided lookup function.
func LoadFrom(lookup func(string) (string, bool)) (Config, error) {
	cfg := Config{
		Port:              getString(lookup, "PORT", defaultPort),
		DatabaseURL:       strings.TrimSpace(getString(lookup, "DATABASE_URL", "")),
		DBMaxConnLifetime: defaultDBMaxConnLifetime,
		DBMaxConnIdleTime: defaultDBMaxConnIdleTime,
		AuthIssuer:        strings.TrimRight(strings.TrimSpace(getString(lookup, "CUSTD_AUTH_ISSUER", "")), "/"),
		AuthEnvironmentID: strings.TrimSpace(getString(lookup, "CUSTD_AUTH_ENVIRONMENT_ID", "")),
		AuthJWKSURL:       strings.TrimSpace(getString(lookup, "CUSTD_AUTH_JWKS_URL", "")),
		RealtimeAPIURL:    strings.TrimRight(strings.TrimSpace(getString(lookup, "CUSTD_REALTIME_API_URL", "")), "/"),
		RealtimeAppSlug:   strings.TrimSpace(getString(lookup, "CUSTD_REALTIME_APP_SLUG", "")),
		RealtimeToken:     strings.TrimSpace(getString(lookup, "CUSTD_REALTIME_TOKEN", "")),
		InternalToken:     strings.TrimSpace(getString(lookup, "INTERNAL_TOKEN", "")),
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("config: DATABASE_URL is required")
	}
	if err := loadDBPoolSettings(lookup, &cfg); err != nil {
		return Config{}, err
	}
	if err := loadAuthSettings(lookup, &cfg); err != nil {
		return Config{}, err
	}
	runMig, err := getBool(lookup, "RUN_MIGRATIONS_ON_START", false)
	if err != nil {
		return Config{}, err
	}
	cfg.RunMigrationsOnStart = runMig
	return cfg, nil
}

func loadDBPoolSettings(lookup func(string) (string, bool), cfg *Config) error {
	maxConns, err := getInt32(lookup, "DB_MAX_CONNS", defaultDBMaxConns)
	if err != nil || maxConns <= 0 {
		return fmt.Errorf("config: DB_MAX_CONNS must be a positive integer")
	}
	minConns, err := getInt32(lookup, "DB_MIN_CONNS", defaultDBMinConns)
	if err != nil || minConns < 0 || minConns > maxConns {
		return fmt.Errorf("config: DB_MIN_CONNS must be between 0 and DB_MAX_CONNS")
	}
	cfg.DBMaxConns = maxConns
	cfg.DBMinConns = minConns
	return loadDBDurations(lookup, cfg)
}

func loadDBDurations(lookup func(string) (string, bool), cfg *Config) error {
	if raw := strings.TrimSpace(getString(lookup, "DB_MAX_CONN_LIFETIME", "")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return fmt.Errorf("config: invalid DB_MAX_CONN_LIFETIME %q", raw)
		}
		cfg.DBMaxConnLifetime = d
	}
	if raw := strings.TrimSpace(getString(lookup, "DB_MAX_CONN_IDLE_TIME", "")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return fmt.Errorf("config: invalid DB_MAX_CONN_IDLE_TIME %q", raw)
		}
		cfg.DBMaxConnIdleTime = d
	}
	return nil
}

func loadAuthSettings(lookup func(string) (string, bool), cfg *Config) error {
	if cfg.AuthIssuer == "" {
		return nil
	}
	if cfg.AuthEnvironmentID == "" {
		return errors.New("config: CUSTD_AUTH_ENVIRONMENT_ID is required when CUSTD_AUTH_ISSUER is set")
	}
	rawAudiences := getString(lookup, "CUSTD_AUTH_AUDIENCES", defaultAuthAudiences)
	audiences := parseCSV(rawAudiences)
	if len(audiences) == 0 {
		return errors.New("config: CUSTD_AUTH_AUDIENCES must list at least one audience")
	}
	cfg.AuthAudiences = audiences
	return nil
}

func getString(lookup func(string) (string, bool), key, fallback string) string {
	val, ok := lookup(key)
	if !ok {
		return fallback
	}
	return val
}

func getInt32(lookup func(string) (string, bool), key string, fallback int32) (int32, error) {
	raw := strings.TrimSpace(getString(lookup, key, ""))
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return 0, err
	}
	return int32(n), nil
}

func getBool(lookup func(string) (string, bool), key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(getString(lookup, key, ""))
	if raw == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("config: invalid %s %q", key, raw)
	}
	return b, nil
}

func parseCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
