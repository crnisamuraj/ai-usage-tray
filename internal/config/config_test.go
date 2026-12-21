package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
		Notifications:    true,
		NotifyThresholds: []int{75, 90},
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
		Notifications:    false,
		NotifyThresholds: []int{},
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
	if got2.Notifications {
		t.Fatalf("expected notifications=false, got true")
	}
	if len(got2.NotifyThresholds) != 0 {
		t.Fatalf("expected empty notify_thresholds, got %v", got2.NotifyThresholds)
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
		NotifyThresholds: []int{95, 0, 80, 105, 80},
		EnabledProviders: []string{"gemini", "BOGUS", "gemini", "codex"},
	}.Normalize()

	wantThresholds := []int{80, 95}
	if !reflect.DeepEqual(cfg.NotifyThresholds, wantThresholds) {
		t.Fatalf("NotifyThresholds = %v, want %v", cfg.NotifyThresholds, wantThresholds)
	}

	if cfg.IconTheme != ThemeAuto {
		t.Fatalf("IconTheme = %q, want %q", cfg.IconTheme, ThemeAuto)
	}
	if cfg.RefreshInterval != "5m" {
		t.Fatalf("RefreshInterval = %q, want 5m", cfg.RefreshInterval)
	}
	if d, ok := cfg.RefreshDuration(); !ok || d != 5*time.Minute {
		t.Fatalf("RefreshDuration = (%v, %v), want (5m, true)", d, ok)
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

func TestXDGConfigAndAutostartWrappers(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	cfgPath, err := ConfigPath()
	if err != nil {
		t.Fatalf("ConfigPath failed: %v", err)
	}
	wantCfgPath := filepath.Join(xdg, AppName, "config.toml")
	if cfgPath != wantCfgPath {
		t.Fatalf("ConfigPath = %q, want %q", cfgPath, wantCfgPath)
	}

	// Load on missing file returns defaults.
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !cfg.IsProviderEnabled("codex") || cfg.IsProviderEnabled("nonexistent") {
		t.Fatalf("unexpected IsProviderEnabled results for %+v", cfg.EnabledProviders)
	}

	// EnsureConfigFile creates defaults if missing.
	ensured, err := EnsureConfigFile()
	if err != nil {
		t.Fatalf("EnsureConfigFile create failed: %v", err)
	}
	if ensured != wantCfgPath {
		t.Fatalf("EnsureConfigFile = %q, want %q", ensured, wantCfgPath)
	}

	// Save custom config and confirm EnsureConfigFile preserves it.
	custom := DefaultConfig()
	custom.SelectedProvider = "antigravity"
	custom.RefreshInterval = "15m"
	if err := Save(custom); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if _, err := EnsureConfigFile(); err != nil {
		t.Fatalf("EnsureConfigFile preserve failed: %v", err)
	}
	reloaded, err := Load()
	if err != nil {
		t.Fatalf("Load reloaded failed: %v", err)
	}
	if reloaded.SelectedProvider != "antigravity" || reloaded.RefreshInterval != "15m" {
		t.Fatalf("EnsureConfigFile overwrote existing config: %+v", reloaded)
	}

	// Autostart wrappers respect XDG_CONFIG_HOME and $APPIMAGE.
	asPath, err := AutostartPath()
	if err != nil {
		t.Fatalf("AutostartPath failed: %v", err)
	}
	wantASPath := filepath.Join(xdg, "autostart", "ai-usage-tray.desktop")
	if asPath != wantASPath {
		t.Fatalf("AutostartPath = %q, want %q", asPath, wantASPath)
	}
	t.Setenv("APPIMAGE", "/opt/ai-usage-tray.AppImage")
	if err := SetAutostart(true); err != nil {
		t.Fatalf("SetAutostart(true) failed: %v", err)
	}
	if !IsAutostartEnabled() {
		t.Fatalf("expected IsAutostartEnabled() == true")
	}
	data, err := os.ReadFile(asPath)
	if err != nil {
		t.Fatalf("read autostart file failed: %v", err)
	}
	if !strings.Contains(string(data), "Exec=/opt/ai-usage-tray.AppImage") {
		t.Fatalf("unexpected autostart Exec line:\n%s", string(data))
	}
	if err := SetAutostart(false); err != nil {
		t.Fatalf("SetAutostart(false) failed: %v", err)
	}
	if IsAutostartEnabled() {
		t.Fatalf("expected IsAutostartEnabled() == false")
	}
}

func TestLoadFromMalformedTOML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("selected_provider = [unterminated"), 0o600); err != nil {
		t.Fatalf("write malformed config: %v", err)
	}
	if _, err := LoadFrom(path); err == nil {
		t.Fatalf("expected error on malformed TOML")
	}
}

func TestKnownAndDefaultEnabledProviders(t *testing.T) {
	if len(KnownProviders) != 11 {
		t.Fatalf("len(KnownProviders) = %d, want 11: %v", len(KnownProviders), KnownProviders)
	}
	if len(DefaultEnabledProviders) == 0 {
		t.Fatalf("DefaultEnabledProviders must not be empty")
	}
	for _, id := range DefaultEnabledProviders {
		if !isKnownProvider(id) {
			t.Fatalf("default enabled provider %q is not in KnownProviders", id)
		}
	}
	if slices.Contains(DefaultEnabledProviders, "gemini") {
		t.Fatalf("legacy gemini provider should be opt-in, not in DefaultEnabledProviders: %v", DefaultEnabledProviders)
	}
	if !isKnownProvider("gemini") {
		t.Fatalf("gemini should remain in KnownProviders for Enterprise/Standard opt-in")
	}
	cfg := Config{EnabledProviders: append([]string(nil), KnownProviders...)}.Normalize()
	if !reflect.DeepEqual(cfg.EnabledProviders, KnownProviders) {
		t.Fatalf("Normalize altered KnownProviders: got %v, want %v", cfg.EnabledProviders, KnownProviders)
	}
}
