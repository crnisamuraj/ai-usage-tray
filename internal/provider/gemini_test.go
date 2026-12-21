package provider

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseLoadCodeAssist(t *testing.T) {
	t.Run("string project id", func(t *testing.T) {
		pid, unsup := parseLoadCodeAssist([]byte(`{"cloudaicompanionProject":"proj-123"}`))
		if pid != "proj-123" || unsup {
			t.Fatalf("got (%q, %v), want (proj-123, false)", pid, unsup)
		}
	})

	t.Run("object project id and unsupported tier", func(t *testing.T) {
		pid, unsup := parseLoadCodeAssist([]byte(`{
			"cloudaicompanionProject":{"id":"proj-obj"},
			"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_CLIENT"}]
		}`))
		if pid != "proj-obj" || !unsup {
			t.Fatalf("got (%q, %v), want (proj-obj, true)", pid, unsup)
		}
	})
}

func TestParseGeminiQuota(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("pro and flash keep worst per group", func(t *testing.T) {
		raw := []byte(`{
			"buckets": [
				{"modelId": "gemini-2.5-pro", "remainingFraction": 0.80, "resetTime": "2026-12-21T15:00:00Z"},
				{"modelId": "gemini-3-pro", "remainingFraction": 0.60, "resetTime": "2026-12-21T16:00:00Z"},
				{"modelId": "gemini-2.5-flash", "remainingFraction": 0.90, "resetTime": "2026-12-21T14:00:00Z"}
			]
		}`)
		snap, err := parseGeminiQuota(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 2 {
			t.Fatalf("got %d limits, want 2", len(snap.Limits))
		}
		if snap.Limits[0].Label != "Pro" || math.Abs(snap.Limits[0].Used-40.0) > 1e-6 || snap.Limits[0].ResetDescription != "Resets in 4h 0m" {
			t.Fatalf("unexpected Pro limit: %+v", snap.Limits[0])
		}
		if snap.Limits[1].Label != "Flash" || math.Abs(snap.Limits[1].Used-10.0) > 1e-6 || snap.Limits[1].ResetDescription != "Resets in 2h 0m" {
			t.Fatalf("unexpected Flash limit: %+v", snap.Limits[1])
		}
	})

	t.Run("fallback sorted model ids", func(t *testing.T) {
		raw := []byte(`{
			"buckets": [
				{"modelId": "model-z", "remainingFraction": 0.5},
				{"modelId": "model-a", "remainingFraction": 0.25}
			]
		}`)
		snap, err := parseGeminiQuota(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 2 || snap.Limits[0].Label != "model-a" || snap.Limits[1].Label != "model-z" {
			t.Fatalf("unexpected fallback limits: %+v", snap.Limits)
		}
	})
}

func TestGeminiRefreshUnsupportedClient403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loadCodeAssist":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":{"id":"p1"},"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_CLIENT"}]}`))
		case "/retrieveUserQuota":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["project"] != "p1" {
				t.Errorf("expected project=p1, got %v", body["project"])
			}
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	credsFile := filepath.Join(t.TempDir(), "oauth_creds.json")
	futureMs := time.Now().Add(time.Hour).UnixMilli()
	if err := os.WriteFile(credsFile, []byte(`{"access_token":"tok","expiry_date":`+jsonNum(futureMs)+`}`), 0o600); err != nil {
		t.Fatalf("write creds: %v", err)
	}

	g := &Gemini{
		httpClient:        srv.Client(),
		credsPath:         credsFile,
		loadCodeAssistURL: srv.URL + "/loadCodeAssist",
		quotaURL:          srv.URL + "/retrieveUserQuota",
		tokenURL:          srv.URL + "/token",
		getenv:            func(string) string { return "" },
		now:               time.Now,
	}

	_, err := g.Refresh(context.Background())
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "antigravity") {
		t.Fatalf("expected Antigravity guidance error on 403+UNSUPPORTED_CLIENT, got: %v", err)
	}
}

func TestGeminiRefreshExpiredWithoutEnvVars(t *testing.T) {
	credsFile := filepath.Join(t.TempDir(), "oauth_creds.json")
	pastMs := time.Now().Add(-time.Hour).UnixMilli()
	if err := os.WriteFile(credsFile, []byte(`{"access_token":"tok","refresh_token":"rt","expiry_date":`+jsonNum(pastMs)+`}`), 0o600); err != nil {
		t.Fatalf("write creds: %v", err)
	}

	g := &Gemini{
		httpClient: http.DefaultClient,
		credsPath:  credsFile,
		getenv:     func(string) string { return "" },
		now:        time.Now,
	}
	_, err := g.Refresh(context.Background())
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "expired") {
		t.Fatalf("expected expired token error without env vars, got: %v", err)
	}
}

func jsonNum(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
