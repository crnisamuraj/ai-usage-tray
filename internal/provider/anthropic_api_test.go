package provider

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAnthropicAPIPaginationCentsToUSDAndBudget(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 30, 0, 0, time.UTC)
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("x-api-key") != "sk-ant-admin-test" {
			t.Errorf("x-api-key = %q, want sk-ant-admin-test", r.Header.Get("x-api-key"))
		}
		if r.Header.Get("anthropic-version") != anthropicAPIVersion {
			t.Errorf("anthropic-version = %q, want %s", r.Header.Get("anthropic-version"), anthropicAPIVersion)
		}
		if r.URL.Query().Get("bucket_width") != "1d" {
			t.Errorf("bucket_width = %q, want 1d", r.URL.Query().Get("bucket_width"))
		}
		if r.URL.Query().Get("starting_at") != "2026-12-01T00:00:00Z" {
			t.Errorf("starting_at = %q", r.URL.Query().Get("starting_at"))
		}
		if r.URL.Query().Get("ending_at") != "2026-12-22T00:00:00Z" {
			t.Errorf("ending_at = %q", r.URL.Query().Get("ending_at"))
		}

		if r.URL.Query().Get("page") == "" {
			// 1250 cents = $12.50
			_, _ = w.Write([]byte(`{
				"data": [{
					"starting_at": "2026-12-05T00:00:00Z",
					"results": [{"amount": "1250.000000"}]
				}],
				"has_more": true,
				"next_page": "cursor-2"
			}`))
			return
		}
		if r.URL.Query().Get("page") != "cursor-2" {
			t.Errorf("unexpected page cursor: %q", r.URL.Query().Get("page"))
		}
		// 250 + 100 cents = $3.50 today -> total month = $16.00
		_, _ = w.Write([]byte(`{
			"data": [{
				"starting_at": "2026-12-21T00:00:00Z",
				"results": [{"amount": "250.00"}, {"amount": 100}]
			}],
			"has_more": false,
			"next_page": null
		}`))
	}))
	defer srv.Close()

	p := &AnthropicAPI{
		httpClient: srv.Client(),
		reportURL:  srv.URL,
		getenv: func(k string) string {
			switch k {
			case "ANTHROPIC_ADMIN_KEY":
				return "sk-ant-admin-test"
			case "AI_USAGE_TRAY_ANTHROPIC_BUDGET_USD":
				return "40"
			default:
				return ""
			}
		},
		now: func() time.Time { return now },
	}

	snap, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 paginated calls, got %d", calls)
	}
	if len(snap.Limits) != 1 {
		t.Fatalf("got %d limits, want 1", len(snap.Limits))
	}
	lim := snap.Limits[0]
	if math.Abs(lim.Used-16.0) > 1e-6 || lim.Total != 40.0 || lim.Unit != "USD" {
		t.Fatalf("unexpected limit: %+v", lim)
	}
	if lim.ResetDescription != "$16.00 / $40.00 · $3.50 today" {
		t.Fatalf("unexpected description: %q", lim.ResetDescription)
	}
}

func TestAnthropicAPIWithoutBudgetAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 30, 0, 0, time.UTC)

	pMissing := &AnthropicAPI{getenv: func(string) string { return "" }}
	if _, err := pMissing.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("expected missing key error, got %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"data": [{"starting_at": "2026-12-21T00:00:00Z", "results": [{"amount": "41280.000000"}]}],
			"has_more": false
		}`))
	}))
	defer srv.Close()

	p := &AnthropicAPI{
		httpClient: srv.Client(),
		reportURL:  srv.URL,
		getenv: func(k string) string {
			if k == "AI_USAGE_TRAY_ANTHROPIC_ADMIN_KEY" {
				return "sk-ant-admin-x"
			}
			return ""
		},
		now: func() time.Time { return now },
	}
	snap, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if snap.Limits[0].Percent() != 0 || snap.Limits[0].ResetDescription != "$412.80 month · $412.80 today" {
		t.Fatalf("unexpected no-budget limit: %+v", snap.Limits[0])
	}

	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusUnauthorized, "sk-ant-admin"},
		{http.StatusForbidden, "sk-ant-admin"},
		{http.StatusInternalServerError, "HTTP 500"},
	} {
		errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
		}))
		ep := &AnthropicAPI{
			httpClient: errSrv.Client(),
			reportURL:  errSrv.URL,
			getenv:     func(string) string { return "k" },
			now:        func() time.Time { return now },
		}
		_, err := ep.Refresh(context.Background())
		errSrv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("status %d: got err=%v, want %q", tc.code, err, tc.want)
		}
	}

	if _, _, _, _, err := parseAnthropicCostReportPage([]byte(`{bad`), "2026-12-21"); err == nil {
		t.Fatalf("expected JSON error")
	}
}
