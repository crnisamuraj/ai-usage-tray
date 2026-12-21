package provider

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseCodexRateLimits(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("primary and secondary", func(t *testing.T) {
		reset1 := now.Add(3*time.Hour + 41*time.Minute).Unix()
		reset2 := now.Add(4*24*time.Hour + 17*time.Hour).Unix()
		raw := []byte(`{
			"rateLimits": {
				"primary": {"usedPercent": 12.5, "windowDurationMins": 300, "resetsAt": ` + int64Str(reset1) + `},
				"secondary": {"usedPercent": 28, "windowDurationMins": 10080, "resetsAt": ` + int64Str(reset2) + `}
			}
		}`)
		snap, err := parseCodexRateLimits(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 2 {
			t.Fatalf("got %d limits, want 2", len(snap.Limits))
		}
		if snap.Limits[0].Label != "Session" || snap.Limits[0].Used != 12.5 || snap.Limits[0].ResetDescription != "Resets in 3h 41m" {
			t.Fatalf("unexpected primary: %+v", snap.Limits[0])
		}
		if snap.Limits[1].Label != "Weekly" || snap.Limits[1].Used != 28 || snap.Limits[1].ResetDescription != "Resets in 4d 17h" {
			t.Fatalf("unexpected secondary: %+v", snap.Limits[1])
		}
	})

	t.Run("single weekly window with null secondary", func(t *testing.T) {
		reset := now.Add(6*24*time.Hour + 2*time.Hour).Unix()
		raw := []byte(`{
			"rateLimits": {
				"primary": {"usedPercent": 10, "windowDurationMins": 10080, "resetsAt": ` + int64Str(reset) + `},
				"secondary": null
			}
		}`)
		snap, err := parseCodexRateLimits(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(snap.Limits) != 1 {
			t.Fatalf("got %d limits, want 1 (null secondary must be skipped)", len(snap.Limits))
		}
		if snap.Limits[0].Label != "Weekly" || snap.Limits[0].Used != 10 {
			t.Fatalf("unexpected limit: %+v", snap.Limits[0])
		}
	})

	t.Run("fallback resetDescription", func(t *testing.T) {
		raw := []byte(`{
			"rateLimits": {
				"primary": {"usedPercent": 45, "windowDurationMins": 300, "resetsAt": null, "resetDescription": "Tomorrow morning"},
				"secondary": null
			}
		}`)
		snap, err := parseCodexRateLimits(raw, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if snap.Limits[0].Label != "Session" || snap.Limits[0].ResetDescription != "Tomorrow morning" {
			t.Fatalf("unexpected limit: %+v", snap.Limits[0])
		}
	})

	t.Run("missing rateLimits", func(t *testing.T) {
		if _, err := parseCodexRateLimits([]byte(`{}`), now); err == nil {
			t.Fatalf("expected error for missing rateLimits")
		}
	})
}

func int64Str(v int64) string {
	return strconv.FormatInt(v, 10)
}

func writeFakeScript(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write fake script %s: %v", name, err)
	}
	return p
}

func TestCodexRefreshEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	r1 := int64Str(now.Add(2 * time.Hour).Unix())
	r2 := int64Str(now.Add(3 * 24 * time.Hour).Unix())

	t.Run("happy path with notification", func(t *testing.T) {
		script := writeFakeScript(t, "codex", `
read -r line1
echo '{"method":"some/notification","params":{}}'
echo '{"id":1,"result":{"serverInfo":{"name":"fake"}}}'
read -r notif
read -r line2
echo '{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":15,"windowDurationMins":300,"resetsAt":`+r1+`},"secondary":{"usedPercent":40,"windowDurationMins":10080,"resetsAt":`+r2+`}}}}'
`)
		c := &Codex{findCLI: func() (string, bool) { return script, true }, now: func() time.Time { return now }}
		if c.Name() != "Codex" {
			t.Fatalf("Name() = %q, want Codex", c.Name())
		}
		snap, err := c.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh failed: %v", err)
		}
		if len(snap.Limits) != 2 || snap.Limits[0].Label != "Session" || snap.Limits[0].Used != 15 || snap.Limits[1].Label != "Weekly" || snap.Limits[1].Used != 40 {
			t.Fatalf("unexpected limits: %+v", snap.Limits)
		}
	})

	t.Run("RPC error on id 2", func(t *testing.T) {
		script := writeFakeScript(t, "codex", `
read -r line1
echo '{"id":1,"result":{}}'
read -r notif
read -r line2
echo '{"id":2,"error":{"code":-32000,"message":"auth required"}}'
`)
		c := &Codex{findCLI: func() (string, bool) { return script, true }, now: func() time.Time { return now }}
		_, err := c.Refresh(context.Background())
		if err == nil || !strings.Contains(err.Error(), "auth required") {
			t.Fatalf("expected RPC error containing 'auth required', got: %v", err)
		}
	})

	t.Run("stderr diagnostics on early exit", func(t *testing.T) {
		longErr := strings.Repeat("boom ", 60)
		script := writeFakeScript(t, "codex", `echo "`+longErr+`" >&2; exit 1`)
		c := &Codex{findCLI: func() (string, bool) { return script, true }, now: func() time.Time { return now }}
		_, err := c.Refresh(context.Background())
		if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "...") {
			t.Fatalf("expected truncated stderr diagnostic, got: %v", err)
		}
	})

	t.Run("missing CLI", func(t *testing.T) {
		c := &Codex{findCLI: func() (string, bool) { return "", false }, now: func() time.Time { return now }}
		if _, err := c.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("expected not found error, got: %v", err)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		script := writeFakeScript(t, "codex", `sleep 5`)
		c := &Codex{findCLI: func() (string, bool) { return script, true }, now: func() time.Time { return now }}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.Refresh(ctx); err == nil {
			t.Fatalf("expected error on canceled context")
		}
	})
}
