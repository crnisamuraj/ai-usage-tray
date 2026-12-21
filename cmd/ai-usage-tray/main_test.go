package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
)

type stubProvider struct {
	id   string
	name string
	snap provider.UsageSnapshot
	err  error
}

func (s stubProvider) ID() string   { return s.id }
func (s stubProvider) Name() string { return s.name }
func (s stubProvider) Refresh(ctx context.Context) (provider.UsageSnapshot, error) {
	return s.snap, s.err
}

func TestToWaybarThresholdsAndStates(t *testing.T) {
	errOut := toWaybar(statusRecord{
		Name:  "Codex",
		State: provider.StateError.String(),
		Error: "CLI missing",
	})
	if errOut.Text != "err" || errOut.Class != "error" || errOut.Percentage != 0 {
		t.Fatalf("unexpected error waybar output: %+v", errOut)
	}
	if !strings.Contains(errOut.Tooltip, "Codex\nUnavailable: CLI missing") {
		t.Fatalf("unexpected error tooltip: %q", errOut.Tooltip)
	}

	emptyOut := toWaybar(statusRecord{Name: "Claude", State: provider.StateActive.String()})
	if emptyOut.Text != "--" || emptyOut.Class != "normal" {
		t.Fatalf("unexpected empty waybar output: %+v", emptyOut)
	}

	cases := []struct {
		name      string
		used      float64
		wantText  string
		wantClass string
		wantPct   int
	}{
		{"normal", 12.4, "12%", "normal", 12},
		{"warning boundary", 70, "70%", "warning", 70},
		{"warning high", 89.2, "89%", "warning", 89},
		{"critical boundary", 90, "90%", "critical", 90},
		{"critical full", 100, "100%", "critical", 100},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := toWaybar(statusRecord{
				Name:  "Codex",
				State: provider.StateActive.String(),
				Limits: []provider.UsageLimit{
					{Label: "Session", Used: tc.used, Total: 100, Unit: "%", ResetDescription: "Resets in 2h 0m"},
				},
			})
			if out.Text != tc.wantText || out.Class != tc.wantClass || out.Percentage != tc.wantPct {
				t.Fatalf("got %+v, want text=%q class=%q pct=%d", out, tc.wantText, tc.wantClass, tc.wantPct)
			}
			if !strings.Contains(out.Tooltip, "Codex\nSession: ") {
				t.Fatalf("tooltip missing plain-text newline format: %q", out.Tooltip)
			}
		})
	}
}

func TestFetchAllPreservesOrderAndErrors(t *testing.T) {
	ts := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	provs := []provider.Provider{
		stubProvider{
			id:   "codex",
			name: "Codex",
			snap: provider.UsageSnapshot{
				Timestamp: ts,
				Limits:    []provider.UsageLimit{{Label: "Weekly", Used: 10, Total: 100, Unit: "%"}},
			},
		},
		stubProvider{
			id:   "gemini",
			name: "Gemini",
			err:  errors.New("token expired"),
		},
	}

	recs := fetchAll(context.Background(), provs)
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2", len(recs))
	}
	if recs[0].ID != "codex" || recs[0].State != "active" || recs[0].Timestamp == nil || !recs[0].Timestamp.Equal(ts) {
		t.Fatalf("unexpected recs[0]: %+v", recs[0])
	}
	if recs[1].ID != "gemini" || recs[1].State != "error" || recs[1].Error != "token expired" || recs[1].Limits == nil {
		t.Fatalf("unexpected recs[1]: %+v", recs[1])
	}
}

func TestWriteStatusText(t *testing.T) {
	var empty bytes.Buffer
	writeStatusText(&empty, nil)
	if !strings.Contains(empty.String(), "No enabled providers.") {
		t.Fatalf("unexpected empty text: %q", empty.String())
	}

	var buf bytes.Buffer
	writeStatusText(&buf, []statusRecord{
		{
			Name:  "Codex",
			State: "active",
			Limits: []provider.UsageLimit{
				{Label: "Session", Used: 25, Total: 100, Unit: "%", ResetDescription: "Resets in 1h 5m"},
				{Label: "Weekly", Used: 50, Total: 100, Unit: "%"},
			},
		},
		{
			Name:  "Claude",
			State: "active",
		},
		{
			Name:  "Gemini",
			State: "error",
			Error: "expired",
		},
	})
	out := buf.String()
	for _, want := range []string{
		"Codex [active]",
		"Session:",
		"25.0%",
		"(Resets in 1h 5m)",
		"Weekly:",
		"50.0%",
		"Claude [active]",
		"No usage data",
		"Gemini [error]",
		"Unavailable: expired",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestRunCLIFlagsAndExitCodes(t *testing.T) {
	if code := run([]string{"version"}); code != 0 {
		t.Fatalf("version exit = %d, want 0", code)
	}
	if code := run([]string{"--help"}); code != 0 {
		t.Fatalf("--help exit = %d, want 0", code)
	}
	if code := run([]string{"unknown-cmd"}); code != 2 {
		t.Fatalf("unknown-cmd exit = %d, want 2", code)
	}
	if code := run([]string{"status", "--json", "--waybar"}); code != 2 {
		t.Fatalf("mutually exclusive flags exit = %d, want 2", code)
	}
	if code := run([]string{"status", "--provider", "bogus"}); code != 2 {
		t.Fatalf("bogus provider exit = %d, want 2", code)
	}
}
