package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadFromMissingReturnsDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonexistent", "config.toml")
	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom missing returned error: %v", err)
	}
	want := DefaultConfig()
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ai-usage-tray", "config.toml")
	in := Config{
		SelectedProvider: "claude",
		RefreshInterval:  "5m",
		IconTheme:        "light",
		Autostart:        true,
		EnabledProviders: []string{"antigravity", "claude"},
	}
	if err := SaveTo(path, in); err != nil {
		t.Fatalf("SaveTo failed: %v", err)
	}
	got, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom failed: %v", err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("round trip mismatch:\ngot:  %+v\nwant: %+v", got, in)
	}

	// Overwrite atomically with empty EnabledProviders
	in2 := Config{
		SelectedProvider: "codex",
		RefreshInterval:  "manual",
		IconTheme:        "dark",
		Autostart:        false,
		EnabledProviders: []string{},
	}
	if err := SaveTo(path, in2); err != nil {
		t.Fatalf("second SaveTo failed: %v", err)
	}
	got2, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("second LoadFrom failed: %v", err)
	}
	if len(got2.EnabledProviders) != 0 {
		t.Fatalf("expected empty enabled_providers, got %v", got2.EnabledProviders)
	}
	if d, ok := got2.RefreshDuration(); ok || d != 0 {
		t.Fatalf("expected manual refresh (0, false), got (%v, %v)", d, ok)
	}
}

func TestNormalizeInvalidValues(t *testing.T) {
	cfg := Config{
		SelectedProvider: "unknown",
		RefreshInterval:  "-5s",
		IconTheme:        "neon",
		EnabledProviders: []string{"gemini", "BOGUS", "gemini", "codex"},
	}.Normalize()

	if cfg.IconTheme != ThemeAuto {
		t.Fatalf("IconTheme = %q, want %q", cfg.IconTheme, ThemeAuto)
	}
	if cfg.RefreshInterval != "1m" {
		t.Fatalf("RefreshInterval = %q, want 1m", cfg.RefreshInterval)
	}
	if d, ok := cfg.RefreshDuration(); !ok || d != time.Minute {
		t.Fatalf("RefreshDuration = (%v, %v), want (1m, true)", d, ok)
	}
	wantEnabled := []string{"gemini", "codex"}
	if !reflect.DeepEqual(cfg.EnabledProviders, wantEnabled) {
		t.Fatalf("EnabledProviders = %v, want %v", cfg.EnabledProviders, wantEnabled)
	}
	if cfg.SelectedProvider != "gemini" {
		t.Fatalf("SelectedProvider = %q, want gemini", cfg.SelectedProvider)
	}
}

func TestResolveExecPathPrefersAppImage(t *testing.T) {
	got, err := ResolveExecPath(
		func(k string) string {
			if k == "APPIMAGE" {
				return "/home/user/Applications/ai-usage-tray.AppImage"
			}
			return ""
		},
		func() (string, error) {
			return "/tmp/.mount_xyz/usr/bin/ai-usage-tray", nil
		},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "/home/user/Applications/ai-usage-tray.AppImage" {
		t.Fatalf("got %q, want AppImage path", got)
	}

	gotFallback, err := ResolveExecPath(
		func(string) string { return "" },
		func() (string, error) { return "/usr/local/bin/ai-usage-tray", nil },
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotFallback != "/usr/local/bin/ai-usage-tray" {
		t.Fatalf("got %q, want fallback executable path", gotFallback)
	}
}

func TestSetAutostartAt(t *testing.T) {
	dir := t.TempDir()
	desktopPath := filepath.Join(dir, "autostart", "ai-usage-tray.desktop")

	execPath := "/home/user/My Apps/ai-usage-tray.AppImage"
	if err := SetAutostartAt(desktopPath, execPath, true); err != nil {
		t.Fatalf("enable autostart failed: %v", err)
	}
	if !IsAutostartEnabledAt(desktopPath) {
		t.Fatalf("expected autostart to be enabled")
	}
	data, err := os.ReadFile(desktopPath)
	if err != nil {
		t.Fatalf("read desktop file failed: %v", err)
	}
	wantLine := `Exec="/home/user/My Apps/ai-usage-tray.AppImage"`
	if !strings.Contains(string(data), wantLine) {
		t.Fatalf("desktop file missing %q:\n%s", wantLine, string(data))
	}

	if err := SetAutostartAt(desktopPath, "", false); err != nil {
		t.Fatalf("disable autostart failed: %v", err)
	}
	if IsAutostartEnabledAt(desktopPath) {
		t.Fatalf("expected autostart to be disabled")
	}
	// Removing again should be a no-op.
	if err := SetAutostartAt(desktopPath, "", false); err != nil {
		t.Fatalf("idempotent disable autostart failed: %v", err)
	}
}
