package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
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

func TestProviderStateString(t *testing.T) {
	tests := []struct {
		state ProviderState
		want  string
	}{
		{StateActive, "active"},
		{StateError, "error"},
		{StateStale, "stale"},
		{StateDisabled, "disabled"},
		{ProviderState(99), "unknown"},
	}
	for _, tc := range tests {
		if got := tc.state.String(); got != tc.want {
			t.Fatalf("ProviderState(%d).String() = %q, want %q", tc.state, got, tc.want)
		}
	}
}

func TestFindCLI(t *testing.T) {
	home := t.TempDir()
	pathDir := t.TempDir()
	extraDir := filepath.Join(home, "custom-bin")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatalf("mkdir extraDir: %v", err)
	}

	t.Setenv("HOME", home)
	t.Setenv("PATH", pathDir)

	// Found on PATH.
	onPath := filepath.Join(pathDir, "tool-path")
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write onPath: %v", err)
	}
	if got, ok := FindCLI("tool-path"); !ok || got != onPath {
		t.Fatalf("FindCLI(PATH) = (%q, %v), want (%q, true)", got, ok, onPath)
	}

	// Non-executable file and directory must be skipped.
	nonExec := filepath.Join(pathDir, "tool-nonexec")
	if err := os.WriteFile(nonExec, []byte("data"), 0o644); err != nil {
		t.Fatalf("write nonExec: %v", err)
	}
	if _, ok := FindCLI("tool-nonexec"); ok {
		t.Fatalf("expected non-executable file to be skipped")
	}
	if err := os.MkdirAll(filepath.Join(pathDir, "tool-dir"), 0o755); err != nil {
		t.Fatalf("mkdir tool-dir: %v", err)
	}
	if _, ok := FindCLI("tool-dir"); ok {
		t.Fatalf("expected directory to be skipped")
	}

	// Found via ~/ expansion in extraDirs.
	inExtra := filepath.Join(extraDir, "tool-extra")
	if err := os.WriteFile(inExtra, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write inExtra: %v", err)
	}
	if got, ok := FindCLI("tool-extra", "~/custom-bin"); !ok || got != inExtra {
		t.Fatalf("FindCLI(extraDirs) = (%q, %v), want (%q, true)", got, ok, inExtra)
	}

	if _, ok := FindCLI("definitely-missing-cli-xyz"); ok {
		t.Fatalf("expected missing CLI to return ok=false")
	}
}

func TestParseISO8601(t *testing.T) {
	if _, ok := parseISO8601(""); ok {
		t.Fatalf("expected empty string to fail")
	}
	if _, ok := parseISO8601("not-a-date"); ok {
		t.Fatalf("expected invalid string to fail")
	}
	if _, ok := parseISO8601("2026-12-21T18:55:00Z"); !ok {
		t.Fatalf("expected RFC3339 to parse")
	}
	if _, ok := parseISO8601("2026-12-21T18:55:00.123456789Z"); !ok {
		t.Fatalf("expected RFC3339Nano to parse")
	}
	if got := expandHome("~", "/tmp/h"); got != "/tmp/h" {
		t.Fatalf("expandHome(~) = %q, want /tmp/h", got)
	}
	if got := expandHome("", "/tmp/h"); got != "" {
		t.Fatalf("expandHome('') = %q, want empty", got)
	}
}

func TestSharedSecretAndParseHelpers(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "test.key")
	if err := os.WriteFile(keyFile, []byte("  from-file  \nsecond-line\n"), 0o600); err != nil {
		t.Fatalf("write keyFile: %v", err)
	}

	if got := resolveSecret(func(k string) string {
		if k == "SECONDARY" {
			return "from-env"
		}
		return ""
	}, []string{"PRIMARY", "SECONDARY"}, func() string { return keyFile }); got != "from-env" {
		t.Fatalf("resolveSecret(env) = %q, want from-env", got)
	}

	if got := resolveSecret(func(string) string { return "   " }, []string{"PRIMARY"}, func() string { return keyFile }); got != "from-file" {
		t.Fatalf("resolveSecret(file) = %q, want from-file", got)
	}

	if got := parsePositiveFloatEnv(func(string) string { return "42.5" }, "BUDGET"); got != 42.5 {
		t.Fatalf("parsePositiveFloatEnv(42.5) = %v", got)
	}
	for _, bad := range []string{"", "0", "-5", "abc", "NaN", "Inf"} {
		if got := parsePositiveFloatEnv(func(string) string { return bad }, "BUDGET"); got != 0 {
			t.Fatalf("parsePositiveFloatEnv(%q) = %v, want 0", bad, got)
		}
	}

	cases := []struct {
		raw     string
		want    float64
		wantErr bool
	}{
		{"", 0, false},
		{"null", 0, false},
		{`""`, 0, false},
		{"12.5", 12.5, false},
		{`"41280.000000"`, 41280, false},
		{`"abc"`, 0, true},
		{`NaN`, 0, true},
	}
	for _, tc := range cases {
		got, err := parseFlexFloat(json.RawMessage(tc.raw))
		if tc.wantErr {
			if err == nil {
				t.Fatalf("parseFlexFloat(%s): expected error, got %v", tc.raw, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("parseFlexFloat(%s) = (%v, %v), want (%v, nil)", tc.raw, got, err, tc.want)
		}
	}
}
