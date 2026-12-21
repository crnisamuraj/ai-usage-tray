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
	if len(err.Error()) > 72 {
		t.Fatalf("403 error message exceeds 72 chars (%d): %q", len(err.Error()), err.Error())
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
	if len(err.Error()) > 72 {
		t.Fatalf("expired error message exceeds 72 chars (%d): %q", len(err.Error()), err.Error())
	}
}

func jsonNum(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestGeminiRefreshHappyPathAndTokenRefresh(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("happy path", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer good-tok" {
				t.Errorf("Authorization = %q, want Bearer good-tok", got)
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/loadCodeAssist":
				_, _ = w.Write([]byte(`{"cloudaicompanionProject":"proj-str"}`))
			case "/retrieveUserQuota":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["project"] != "proj-str" {
					t.Errorf("project = %v, want proj-str", body["project"])
				}
				_, _ = w.Write([]byte(`{"buckets":[{"modelId":"gemini-2.5-pro","remainingFraction":0.75,"resetTime":"2026-12-21T14:00:00Z"},{"modelId":"gemini-2.5-flash","remainingFraction":0.90}]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		credsFile := filepath.Join(t.TempDir(), "oauth_creds.json")
		futureMs := now.Add(time.Hour).UnixMilli()
		if err := os.WriteFile(credsFile, []byte(`{"access_token":"good-tok","expiry_date":`+jsonNum(futureMs)+`}`), 0o600); err != nil {
			t.Fatalf("write creds: %v", err)
		}

		g := &Gemini{
			httpClient:        srv.Client(),
			credsPath:         credsFile,
			loadCodeAssistURL: srv.URL + "/loadCodeAssist",
			quotaURL:          srv.URL + "/retrieveUserQuota",
			tokenURL:          srv.URL + "/token",
			getenv:            func(string) string { return "" },
			now:               func() time.Time { return now },
		}
		if g.Name() != "Gemini CLI (Enterprise)" {
			t.Fatalf("Name() = %q, want Gemini CLI (Enterprise)", g.Name())
		}
		snap, err := g.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh failed: %v", err)
		}
		if len(snap.Limits) != 2 || snap.Limits[0].Label != "Pro" || math.Abs(snap.Limits[0].Used-25) > 1e-6 || snap.Limits[1].Label != "Flash" || math.Abs(snap.Limits[1].Used-10) > 1e-6 {
			t.Fatalf("unexpected limits: %+v", snap.Limits)
		}
	})

	t.Run("http 401 prompts re-auth", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/retrieveUserQuota" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		defer srv.Close()

		credsFile := filepath.Join(t.TempDir(), "oauth_creds.json")
		futureMs := now.Add(time.Hour).UnixMilli()
		_ = os.WriteFile(credsFile, []byte(`{"access_token":"stale-tok","expiry_date":`+jsonNum(futureMs)+`}`), 0o600)

		g := &Gemini{
			httpClient:        srv.Client(),
			credsPath:         credsFile,
			loadCodeAssistURL: srv.URL + "/loadCodeAssist",
			quotaURL:          srv.URL + "/retrieveUserQuota",
			tokenURL:          srv.URL + "/token",
			getenv:            func(string) string { return "" },
			now:               func() time.Time { return now },
		}
		_, err := g.Refresh(context.Background())
		if err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("expected 401 error, got: %v", err)
		}
		if len(err.Error()) > 72 {
			t.Fatalf("401 error message exceeds 72 chars (%d): %q", len(err.Error()), err.Error())
		}
	})

	t.Run("expired token refreshes atomically and preserves fields", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/token":
				_ = r.ParseForm()
				if r.FormValue("client_id") != "cid" || r.FormValue("client_secret") != "csec" || r.FormValue("refresh_token") != "rt" {
					t.Errorf("unexpected token form: %v", r.Form)
				}
				_, _ = w.Write([]byte(`{"access_token":"fresh-tok","expires_in":3600}`))
			case "/loadCodeAssist":
				if r.Header.Get("Authorization") != "Bearer fresh-tok" {
					t.Errorf("loadCodeAssist got wrong token: %q", r.Header.Get("Authorization"))
				}
				_, _ = w.Write([]byte(`{}`))
			case "/retrieveUserQuota":
				if r.Header.Get("Authorization") != "Bearer fresh-tok" {
					t.Errorf("retrieveUserQuota got wrong token: %q", r.Header.Get("Authorization"))
				}
				_, _ = w.Write([]byte(`{"buckets":[{"modelId":"gemini-3-pro","remainingFraction":0.5}]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		credsFile := filepath.Join(t.TempDir(), "oauth_creds.json")
		pastMs := now.Add(-time.Hour).UnixMilli()
		initial := `{"access_token":"old","refresh_token":"rt","id_token":"keep-id","scope":"keep-scope","expiry_date":` + jsonNum(pastMs) + `}`
		if err := os.WriteFile(credsFile, []byte(initial), 0o600); err != nil {
			t.Fatalf("write creds: %v", err)
		}

		g := &Gemini{
			httpClient:        srv.Client(),
			credsPath:         credsFile,
			loadCodeAssistURL: srv.URL + "/loadCodeAssist",
			quotaURL:          srv.URL + "/retrieveUserQuota",
			tokenURL:          srv.URL + "/token",
			getenv: func(k string) string {
				if k == envGeminiClientID {
					return "cid"
				}
				if k == envGeminiClientSecret {
					return "csec"
				}
				return ""
			},
			now: func() time.Time { return now },
		}
		snap, err := g.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh with token renewal failed: %v", err)
		}
		if len(snap.Limits) != 1 || math.Abs(snap.Limits[0].Used-50) > 1e-6 {
			t.Fatalf("unexpected limits: %+v", snap.Limits)
		}

		info, err := os.Stat(credsFile)
		if err != nil {
			t.Fatalf("stat updated creds: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("creds perms = %o, want 0600", info.Mode().Perm())
		}
		data, err := os.ReadFile(credsFile)
		if err != nil {
			t.Fatalf("read updated creds: %v", err)
		}
		var updated map[string]any
		if err := json.Unmarshal(data, &updated); err != nil {
			t.Fatalf("parse updated creds: %v", err)
		}
		if updated["access_token"] != "fresh-tok" || updated["id_token"] != "keep-id" || updated["scope"] != "keep-scope" {
			t.Fatalf("updated creds lost fields: %+v", updated)
		}
	})

	t.Run("missing creds and missing access_token", func(t *testing.T) {
		gMissing := &Gemini{credsPath: filepath.Join(t.TempDir(), "absent.json"), getenv: func(string) string { return "" }, now: time.Now}
		if _, err := gMissing.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("expected not found error, got: %v", err)
		}

		credsEmpty := filepath.Join(t.TempDir(), "empty.json")
		_ = os.WriteFile(credsEmpty, []byte(`{"access_token":""}`), 0o600)
		gEmpty := &Gemini{credsPath: credsEmpty, getenv: func(string) string { return "" }, now: time.Now}
		if _, err := gEmpty.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "missing access_token") {
			t.Fatalf("expected missing access_token error, got: %v", err)
		}

		credsBad := filepath.Join(t.TempDir(), "bad.json")
		_ = os.WriteFile(credsBad, []byte(`{bad`), 0o600)
		gBad := &Gemini{credsPath: credsBad, getenv: func(string) string { return "" }, now: time.Now}
		if _, err := gBad.Refresh(context.Background()); err == nil {
			t.Fatal("expected error for malformed credentials")
		}
	})

	t.Run("http 500 and token refresh error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		credsValid := filepath.Join(t.TempDir(), "ok.json")
		_ = os.WriteFile(credsValid, []byte(`{"access_token":"tok","expiry_date":`+jsonNum(now.Add(time.Hour).UnixMilli())+`}`), 0o600)
		g500 := &Gemini{
			httpClient:        srv.Client(),
			credsPath:         credsValid,
			loadCodeAssistURL: srv.URL + "/loadCodeAssist",
			quotaURL:          srv.URL + "/retrieveUserQuota",
			getenv:            func(string) string { return "" },
			now:               func() time.Time { return now },
		}
		if _, err := g500.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("expected HTTP 500 error, got: %v", err)
		}

		credsExp := filepath.Join(t.TempDir(), "exp.json")
		_ = os.WriteFile(credsExp, []byte(`{"access_token":"tok","refresh_token":"rt","expiry_date":`+jsonNum(now.Add(-time.Hour).UnixMilli())+`}`), 0o600)
		gRefErr := &Gemini{
			httpClient: srv.Client(),
			credsPath:  credsExp,
			tokenURL:   srv.URL + "/token",
			getenv: func(k string) string {
				if k == envGeminiClientID {
					return "cid"
				}
				if k == envGeminiClientSecret {
					return "csec"
				}
				return ""
			},
			now: func() time.Time { return now },
		}
		if _, err := gRefErr.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "400") {
			t.Fatalf("expected token refresh HTTP 400 error, got: %v", err)
		}
	})
}
