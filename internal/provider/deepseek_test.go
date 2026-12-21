package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeepSeekRefreshAndBalanceParsing(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer ds-test-key" {
			t.Errorf("Authorization = %q, want Bearer ds-test-key", got)
		}
		_, _ = w.Write([]byte(`{
			"is_available": true,
			"balance_infos": [
				{"currency": "CNY", "total_balance": "50.00", "granted_balance": "0.00", "topped_up_balance": "50.00"},
				{"currency": "USD", "total_balance": "110.00", "granted_balance": "10.00", "topped_up_balance": "100.00"}
			]
		}`))
	}))
	defer srv.Close()

	p := &DeepSeek{
		httpClient: srv.Client(),
		balanceURL: srv.URL + "/user/balance",
		getenv: func(k string) string {
			if k == "DEEPSEEK_API_KEY" {
				return "ds-test-key"
			}
			return ""
		},
		now: func() time.Time { return now },
	}

	snap, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if len(snap.Limits) != 2 {
		t.Fatalf("got %d limits, want 2", len(snap.Limits))
	}
	// USD must sort before CNY.
	if snap.Limits[0].Label != "Balance (USD)" || snap.Limits[0].Percent() != 0 {
		t.Fatalf("unexpected USD limit: %+v", snap.Limits[0])
	}
	if snap.Limits[0].ResetDescription != "$110.00 left ($100.00 top-up · $10.00 grant)" {
		t.Fatalf("unexpected USD detail: %q", snap.Limits[0].ResetDescription)
	}
	if snap.Limits[1].Label != "Balance (CNY)" || snap.Limits[1].ResetDescription != "¥50.00 left" {
		t.Fatalf("unexpected CNY limit: %+v", snap.Limits[1])
	}
}

func TestDeepSeekKeyFileAndBudget(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	keyFile := filepath.Join(t.TempDir(), "deepseek.key")
	if err := os.WriteFile(keyFile, []byte("file-ds-key\nignored\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer file-ds-key" {
			t.Errorf("unexpected auth: %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{
			"is_available": true,
			"balance_infos": [{"currency": "USD", "total_balance": "25.00", "granted_balance": "0", "topped_up_balance": "25.00"}]
		}`))
	}))
	defer srv.Close()

	p := &DeepSeek{
		httpClient:  srv.Client(),
		balanceURL:  srv.URL,
		keyFilePath: func() string { return keyFile },
		getenv: func(k string) string {
			if k == "AI_USAGE_TRAY_DEEPSEEK_BUDGET" {
				return "100"
			}
			return ""
		},
		now: func() time.Time { return now },
	}

	snap, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if len(snap.Limits) != 1 || snap.Limits[0].Label != "Balance" {
		t.Fatalf("unexpected limits: %+v", snap.Limits)
	}
	if snap.Limits[0].Percent() != 75 || snap.Limits[0].Unit != "USD" {
		t.Fatalf("expected 75%% of $100 budget used, got %+v", snap.Limits[0])
	}
}

func TestDeepSeekEdgeCasesAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	// Missing key.
	pMissing := &DeepSeek{getenv: func(string) string { return "" }}
	if _, err := pMissing.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("expected missing key error, got %v", err)
	}

	// Depleted empty balance_infos.
	snap, err := parseDeepSeekBalance([]byte(`{"is_available": false, "balance_infos": []}`), 0, now)
	if err != nil || len(snap.Limits) != 1 || snap.Limits[0].Percent() != 100 {
		t.Fatalf("expected depleted balance limit, got snap=%+v err=%v", snap, err)
	}

	// Available empty balance_infos.
	if _, err := parseDeepSeekBalance([]byte(`{"is_available": true, "balance_infos": []}`), 0, now); err == nil {
		t.Fatalf("expected error for empty balance_infos when available")
	}

	// Unavailable with EUR balance & budget clamp.
	snap2, err := parseDeepSeekBalance([]byte(`{"is_available": false, "balance_infos": [{"currency": "EUR", "total_balance": "0.00"}]}`), 0, now)
	if err != nil || !strings.Contains(snap2.Limits[0].ResetDescription, "EUR 0.00 left (unavailable)") || snap2.Limits[0].Percent() != 100 {
		t.Fatalf("unexpected unavailable EUR snapshot: %+v err=%v", snap2, err)
	}

	// Malformed JSON and invalid numeric string.
	if _, err := parseDeepSeekBalance([]byte(`{bad`), 0, now); err == nil {
		t.Fatalf("expected JSON parse error")
	}
	if _, err := parseDeepSeekBalance([]byte(`{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"abc"}]}`), 0, now); err == nil {
		t.Fatalf("expected numeric parse error")
	}

	// HTTP 401, 402, 500.
	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusUnauthorized, "rejected"},
		{http.StatusPaymentRequired, "insufficient balance"},
		{http.StatusInternalServerError, "HTTP 500"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
		}))
		p := &DeepSeek{
			httpClient: srv.Client(),
			balanceURL: srv.URL,
			getenv:     func(string) string { return "k" },
			now:        func() time.Time { return now },
		}
		_, err := p.Refresh(context.Background())
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("status %d: got err=%v, want substring %q", tc.code, err, tc.want)
		}
	}
}
