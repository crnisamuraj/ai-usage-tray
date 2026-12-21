package provider

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func makeTestJWT(payloadJSON string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
	return header + "." + payload + ".sig"
}

func TestNormalizeCursorSessionToken(t *testing.T) {
	jwt := makeTestJWT(`{"sub":"auth0|user_12345"}`)

	cases := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{
			name:  "already encoded",
			input: "user_1%3A%3Atoken123",
			want:  "user_1%3A%3Atoken123",
		},
		{
			name:  "double colon with cookie prefix",
			input: "WorkosCursorSessionToken=user_1::token123",
			want:  "user_1%3A%3Atoken123",
		},
		{
			name:  "raw JWT with provider prefix in sub",
			input: jwt,
			want:  "user_12345%3A%3A" + jwt,
		},
		{
			name:  "raw JWT with plain sub",
			input: makeTestJWT(`{"sub":"plain_user"}`),
			want:  "plain_user%3A%3A" + makeTestJWT(`{"sub":"plain_user"}`),
		},
		{
			name:    "empty after stripping prefix",
			input:   "WorkosCursorSessionToken=   ",
			wantErr: true,
		},
		{
			name:    "invalid token format",
			input:   "not-a-jwt-or-cookie",
			wantErr: true,
		},
		{
			name:    "JWT missing sub",
			input:   makeTestJWT(`{"iss":"cursor"}`),
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeCursorSessionToken(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCursorRefreshWithSQLiteFallback(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	dbFile := filepath.Join(t.TempDir(), "state.vscdb")
	if err := os.WriteFile(dbFile, []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write fake db: %v", err)
	}
	jwt := makeTestJWT(`{"sub":"github|98765"}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantCookie := "WorkosCursorSessionToken=98765%3A%3A" + jwt
		if got := r.Header.Get("Cookie"); got != wantCookie {
			t.Errorf("Cookie = %q, want %q", got, wantCookie)
		}
		if r.Header.Get("Origin") != "https://cursor.com" {
			t.Errorf("unexpected Origin: %q", r.Header.Get("Origin"))
		}
		_, _ = w.Write([]byte(`{
			"billingCycleEnd": "2026-12-23T14:30:00Z",
			"individualUsage": {
				"plan": {
					"used": 6.2,
					"limit": 20,
					"totalPercentUsed": 31.0,
					"apiPercentUsed": 12.5
				},
				"onDemand": {
					"enabled": true,
					"used": 4,
					"limit": 10
				}
			}
		}`))
	}))
	defer srv.Close()

	p := &Cursor{
		httpClient:  srv.Client(),
		usageURL:    srv.URL,
		stateDBPath: func() string { return dbFile },
		readSQLiteFn: func(ctx context.Context, dbPath string) (string, error) {
			if dbPath != dbFile {
				t.Errorf("readSQLiteFn path = %q, want %q", dbPath, dbFile)
			}
			return jwt, nil
		},
		getenv: func(string) string { return "" },
		now:    func() time.Time { return now },
	}

	snap, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if len(snap.Limits) != 2 {
		t.Fatalf("got %d limits, want 2: %+v", len(snap.Limits), snap.Limits)
	}
	if snap.Limits[0].Label != "Plan" || snap.Limits[0].Percent() != 31 || snap.Limits[0].ResetDescription != "Resets in 2d 2h" {
		t.Fatalf("unexpected Plan limit: %+v", snap.Limits[0])
	}
	if snap.Limits[1].Label != "On-Demand" || snap.Limits[1].Percent() != 40 {
		t.Fatalf("unexpected On-Demand limit: %+v", snap.Limits[1])
	}
}

func TestParseCursorUsageVariants(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	// planUsage fallback with epoch-ms string billingCycleEnd and API pool secondary bucket.
	endMs := now.Add(5*time.Hour + 10*time.Minute).UnixMilli()
	body := `{
		"billingCycleEnd": "` + formatInt64(endMs) + `",
		"planUsage": {
			"totalSpend": 5,
			"limit": 20,
			"apiPercentUsed": 42.5
		}
	}`
	snap, err := parseCursorUsage([]byte(body), now)
	if err != nil {
		t.Fatalf("parseCursorUsage(planUsage) failed: %v", err)
	}
	if len(snap.Limits) != 2 {
		t.Fatalf("got %d limits, want 2: %+v", len(snap.Limits), snap.Limits)
	}
	if snap.Limits[0].Label != "Plan" || snap.Limits[0].Percent() != 25 || snap.Limits[0].ResetDescription != "Resets in 5h 10m" {
		t.Fatalf("unexpected Plan limit: %+v", snap.Limits[0])
	}
	if snap.Limits[1].Label != "API Pool" || snap.Limits[1].Percent() != 42.5 {
		t.Fatalf("unexpected API Pool limit: %+v", snap.Limits[1])
	}

	// Unlimited account with no numeric limits.
	unlim, err := parseCursorUsage([]byte(`{"isUnlimited": true}`), now)
	if err != nil || len(unlim.Limits) != 1 || unlim.Limits[0].ResetDescription != "Unlimited" {
		t.Fatalf("unexpected unlimited snapshot: %+v err=%v", unlim, err)
	}

	// Empty quota data.
	if _, err := parseCursorUsage([]byte(`{"isUnlimited": false}`), now); err == nil {
		t.Fatalf("expected error for empty quota data")
	}

	// Malformed JSON.
	if _, err := parseCursorUsage([]byte(`{bad`), now); err == nil {
		t.Fatalf("expected JSON parse error")
	}

	// HTTP 401 and 500 and missing token.
	pMissing := &Cursor{getenv: func(string) string { return "" }}
	if _, err := pMissing.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("expected missing token error, got %v", err)
	}

	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusUnauthorized, "rejected"},
		{http.StatusBadGateway, "HTTP 502"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
		}))
		p := &Cursor{
			httpClient: srv.Client(),
			usageURL:   srv.URL,
			getenv: func(k string) string {
				if k == "CURSOR_SESSION_TOKEN" {
					return "u::t"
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

func formatInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}
