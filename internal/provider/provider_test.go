package provider

import (
	"testing"
	"time"
)

func TestFormatResetDuration(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		resetAt time.Time
		want    string
	}{
		{"zero time", time.Time{}, ""},
		{"past", now.Add(-10 * time.Minute), ""},
		{"exact now", now, ""},
		{"1m floor for few seconds", now.Add(15 * time.Second), "Resets in 1m"},
		{"minutes", now.Add(42 * time.Minute), "Resets in 42m"},
		{"hours and minutes", now.Add(3*time.Hour + 41*time.Minute), "Resets in 3h 41m"},
		{"days and hours", now.Add(4*24*time.Hour + 17*time.Hour + 5*time.Minute), "Resets in 4d 17h"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatResetDuration(tc.resetAt, now); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUsageLimitPercent(t *testing.T) {
	if got := (UsageLimit{Used: 12, Total: 0}).Percent(); got != 0 {
		t.Fatalf("Total=0: got %v, want 0", got)
	}
	if got := (UsageLimit{Used: -5, Total: 100}).Percent(); got != 0 {
		t.Fatalf("negative: got %v, want 0", got)
	}
	if got := (UsageLimit{Used: 150, Total: 100}).Percent(); got != 100 {
		t.Fatalf("overflow: got %v, want 100", got)
	}
	if got := (UsageLimit{Used: 25, Total: 50}).Percent(); got != 50 {
		t.Fatalf("normal: got %v, want 50", got)
	}
}

func TestByIDAndAll(t *testing.T) {
	all := All()
	if len(all) != len(Order) {
		t.Fatalf("All() returned %d providers, want %d", len(all), len(Order))
	}
	for i, p := range all {
		if p.ID() != Order[i] {
			t.Fatalf("All()[%d].ID() = %q, want %q", i, p.ID(), Order[i])
		}
		got, ok := ByID(Order[i])
		if !ok || got.ID() != Order[i] {
			t.Fatalf("ByID(%q) failed: ok=%v", Order[i], ok)
		}
	}
	if _, ok := ByID("nonexistent"); ok {
		t.Fatalf("expected unknown provider to return ok=false")
	}
}
