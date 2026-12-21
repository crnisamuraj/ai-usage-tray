package provider

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseCopilotUserJSON(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("free tier skips unmetered premium_interactions", func(t *testing.T) {
		raw := []byte(`{
			"quota_snapshots": {
				"chat": {"percent_remaining": 85.0, "quota_remaining": 170, "remaining": 170, "entitlement": 200, "unlimited": false, "has_quota": true},
				"completions": {"percent_remaining": 100.0, "quota_remaining": 2000, "remaining": 2000, "entitlement": 2000, "unlimited": false, "has_quota": true},
				"premium_interactions": {"percent_remaining": 0.0, "quota_remaining": 0, "remaining": 0, "entitlement": 0, "unlimited": false, "has_quota": false}
			},
			"quota_reset_date": "2027-01-01",
			"quota_reset_date_utc": "2027-01-01T00:00:00.000Z"
		}`)
		snap, err := parseCopilotUserJSON(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 2 {
			t.Fatalf("got %d limits, want 2: %+v", len(snap.Limits), snap.Limits)
		}
		if snap.Limits[0].Label != "Chat" || math.Abs(snap.Limits[0].Used-15.0) > 1e-6 || snap.Limits[0].ResetDescription != "Resets in 10d 12h" {
			t.Fatalf("unexpected Chat limit: %+v", snap.Limits[0])
		}
		if snap.Limits[1].Label != "Completions" || math.Abs(snap.Limits[1].Used-0.0) > 1e-6 {
			t.Fatalf("unexpected Completions limit: %+v", snap.Limits[1])
		}
	})

	t.Run("pro tier shows premium and skips unlimited chat/completions", func(t *testing.T) {
		raw := []byte(`{
			"quota_snapshots": {
				"premium_interactions": {"percent_remaining": 62.5, "quota_remaining": 187.5, "entitlement": 300, "unlimited": false},
				"chat": {"unlimited": true},
				"completions": {"unlimited": true}
			},
			"quota_reset_date": "2027-01-01"
		}`)
		snap, err := parseCopilotUserJSON(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 1 || snap.Limits[0].Label != "Premium" || math.Abs(snap.Limits[0].Used-37.5) > 1e-6 || snap.Limits[0].ResetDescription != "Resets in 10d 12h" {
			t.Fatalf("unexpected Pro limits: %+v", snap.Limits)
		}
	})

	t.Run("all unlimited plan", func(t *testing.T) {
		raw := []byte(`{
			"quota_snapshots": {
				"chat": {"unlimited": true},
				"completions": {"unlimited": true}
			}
		}`)
		snap, err := parseCopilotUserJSON(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 1 || snap.Limits[0].Label != "Copilot" || snap.Limits[0].ResetDescription != "Unlimited" {
			t.Fatalf("unexpected unlimited snapshot: %+v", snap.Limits)
		}
	})

	t.Run("empty and invalid JSON", func(t *testing.T) {
		if _, err := parseCopilotUserJSON([]byte(`{}`), now); err == nil {
			t.Fatal("expected error for empty snapshots")
		}
		if _, err := parseCopilotUserJSON([]byte(`not-json`), now); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})
}

func TestCopilotRefreshAndTokenDiscovery(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("env var priority and happy path", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer tok-primary" {
				t.Errorf("Authorization = %q, want Bearer tok-primary", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"quota_snapshots":{"chat":{"percent_remaining":90,"entitlement":200,"has_quota":true}},"quota_reset_date_utc":"2027-01-01T00:00:00Z"}`))
		}))
		defer srv.Close()

		c := &Copilot{
			httpClient: srv.Client(),
			userURL:    srv.URL,
			getenv: func(k string) string {
				switch k {
				case "AI_USAGE_TRAY_COPILOT_TOKEN":
					return "tok-primary"
				case "GH_TOKEN":
					return "tok-gh"
				case "GITHUB_TOKEN":
					return "tok-github"
				}
				return ""
			},
			now: func() time.Time { return now },
		}
		if c.ID() != "copilot" || c.Name() != "Copilot" {
			t.Fatalf("unexpected id/name: %s/%s", c.ID(), c.Name())
		}
		snap, err := c.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh failed: %v", err)
		}
		if len(snap.Limits) != 1 || math.Abs(snap.Limits[0].Used-10) > 1e-6 {
			t.Fatalf("unexpected limits: %+v", snap.Limits)
		}
	})

	t.Run("reads github-copilot apps.json", func(t *testing.T) {
		cfgDir := t.TempDir()
		cpDir := filepath.Join(cfgDir, "github-copilot")
		if err := os.MkdirAll(cpDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cpDir, "apps.json"), []byte(`{"github.com:1234":{"oauth_token":"tok-file"}}`), 0o600); err != nil {
			t.Fatalf("write apps.json: %v", err)
		}

		c := &Copilot{
			configDir: func() (string, error) { return cfgDir, nil },
			getenv:    func(string) string { return "" },
		}
		tok, err := c.resolveToken(context.Background())
		if err != nil || tok != "tok-file" {
			t.Fatalf("resolveToken = (%q, %v), want (tok-file, nil)", tok, err)
		}
	})

	t.Run("fallback to gh auth token", func(t *testing.T) {
		ghScript := writeFakeScript(t, "gh", `echo "tok-cli"`)
		c := &Copilot{
			configDir: func() (string, error) { return t.TempDir(), nil },
			findCLI:   func() (string, bool) { return ghScript, true },
			getenv:    func(string) string { return "" },
		}
		tok, err := c.resolveToken(context.Background())
		if err != nil || tok != "tok-cli" {
			t.Fatalf("resolveToken = (%q, %v), want (tok-cli, nil)", tok, err)
		}
	})

	t.Run("http 401 and missing token errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		c401 := &Copilot{
			httpClient: srv.Client(),
			userURL:    srv.URL,
			getenv:     func(k string) string { return "bad-tok" },
			now:        func() time.Time { return now },
		}
		if _, err := c401.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("expected HTTP 401 error, got: %v", err)
		}

		cMissing := &Copilot{
			configDir: func() (string, error) { return t.TempDir(), nil },
			findCLI:   func() (string, bool) { return "", false },
			getenv:    func(string) string { return "" },
			now:       func() time.Time { return now },
		}
		if _, err := cMissing.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "token not found") {
			t.Fatalf("expected missing token error, got: %v", err)
		}
	})
}

func TestNewCopilotAndEdgeCases(t *testing.T) {
	if c := NewCopilot(); c.ID() != "copilot" || c.Name() != "Copilot" {
		t.Fatalf("unexpected NewCopilot: %s/%s", c.ID(), c.Name())
	}

	dir := t.TempDir()
	// Fallback non-github.com host key and malformed file.
	fallbackFile := filepath.Join(dir, "hosts.json")
	_ = os.WriteFile(fallbackFile, []byte(`{"ghe.example.com":{"oauth_token":"tok-ghe"}}`), 0o600)
	if got := readCopilotTokenFile(fallbackFile); got != "tok-ghe" {
		t.Fatalf("readCopilotTokenFile fallback = %q, want tok-ghe", got)
	}
	badFile := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badFile, []byte(`{bad`), 0o600)
	if got := readCopilotTokenFile(badFile); got != "" {
		t.Fatalf("expected empty token for malformed file, got %q", got)
	}

	// percent_remaining == 0 with positive entitlement & remaining uses fallback ratio.
	raw := []byte(`{
		"quota_snapshots": {
			"chat": {"percent_remaining": 0, "entitlement": 200, "remaining": 50, "has_quota": true},
			"completions": {"percent_remaining": 0, "entitlement": 0, "quota_remaining": 0}
		}
	}`)
	snap, err := parseCopilotUserJSON(raw, time.Now())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(snap.Limits) != 1 || math.Abs(snap.Limits[0].Used-75.0) > 1e-6 {
		t.Fatalf("expected Chat=75%% (skipping unmetered completions), got %+v", snap.Limits)
	}
}
