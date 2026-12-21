package provider

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// TestClaudePTYHelper is re-executed as a fake `claude` binary inside Claude.Refresh tests.
func TestClaudePTYHelper(t *testing.T) {
	mode := os.Getenv("FAKE_CLAUDE_MODE")
	if mode == "" {
		return
	}
	args := os.Args
	// Locate "--" separator passed by our wrapper script.
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}

	if len(args) >= 3 && args[0] == "auth" && args[1] == "status" && args[2] == "--json" {
		if mode == "logged_out" {
			fmt.Println(`{"loggedIn":false,"authMethod":"none"}`)
		} else {
			fmt.Println(`{"loggedIn":true,"authMethod":"oauth"}`)
		}
		os.Exit(0)
	}

	recordPath := os.Getenv("FAKE_CLAUDE_LOG")
	logEvent := func(s string) {
		if recordPath == "" {
			return
		}
		f, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		_, _ = f.WriteString(s)
		_ = f.Close()
	}

	readInput := func(want []byte) bool {
		var acc []byte
		buf := make([]byte, 64)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				logEvent(string(buf[:n]))
				acc = append(acc, buf[:n]...)
				if bytes.Contains(acc, want) {
					return true
				}
			}
			if err != nil {
				return false
			}
		}
	}

	switch mode {
	case "logged_out":
		logEvent("PTY_OPENED")
		os.Exit(2)

	case "agents_view":
		fmt.Print("0;2 awaiting input · claude agents\r\n❯ describe a task for a new session\r\n")
		// Wait briefly to confirm /status is never sent.
		buf := make([]byte, 64)
		_ = os.Stdin.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		n, _ := os.Stdin.Read(buf)
		if n > 0 {
			logEvent(string(buf[:n]))
		}
		os.Exit(0)

	case "full_flow":
		// 1. Theme picker
		fmt.Print("Choose theme: Dark mode / Light mode\r\n")
		if !readInput([]byte("\r")) {
			os.Exit(1)
		}
		// 2. Folder trust dialog
		fmt.Print("Do you trust this folder? Yes, I trust this folder\r\n")
		if !readInput([]byte("\x1b[B\r")) {
			os.Exit(1)
		}
		// 3. Ready prompt -> expect /status\r
		fmt.Print("Welcome to Claude Code\r\n> ")
		if !readInput([]byte("/status\r")) {
			os.Exit(1)
		}
		// 4. Status tab -> expect Right Arrow
		fmt.Print("Status  Config  Usage\r\n")
		if !readInput([]byte("\x1b[C")) {
			os.Exit(1)
		}
		// 5. Config tab -> expect Right Arrow
		fmt.Print("Auto-compact: enabled\r\n")
		if !readInput([]byte("\x1b[C")) {
			os.Exit(1)
		}
		// 6. Usage tab (emitted twice to test redraw deduplication)
		fmt.Print("\x1b[32mCurrent session\x1b[0m\r\n  12% used Resets 5pm (UTC)\r\n")
		time.Sleep(15 * time.Millisecond)
		fmt.Print("\x1b[32mCurrent session\x1b[0m\r\n  15% used Resets 5pm (UTC)\r\n")
		fmt.Print("Current week (all models)\r\n  42% used Resets Dec 28, 9:59am (UTC)\r\n")
		time.Sleep(400 * time.Millisecond)
		os.Exit(0)
	}
}

func makeFakeClaudeWrapper(t *testing.T, mode, logPath string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	script := fmt.Sprintf("#!/bin/sh\nif [ -t 0 ]; then stty raw -echo 2>/dev/null || true; fi\nexport FAKE_CLAUDE_MODE=%q\nexport FAKE_CLAUDE_LOG=%q\nexec %q -test.run=^TestClaudePTYHelper$ -- \"$@\"\n", mode, logPath, exe)
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatalf("write claude wrapper: %v", err)
	}
	return p
}

func TestClaudeRefreshFlows(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("logged out skips PTY", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "pty.log")
		bin := makeFakeClaudeWrapper(t, "logged_out", logPath)
		c := &Claude{
			findCLI:       func() (string, bool) { return bin, true },
			workdir:       func() (string, error) { return t.TempDir(), nil },
			now:           func() time.Time { return now },
			initialWait:   50 * time.Millisecond,
			dialogWait:    50 * time.Millisecond,
			settleWait:    40 * time.Millisecond,
			maxSettleWait: 200 * time.Millisecond,
		}
		_, err := c.Refresh(context.Background())
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "not logged in") {
			t.Fatalf("expected not logged in error, got: %v", err)
		}
		if _, statErr := os.Stat(logPath); statErr == nil {
			t.Fatalf("PTY should not have been opened when logged out")
		}
	})

	t.Run("agents view aborts without sending /status", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "agents.log")
		bin := makeFakeClaudeWrapper(t, "agents_view", logPath)
		c := &Claude{
			findCLI:       func() (string, bool) { return bin, true },
			workdir:       func() (string, error) { return t.TempDir(), nil },
			now:           func() time.Time { return now },
			initialWait:   60 * time.Millisecond,
			dialogWait:    60 * time.Millisecond,
			settleWait:    40 * time.Millisecond,
			maxSettleWait: 200 * time.Millisecond,
		}
		_, err := c.Refresh(context.Background())
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "agents view") {
			t.Fatalf("expected agents view error, got: %v", err)
		}
		data, _ := os.ReadFile(logPath)
		if strings.Contains(string(data), "/status") {
			t.Fatalf("must not send /status into agents view, got: %q", string(data))
		}
	})

	t.Run("full PTY state machine", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "flow.log")
		bin := makeFakeClaudeWrapper(t, "full_flow", logPath)
		c := &Claude{
			findCLI:       func() (string, bool) { return bin, true },
			workdir:       func() (string, error) { return t.TempDir(), nil },
			now:           func() time.Time { return now },
			initialWait:   60 * time.Millisecond,
			dialogWait:    60 * time.Millisecond,
			settleWait:    50 * time.Millisecond,
			maxSettleWait: 250 * time.Millisecond,
		}
		if c.Name() != "Claude" {
			t.Fatalf("Name() = %q, want Claude", c.Name())
		}
		snap, err := c.Refresh(context.Background())
		if err != nil {
			t.Fatalf("full PTY Refresh failed: %v", err)
		}
		if len(snap.Limits) != 2 {
			t.Fatalf("got %d limits, want 2: %+v", len(snap.Limits), snap.Limits)
		}
		if snap.Limits[0].Label != "Session" || snap.Limits[0].Used != 15 {
			t.Fatalf("expected deduplicated Session=15%%, got %+v", snap.Limits[0])
		}
		if snap.Limits[1].Label != "Weekly (all)" || snap.Limits[1].Used != 42 {
			t.Fatalf("expected Weekly (all)=42%%, got %+v", snap.Limits[1])
		}
		data, _ := os.ReadFile(logPath)
		if count := strings.Count(string(data), "\x1b[B\r"); count != 1 {
			t.Fatalf("expected trust dialog Down+Enter once, got %d (log=%q)", count, string(data))
		}
	})
}
