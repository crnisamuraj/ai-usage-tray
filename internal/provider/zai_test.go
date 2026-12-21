package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestZaiRefreshBaseURLOverrideAndSorting(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset5h := now.Add(2*time.Hour + 15*time.Minute).UnixMilli()
	resetWeek := now.Add(3*24*time.Hour + 4*time.Hour).UnixMilli()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/monitor/usage/quota/limit" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer zai-key" {
			t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
		}
		_, _ = fmt.Fprintf(w, `{
			"code": 200,
			"msg": "ok",
			"success": true,
			"data": {
				"limits": [
					{"type": "TIME_LIMIT", "unit": 5, "number": 1, "usage": 100, "currentValue": 10, "resetTime": %d},
					{"type": "TOKENS_LIMIT", "unit": 6, "number": 1, "percentage": 42, "nextResetTime": %d},
					{"type": "TOKENS_LIMIT", "unit": 3, "number": 5, "percentage": 18, "nextResetTime": %d}
				]
			}
		}`, resetWeek, resetWeek, reset5h)
	}))
	defer srv.Close()

	p := &Zai{
		httpClient: srv.Client(),
		baseURL:    "https://should-be-overridden.example",
		getenv: func(k string) string {
			switch k {
			case "ZHIPU_API_KEY":
				return "zai-key"
			case "AI_USAGE_TRAY_ZAI_BASE_URL":
				return srv.URL + "/"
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
	if len(snap.Limits) != 3 {
		t.Fatalf("got %d limits, want 3", len(snap.Limits))
	}
	if snap.Limits[0].Label != "5h Tokens" || snap.Limits[0].Percent() != 18 || snap.Limits[0].ResetDescription != "Resets in 2h 15m" {
		t.Fatalf("unexpected first limit: %+v", snap.Limits[0])
	}
	if snap.Limits[1].Label != "Weekly Tokens" || snap.Limits[1].Percent() != 42 {
		t.Fatalf("unexpected second limit: %+v", snap.Limits[1])
	}
	if snap.Limits[2].Label != "Monthly Tools" || snap.Limits[2].Percent() != 10 {
		t.Fatalf("unexpected third limit (computed from currentValue/usage): %+v", snap.Limits[2])
	}
}

func TestZaiErrorsAndLabels(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	pMissing := &Zai{getenv: func(string) string { return "" }}
	if _, err := pMissing.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("expected missing key error, got %v", err)
	}

	// API-level error code.
	if _, err := parseZaiQuota([]byte(`{"code": 1001, "msg": "bad token", "success": false}`), now); err == nil || !strings.Contains(err.Error(), "code 1001") {
		t.Fatalf("expected API error code, got %v", err)
	}

	// Empty limits.
	if _, err := parseZaiQuota([]byte(`{"code": 200, "data": {"limits": []}}`), now); err == nil {
		t.Fatalf("expected empty limits error")
	}

	// Unusable limits (no percentage and usage == 0).
	if _, err := parseZaiQuota([]byte(`{"code": 200, "data": {"limits": [{"type": "TOKENS_LIMIT", "unit": 3}]}}`), now); err == nil {
		t.Fatalf("expected no usable limits error")
	}

	// Label helpers.
	if got := zaiLimitLabel(zaiLimitEntry{Type: "TOKENS_LIMIT", Unit: 3, Number: 0}); got != "5h Tokens" {
		t.Fatalf("got %q, want 5h Tokens", got)
	}
	if got := zaiLimitLabel(zaiLimitEntry{Type: "TOKENS_LIMIT", Unit: 6, Number: 2}); got != "2w Tokens" {
		t.Fatalf("got %q, want 2w Tokens", got)
	}
	if got := zaiLimitLabel(zaiLimitEntry{Type: "TOKENS_LIMIT", Unit: 5, Number: 1}); got != "Monthly Tokens" {
		t.Fatalf("got %q, want Monthly Tokens", got)
	}
	if got := zaiLimitLabel(zaiLimitEntry{Type: "TOKENS_LIMIT", Unit: 99}); got != "Tokens" {
		t.Fatalf("got %q, want Tokens", got)
	}
	if got := zaiLimitLabel(zaiLimitEntry{Type: "TIME_LIMIT", Unit: 1}); got != "Tool Quota" {
		t.Fatalf("got %q, want Tool Quota", got)
	}
	if got := zaiLimitLabel(zaiLimitEntry{Type: "OTHER"}); got != "Quota" {
		t.Fatalf("got %q, want Quota", got)
	}

	// HTTP 401 and 500.
	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusUnauthorized, "rejected"},
		{http.StatusInternalServerError, "HTTP 500"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
		}))
		p := &Zai{
			httpClient: srv.Client(),
			baseURL:    srv.URL,
			getenv: func(k string) string {
				if k == "ZAI_API_KEY" {
					return "k"
				}
				return ""
			},
			now: func() time.Time { return now },
		}
		_, err := p.Refresh(context.Background())
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("status %d: got err=%v, want %q", tc.code, err, tc.want)
		}
	}
}
