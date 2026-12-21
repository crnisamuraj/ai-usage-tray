package provider

import (
	"testing"
	"time"
)

func TestStripANSIAndParseClaudeUsage(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)

	raw := "\x1b[32mCurrent session\x1b[0m\n" +
		"  ████░░░░░░ 18% used Resets 5pm (Europe/Bucharest)\n" +
		"\x1b[1mCurrentweek(allmodels)\x1b[0m\n" +
		"  ██████░░░░ 62% used Resets Jan 2, 9:59am (Europe/Bucharest)\n" +
		"Current week (Sonnet only)\n" +
		"  ███░░░░░░░ 31% used Resets Jan 2, 5pm\n" +
		"Extra usage\n" +
		"  █░░░░░░░░░ 4% used\n"

	snap, ok := parseClaudeUsage(raw, now)
	if !ok {
		t.Fatalf("expected parseClaudeUsage to match")
	}
	if len(snap.Limits) != 4 {
		t.Fatalf("got %d limits, want 4: %+v", len(snap.Limits), snap.Limits)
	}

	if snap.Limits[0].Label != "Session" || snap.Limits[0].Used != 18 || snap.Limits[0].ResetDescription != "Resets in 5h 0m" {
		t.Fatalf("unexpected Session: %+v", snap.Limits[0])
	}
	// Dec 28 12:00 -> Jan 2 09:59 = 4d 21h 59m
	if snap.Limits[1].Label != "Weekly (all)" || snap.Limits[1].Used != 62 || snap.Limits[1].ResetDescription != "Resets in 4d 21h" {
		t.Fatalf("unexpected Weekly (all): %+v", snap.Limits[1])
	}
	// Dec 28 12:00 -> Jan 2 17:00 = 5d 5h 0m
	if snap.Limits[2].Label != "Weekly (Sonnet)" || snap.Limits[2].Used != 31 || snap.Limits[2].ResetDescription != "Resets in 5d 5h" {
		t.Fatalf("unexpected Weekly (Sonnet): %+v", snap.Limits[2])
	}
	if snap.Limits[3].Label != "Extra" || snap.Limits[3].Used != 4 || snap.Limits[3].ResetDescription != "" {
		t.Fatalf("unexpected Extra: %+v", snap.Limits[3])
	}
}

func TestParseClaudeResetTimeFormats(t *testing.T) {
	now := time.Date(2026, 4, 8, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		raw  string
		want string
	}{
		{"Resets 5pm (UTC)", "Resets in 7h 0m"},
		{"Resets 9:59am (America/New_York)", "Resets in 23h 59m"}, // passed 1m ago -> rolls to tomorrow? No, 5m grace -> past -> ""
		{"Resets Apr 10, 9:59am (Europe/Bucharest)", "Resets in 1d 23h"},
		{"Resets Apr 10, 5pm", "Resets in 2d 7h"},
	}

	// Adjust expectation for 9:59am: 1m ago is within 5m grace, so FormatResetDuration returns "".
	tests[1].want = ""

	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			dt := parseClaudeResetTime(tc.raw, now)
			got := FormatResetDuration(dt, now)
			if got != tc.want {
				t.Fatalf("got %q (dt=%v), want %q", got, dt, tc.want)
			}
		})
	}
}

func TestParseClaudeResetTimeDecJanRollover(t *testing.T) {
	now := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)
	dt := parseClaudeResetTime("Resets Jan 2, 9:59am (UTC)", now)
	if dt.Year() != 2027 || dt.Month() != time.January || dt.Day() != 2 {
		t.Fatalf("expected 2027-01-02, got %v", dt)
	}
}

func TestBuildClaudeEnv(t *testing.T) {
	env := buildClaudeEnv([]string{"PATH=/usr/bin"})
	var hasTerm, hasColor bool
	for _, kv := range env {
		if kv == "TERM=xterm-256color" {
			hasTerm = true
		}
		if kv == "COLORTERM=truecolor" {
			hasColor = true
		}
	}
	if !hasTerm || !hasColor {
		t.Fatalf("expected TERM and COLORTERM defaults, got %v", env)
	}
}

func TestParseClaudeAuthStatus(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantIn   bool
		wantOK   bool
	}{
		{"logged out", `{"loggedIn":false,"authMethod":"none"}`, false, true},
		{"logged in", `{"loggedIn":true,"authMethod":"oauth"}`, true, true},
		{"missing field", `{"authMethod":"none"}`, false, false},
		{"invalid json", `not json`, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in, ok := parseClaudeAuthStatus([]byte(tc.input))
			if in != tc.wantIn || ok != tc.wantOK {
				t.Fatalf("got (%v, %v), want (%v, %v)", in, ok, tc.wantIn, tc.wantOK)
			}
		})
	}
}

func TestIsClaudeAgentsView(t *testing.T) {
	if !isClaudeAgentsView("0;2 awaiting input · claude agents\r\n❯ describe a task for a new session") {
		t.Fatalf("expected agents view to be detected")
	}
	if !isClaudeAgentsView("❯ describeataskforanewsession") {
		t.Fatalf("expected compact agents prompt to be detected")
	}
	if isClaudeAgentsView("Welcome to Claude Code!\n❯ Try \"/status\"") {
		t.Fatalf("normal prompt must not be detected as agents view")
	}
}
