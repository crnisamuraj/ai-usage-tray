package provider

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

func TestParseAntigravityJSON(t *testing.T) {
	now := time.Date(2026, 12, 21, 17, 57, 0, 0, time.UTC)

	fixture := []byte(`{
		"status": "SUCCESS",
		"command": {
			"name": "usage",
			"data": {
				"groups": [
					{
						"name": "Gemini Models",
						"buckets": [
							{
								"id": "gemini-weekly",
								"name": "Weekly Limit Remaining",
								"window": "weekly",
								"remaining_fraction": 0.96,
								"reset_time": "2026-12-28T13:55:00Z"
							},
							{
								"id": "gemini-disabled",
								"name": "Disabled Bucket",
								"window": "5h",
								"remaining_fraction": 0.1,
								"disabled": true
							},
							{
								"id": "gemini-null",
								"name": "Null Bucket",
								"window": "5h",
								"remaining_fraction": null
							},
							{
								"id": "gemini-5h",
								"name": "Five Hour Limit Remaining",
								"window": "5h",
								"remaining_fraction": 0.90,
								"reset_time": "2026-12-21T18:55:00Z"
							}
						]
					},
					{
						"name": "Claude and GPT models",
						"buckets": [
							{
								"id": "3p-weekly",
								"name": "Weekly Limit Remaining",
								"window": "weekly",
								"remaining_fraction": 0.75
							},
							{
								"id": "3p-5h",
								"name": "Five Hour Limit Remaining",
								"window": "5h",
								"remaining_fraction": 1.0
							}
						]
					},
					{
						"name": "Claude Solo",
						"buckets": [
							{
								"id": "claude-custom",
								"name": "Burst",
								"window": "burst",
								"remaining_fraction": 0.5
							}
						]
					}
				]
			}
		}
	}`)

	snap, err := parseAntigravityJSON(fixture, now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(snap.Limits) != 5 {
		t.Fatalf("got %d limits, want 5: %+v", len(snap.Limits), snap.Limits)
	}

	// Verify 5h precedes weekly within each group, and group names are shortened.
	wantLabels := []string{
		"Gemini (5h)",
		"Gemini (Weekly)",
		"Claude/GPT (5h)",
		"Claude/GPT (Weekly)",
		"Claude (Burst)",
	}
	for i, want := range wantLabels {
		if snap.Limits[i].Label != want {
			t.Fatalf("limit[%d].Label = %q, want %q", i, snap.Limits[i].Label, want)
		}
	}

	if math.Abs(snap.Limits[0].Used-10.0) > 1e-6 {
		t.Fatalf("Gemini (5h) used = %v, want 10", snap.Limits[0].Used)
	}
	if snap.Limits[0].ResetDescription != "Resets in 58m" {
		t.Fatalf("Gemini (5h) reset = %q, want %q", snap.Limits[0].ResetDescription, "Resets in 58m")
	}
	if math.Abs(snap.Limits[1].Used-4.0) > 1e-6 {
		t.Fatalf("Gemini (Weekly) used = %v, want 4", snap.Limits[1].Used)
	}
	if math.Abs(snap.Limits[2].Used-0.0) > 1e-6 {
		t.Fatalf("Claude/GPT (5h) used = %v, want 0", snap.Limits[2].Used)
	}
	if math.Abs(snap.Limits[3].Used-25.0) > 1e-6 {
		t.Fatalf("Claude/GPT (Weekly) used = %v, want 25", snap.Limits[3].Used)
	}
}

func TestParseAntigravityJSONErrors(t *testing.T) {
	now := time.Now()
	if _, err := parseAntigravityJSON([]byte(`not-json`), now); err == nil {
		t.Fatalf("expected error on invalid JSON")
	}
	if _, err := parseAntigravityJSON([]byte(`{"command":{"data":{"groups":[]}}}`), now); err == nil {
		t.Fatalf("expected error on empty groups")
	}
	if got := shortenAgyGroup("Custom Provider"); got != "Custom Provider" {
		t.Fatalf("shortenAgyGroup raw fallback = %q", got)
	}
	if got := agyWindowLabel("Custom", "other", ""); got != "Custom" {
		t.Fatalf("agyWindowLabel empty bucket name = %q", got)
	}
}

func TestAntigravityRefreshEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 21, 17, 57, 0, 0, time.UTC)

	t.Run("happy path", func(t *testing.T) {
		script := writeFakeScript(t, "agy", `cat <<'EOF'
{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"name":"Five Hour","window":"5h","remaining_fraction":0.8,"reset_time":"2026-12-21T19:57:00Z"}]}]}}}
EOF`)
		a := &Antigravity{findCLI: func() (string, bool) { return script, true }, now: func() time.Time { return now }}
		if a.Name() != "Antigravity" {
			t.Fatalf("Name() = %q, want Antigravity", a.Name())
		}
		snap, err := a.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh failed: %v", err)
		}
		if len(snap.Limits) != 1 || snap.Limits[0].Label != "Gemini (5h)" || math.Abs(snap.Limits[0].Used-20) > 1e-6 {
			t.Fatalf("unexpected limits: %+v", snap.Limits)
		}
	})

	t.Run("non-zero exit with stderr", func(t *testing.T) {
		script := writeFakeScript(t, "agy", `echo "not authenticated" >&2; exit 1`)
		a := &Antigravity{findCLI: func() (string, bool) { return script, true }, now: func() time.Time { return now }}
		_, err := a.Refresh(context.Background())
		if err == nil || !strings.Contains(err.Error(), "not authenticated") {
			t.Fatalf("expected stderr error, got: %v", err)
		}
	})

	t.Run("missing CLI", func(t *testing.T) {
		a := &Antigravity{findCLI: func() (string, bool) { return "", false }, now: func() time.Time { return now }}
		if _, err := a.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("expected not found error, got: %v", err)
		}
	})
}
