package provider

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOpenAIAPIPaginationAndBudget(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 30, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix()
	todayStart := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Unix()
	tomorrowStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC).Unix()
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer sk-admin-test" {
			t.Errorf("Authorization = %q, want Bearer sk-admin-test", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("start_time") != formatInt64(monthStart) {
			t.Errorf("start_time = %q, want %d", r.URL.Query().Get("start_time"), monthStart)
		}
		if r.URL.Query().Get("end_time") != formatInt64(tomorrowStart) {
			t.Errorf("end_time = %q, want %d", r.URL.Query().Get("end_time"), tomorrowStart)
		}
		if r.URL.Query().Get("page") == "" {
			_, _ = fmt.Fprintf(w, `{
				"data": [{
					"start_time": %d,
					"results": [{"amount": {"value": 10.25, "currency": "usd"}}]
				}],
				"has_more": true,
				"next_page": "p2"
			}`, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).Unix())
			return
		}
		if r.URL.Query().Get("page") != "p2" {
			t.Errorf("unexpected page cursor: %q", r.URL.Query().Get("page"))
		}
		_, _ = fmt.Fprintf(w, `{
			"data": [{
				"start_time": %d,
				"results": [{"amount": {"value": "2.75", "currency": "usd"}}, {"amount": {"value": 2.0, "currency": "usd"}}]
			}],
			"has_more": false,
			"next_page": null
		}`, todayStart)
	}))
	defer srv.Close()

	p := &OpenAIAPI{
		httpClient: srv.Client(),
		costsURL:   srv.URL,
		getenv: func(k string) string {
			switch k {
			case "OPENAI_ADMIN_KEY":
				return "sk-admin-test"
			case "AI_USAGE_TRAY_OPENAI_BUDGET_USD":
				return "50"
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
	lim := snap.Limits[0]
	if math.Abs(lim.Used-15.0) > 1e-6 || lim.Total != 50.0 || lim.Unit != "USD" {
		t.Fatalf("unexpected limit: %+v", lim)
	}
	if lim.ResetDescription != "$15.00 / $50.00 · $4.75 today" {
		t.Fatalf("unexpected description: %q", lim.ResetDescription)
	}
}

func TestOpenAIAPIWithoutBudgetAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 30, 0, 0, time.UTC)

	pMissing := &OpenAIAPI{getenv: func(string) string { return "" }}
	if _, err := pMissing.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("expected missing key error, got %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{
			"data": [{"start_time": %d, "results": [{"amount": {"value": 3.25}}]}],
			"has_more": false
		}`, time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Unix())
	}))
	defer srv.Close()

	p := &OpenAIAPI{
		httpClient: srv.Client(),
		costsURL:   srv.URL,
		getenv: func(k string) string {
			if k == "AI_USAGE_TRAY_OPENAI_ADMIN_KEY" {
				return "sk-admin-x"
			}
			return ""
		},
		now: func() time.Time { return now },
	}
	snap, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if snap.Limits[0].Percent() != 0 || snap.Limits[0].ResetDescription != "$3.25 month · $3.25 today" {
		t.Fatalf("unexpected no-budget limit: %+v", snap.Limits[0])
	}

	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusUnauthorized, "Organization Admin key"},
		{http.StatusForbidden, "Organization Admin key"},
		{http.StatusInternalServerError, "HTTP 500"},
	} {
		errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
		}))
		ep := &OpenAIAPI{
			httpClient: errSrv.Client(),
			costsURL:   errSrv.URL,
			getenv:     func(string) string { return "k" },
			now:        func() time.Time { return now },
		}
		_, err := ep.Refresh(context.Background())
		errSrv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("status %d: got err=%v, want %q", tc.code, err, tc.want)
		}
	}

	if _, _, _, _, err := parseOpenAICostsPage([]byte(`{bad`), "2026-12-21"); err == nil {
		t.Fatalf("expected JSON error")
	}
}
