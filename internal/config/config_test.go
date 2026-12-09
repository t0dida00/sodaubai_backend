package config

import (
	"strings"
	"testing"
	"time"
)

const testDatabaseURL = "postgres://u:p@localhost:5432/db"

// env returns a getenv with DATABASE_URL set plus vars.
func env(vars map[string]string) func(string) string {
	return func(key string) string {
		if v, ok := vars[key]; ok {
			return v
		}
		if key == "DATABASE_URL" {
			return testDatabaseURL
		}
		return ""
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want 8080", cfg.Port)
	}
	if cfg.ShutdownTimeout != 10*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 10s", cfg.ShutdownTimeout)
	}
	if cfg.DatabaseURL != testDatabaseURL {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := load(env(map[string]string{"PORT": "9000", "SHUTDOWN_TIMEOUT": "3s"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 9000 {
		t.Errorf("Port = %d, want 9000", cfg.Port)
	}
	if cfg.ShutdownTimeout != 3*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 3s", cfg.ShutdownTimeout)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	cases := map[string]map[string]string{
		"non-numeric port":  {"PORT": "abc"},
		"port out of range": {"PORT": "70000"},
		"zero port":         {"PORT": "0"},
		"bad duration":      {"SHUTDOWN_TIMEOUT": "soon"},
		"negative duration": {"SHUTDOWN_TIMEOUT": "-1s"},
		"missing database":  {"DATABASE_URL": ""},
	}
	for name, vars := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := load(env(vars)); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func TestLoadSecurity(t *testing.T) {
	cfg, err := load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.InternalToken != "" || cfg.RateLimitPublic != 300 || cfg.RateLimitSearchLog != 10 || cfg.RateLimitLogin != 10 {
		t.Errorf("defaults: %+v", cfg)
	}
	token := strings.Repeat("k", 32)
	cfg, err = load(env(map[string]string{"HOST": "0.0.0.0", "INTERNAL_TOKEN": token, "RATE_LIMIT_PUBLIC": "0", "RATE_LIMIT_LOGIN": "5"}))
	if err != nil || cfg.Host != "0.0.0.0" || cfg.InternalToken != token || cfg.RateLimitPublic != 0 || cfg.RateLimitLogin != 5 {
		t.Errorf("overrides: %+v, %v", cfg, err)
	}
	for name, vars := range map[string]map[string]string{
		"short token":    {"INTERNAL_TOKEN": "short"},
		"negative limit": {"RATE_LIMIT_SEARCH_LOG": "-1"},
		"word limit":     {"RATE_LIMIT_LOGIN": "many"},
	} {
		if _, err := load(env(vars)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
