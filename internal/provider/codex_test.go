package provider

import (
	"strconv"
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
