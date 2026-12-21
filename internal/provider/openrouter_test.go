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

func TestParseOpenRouterUsage(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("monthly key limit and credits", func(t *testing.T) {
		keyJSON := []byte(`{"data":{"limit":100,"limit_remaining":74.5,"limit_reset":"monthly","usage_monthly":25.5}}`)
		creditsJSON := []byte(`{"data":{"total_credits":50,"total_usage":12.5}}`)

		snap, err := parseOpenRouterUsage(keyJSON, creditsJSON, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 2 {
			t.Fatalf("got %d limits, want 2: %+v", len(snap.Limits), snap.Limits)
		}
		if snap.Limits[0].Label != "Key (Monthly)" || math.Abs(snap.Limits[0].Percent()-25.5) > 1e-6 || snap.Limits[0].ResetDescription != "Resets in 10d 12h" {
			t.Fatalf("unexpected monthly limit: %+v", snap.Limits[0])
		}
		if snap.Limits[1].Label != "Credits" || math.Abs(snap.Limits[1].Percent()-25.0) > 1e-6 || snap.Limits[1].ResetDescription != "$12.50 / $50.00" {
			t.Fatalf("unexpected credits limit: %+v", snap.Limits[1])
		}
	})

	t.Run("daily and weekly rollover", func(t *testing.T) {
		dailyJSON := []byte(`{"data":{"limit":10,"usage_daily":2.5,"limit_reset":"daily"}}`)
		snapDaily, err := parseOpenRouterUsage(dailyJSON, nil, now)
		if err != nil {
			t.Fatalf("daily error: %v", err)
		}
		if snapDaily.Limits[0].Label != "Key (Daily)" || snapDaily.Limits[0].ResetDescription != "Resets in 12h 0m" {
			t.Fatalf("unexpected daily limit: %+v", snapDaily.Limits[0])
		}

		// Sunday 2026-12-20 12:00 UTC -> next Monday is 2026-12-21 00:00 UTC (12h)
		sun := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		weeklyJSON := []byte(`{"data":{"limit":20,"usage_weekly":5,"limit_reset":"weekly"}}`)
		snapWeekly, err := parseOpenRouterUsage(weeklyJSON, nil, sun)
		if err != nil {
			t.Fatalf("weekly error: %v", err)
		}
		if snapWeekly.Limits[0].Label != "Key (Weekly)" || snapWeekly.Limits[0].ResetDescription != "Resets in 12h 0m" {
			t.Fatalf("unexpected weekly limit: %+v", snapWeekly.Limits[0])
		}
	})

	t.Run("lifetime cap and uncapped spend fallback", func(t *testing.T) {
		capJSON := []byte(`{"data":{"limit":40,"limit_remaining":30,"limit_reset":null}}`)
		snapCap, err := parseOpenRouterUsage(capJSON, nil, now)
		if err != nil {
			t.Fatalf("cap error: %v", err)
		}
		if snapCap.Limits[0].Label != "Key Limit" || snapCap.Limits[0].ResetDescription != "$10.00 / $40.00" {
			t.Fatalf("unexpected lifetime cap: %+v", snapCap.Limits[0])
		}

		uncappedJSON := []byte(`{"data":{"limit":null,"usage_daily":1.25,"usage_monthly":14.5}}`)
		snapUncapped, err := parseOpenRouterUsage(uncappedJSON, nil, now)
		if err != nil {
			t.Fatalf("uncapped error: %v", err)
		}
		if len(snapUncapped.Limits) != 1 || snapUncapped.Limits[0].Label != "Spend" || snapUncapped.Limits[0].ResetDescription != "$1.25 today · $14.50 month" {
			t.Fatalf("unexpected uncapped fallback: %+v", snapUncapped.Limits[0])
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		if _, err := parseOpenRouterUsage([]byte(`not-json`), nil, now); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})
}

func TestOpenRouterRefreshAndKeyDiscovery(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("happy path with both endpoints", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer sk-or-test" {
				t.Errorf("Authorization = %q, want Bearer sk-or-test", got)
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/key":
				_, _ = w.Write([]byte(`{"data":{"limit":100,"limit_remaining":80,"limit_reset":"monthly"}}`))
			case "/credits":
				_, _ = w.Write([]byte(`{"data":{"total_credits":25,"total_usage":5}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		o := &OpenRouter{
			httpClient: srv.Client(),
			keyURL:     srv.URL + "/key",
			creditsURL: srv.URL + "/credits",
			getenv: func(k string) string {
				if k == "OPENROUTER_API_KEY" {
					return "sk-or-test"
				}
				return ""
			},
			now: func() time.Time { return now },
		}
		if o.ID() != "openrouter" || o.Name() != "OpenRouter" {
			t.Fatalf("unexpected id/name: %s/%s", o.ID(), o.Name())
		}
		snap, err := o.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh failed: %v", err)
		}
		if len(snap.Limits) != 2 {
			t.Fatalf("got %d limits, want 2: %+v", len(snap.Limits), snap.Limits)
		}
	})

	t.Run("credits 403 is non-fatal", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/credits" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`{"data":{"limit":50,"limit_remaining":25,"limit_reset":"monthly"}}`))
		}))
		defer srv.Close()

		o := &OpenRouter{
			httpClient: srv.Client(),
			keyURL:     srv.URL + "/key",
			creditsURL: srv.URL + "/credits",
			getenv:     func(string) string { return "sk-or-std" },
			now:        func() time.Time { return now },
		}
		snap, err := o.Refresh(context.Background())
		if err != nil {
			t.Fatalf("expected non-fatal credits 403, got: %v", err)
		}
		if len(snap.Limits) != 1 || snap.Limits[0].Label != "Key (Monthly)" {
			t.Fatalf("unexpected limits: %+v", snap.Limits)
		}
	})

	t.Run("key 401 rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		o := &OpenRouter{
			httpClient: srv.Client(),
			keyURL:     srv.URL + "/key",
			creditsURL: srv.URL + "/credits",
			getenv:     func(string) string { return "bad-key" },
			now:        func() time.Time { return now },
		}
		if _, err := o.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("expected HTTP 401 error, got: %v", err)
		}
	})

	t.Run("reads key file and errors when missing", func(t *testing.T) {
		keyFile := filepath.Join(t.TempDir(), "openrouter.key")
		if err := os.WriteFile(keyFile, []byte("sk-from-file\n# comment\n"), 0o600); err != nil {
			t.Fatalf("write key file: %v", err)
		}
		o := &OpenRouter{
			keyFilePath: func() string { return keyFile },
			getenv:      func(string) string { return "" },
		}
		key, err := o.resolveAPIKey()
		if err != nil || key != "sk-from-file" {
			t.Fatalf("resolveAPIKey = (%q, %v), want (sk-from-file, nil)", key, err)
		}

		oMissing := &OpenRouter{
			keyFilePath: func() string { return filepath.Join(t.TempDir(), "absent.key") },
			getenv:      func(string) string { return "" },
		}
		if _, err := oMissing.resolveAPIKey(); err == nil || !strings.Contains(err.Error(), "not set") {
			t.Fatalf("expected not set error, got: %v", err)
		}
	})
}

func TestNewOpenRouterAndEdgeCases(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	o := NewOpenRouter()
	if o.ID() != "openrouter" || o.Name() != "OpenRouter" {
		t.Fatalf("unexpected NewOpenRouter: %s/%s", o.ID(), o.Name())
	}
	wantKeyFile := filepath.Join(xdg, "ai-usage-tray", "openrouter.key")
	if got := o.keyFilePath(); got != wantKeyFile {
		t.Fatalf("keyFilePath = %q, want %q", got, wantKeyFile)
	}

	// Clamping >limit and <0 for both key and credits.
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snap, err := parseOpenRouterUsage(
		[]byte(`{"data":{"limit":10,"usage_monthly":25,"limit_reset":"monthly"}}`),
		[]byte(`{"data":{"total_credits":5,"total_usage":99}}`),
		now,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.Limits[0].Used != 10 || snap.Limits[1].Used != 5 {
		t.Fatalf("expected clamped used values (10, 5), got %+v", snap.Limits)
	}

	snapZero, err := parseOpenRouterUsage(
		[]byte(`{"data":{"limit":10,"limit_remaining":15,"limit_reset":"daily"}}`),
		[]byte(`{"data":{"total_credits":5,"total_usage":-2}}`),
		now,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snapZero.Limits[0].Used != 0 || snapZero.Limits[1].Used != 0 {
		t.Fatalf("expected clamped 0 values, got %+v", snapZero.Limits)
	}

	// HTTP 500 error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	o500 := &OpenRouter{
		httpClient: srv.Client(),
		keyURL:     srv.URL + "/key",
		creditsURL: srv.URL + "/credits",
		getenv:     func(string) string { return "sk-or-test" },
		now:        func() time.Time { return now },
	}
	if _, err := o500.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected HTTP 500 error, got: %v", err)
	}
}
