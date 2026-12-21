package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	// AppName is the XDG subdirectory and binary name.
	AppName = "ai-usage-tray"

	// ThemeAuto follows org.freedesktop.portal.Settings color-scheme.
	ThemeAuto = "auto"
	// ThemeLight uses dark foreground bars for light panels.
	ThemeLight = "light"
	// ThemeDark uses light foreground bars for dark panels.
	ThemeDark = "dark"

	// IntervalManual disables periodic background refreshes.
	IntervalManual = "manual"
)

// KnownProviders lists all supported provider IDs in canonical display order.
var KnownProviders = []string{
	"codex",
	"antigravity",
	"gemini",
	"claude",
	"copilot",
	"cursor",
	"openrouter",
	"deepseek",
	"zai",
	"anthropic-api",
	"openai-api",
}

// DefaultEnabledProviders lists zero-config/local-auth providers enabled by default
// so fresh installs do not surface API-key-missing errors before configuration.
var DefaultEnabledProviders = []string{
	"codex",
	"antigravity",
	"gemini",
	"claude",
	"copilot",
	"cursor",
}

// DefaultNotifyThresholds lists default usage percentages that trigger desktop alerts.
var DefaultNotifyThresholds = []int{80, 95}

// Config holds persisted user settings for ai-usage-tray.
type Config struct {
	SelectedProvider string   `toml:"selected_provider"`
	RefreshInterval  string   `toml:"refresh_interval"`
	IconTheme        string   `toml:"icon_theme"`
	Autostart        bool     `toml:"autostart"`
	Notifications    bool     `toml:"notifications"`
	NotifyThresholds []int    `toml:"notify_thresholds"`
	EnabledProviders []string `toml:"enabled_providers"`
}

// DefaultConfig returns the default configuration used when no config file exists.
func DefaultConfig() Config {
	return Config{
		SelectedProvider: "codex",
		RefreshInterval:  "5m",
		IconTheme:        ThemeAuto,
		Autostart:        false,
		Notifications:    true,
		NotifyThresholds: slices.Clone(DefaultNotifyThresholds),
		EnabledProviders: slices.Clone(DefaultEnabledProviders),
	}
}

// Normalize sanitizes invalid or duplicate values while preserving an explicitly empty EnabledProviders list.
func (c Config) Normalize() Config {
	out := c

	out.IconTheme = strings.ToLower(strings.TrimSpace(out.IconTheme))
	switch out.IconTheme {
	case ThemeAuto, ThemeLight, ThemeDark:
	default:
		out.IconTheme = ThemeAuto
	}

	out.RefreshInterval = strings.TrimSpace(out.RefreshInterval)
	if out.RefreshInterval == "" {
		out.RefreshInterval = "5m"
	} else if !strings.EqualFold(out.RefreshInterval, IntervalManual) {
		if d, err := time.ParseDuration(out.RefreshInterval); err != nil || d <= 0 {
			out.RefreshInterval = "5m"
		}
	} else {
		out.RefreshInterval = IntervalManual
	}

	if out.NotifyThresholds == nil {
		out.NotifyThresholds = slices.Clone(DefaultNotifyThresholds)
	} else {
		seen := make(map[int]struct{}, len(out.NotifyThresholds))
		filtered := make([]int, 0, len(out.NotifyThresholds))
		for _, t := range out.NotifyThresholds {
			if t < 1 || t > 100 {
				continue
			}
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			filtered = append(filtered, t)
		}
		slices.Sort(filtered)
		out.NotifyThresholds = filtered
	}

	if out.EnabledProviders == nil {
		out.EnabledProviders = slices.Clone(DefaultEnabledProviders)
	} else {
		seen := make(map[string]struct{}, len(out.EnabledProviders))
		filtered := make([]string, 0, len(out.EnabledProviders))
		for _, id := range out.EnabledProviders {
			id = strings.ToLower(strings.TrimSpace(id))
			if !isKnownProvider(id) {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			filtered = append(filtered, id)
		}
		out.EnabledProviders = filtered
	}

	out.SelectedProvider = strings.ToLower(strings.TrimSpace(out.SelectedProvider))
	if !isKnownProvider(out.SelectedProvider) {
		if len(out.EnabledProviders) > 0 {
			out.SelectedProvider = out.EnabledProviders[0]
		} else {
			out.SelectedProvider = KnownProviders[0]
		}
	} else if len(out.EnabledProviders) > 0 && !slices.Contains(out.EnabledProviders, out.SelectedProvider) {
		out.SelectedProvider = out.EnabledProviders[0]
	}

	return out
}

// RefreshDuration parses RefreshInterval. Returns (0, false) for manual mode.
func (c Config) RefreshDuration() (time.Duration, bool) {
	v := strings.TrimSpace(c.RefreshInterval)
	if strings.EqualFold(v, IntervalManual) {
		return 0, false
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 5 * time.Minute, true
	}
	return d, true
}

// IsProviderEnabled reports whether the given provider ID is enabled.
func (c Config) IsProviderEnabled(id string) bool {
	return slices.Contains(c.EnabledProviders, strings.ToLower(strings.TrimSpace(id)))
}

// ConfigPath returns the XDG config file path (<XDG_CONFIG_HOME>/ai-usage-tray/config.toml).
func ConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(dir, AppName, "config.toml"), nil
}

// Load reads and normalizes the config file from the default XDG path.
// If the file does not exist, DefaultConfig is returned without error.
func Load() (Config, error) {
	path, err := ConfigPath()
	if err != nil {
		return DefaultConfig(), err
	}
	return LoadFrom(path)
}

// LoadFrom reads and normalizes the config file from path.
// If path does not exist, DefaultConfig is returned without error.
func LoadFrom(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
		return DefaultConfig(), fmt.Errorf("read config %s: %w", path, err)
	}

	// Start with defaults so omitted keys keep sensible values, while explicit empty
	// arrays (enabled_providers = []) override the default slice.
	cfg := DefaultConfig()
	if _, err := toml.Decode(string(data), &cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg.Normalize(), nil
}

// Save writes cfg atomically to the default XDG config path.
func Save(cfg Config) error {
	path, err := ConfigPath()
	if err != nil {
		return err
	}
	return SaveTo(path, cfg)
}

// SaveTo writes cfg atomically to path using a temp file and rename.
func SaveTo(path string, cfg Config) error {
	cfg = cfg.Normalize()

	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(cfg); err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return writeFileAtomic(path, buf.Bytes(), 0o600)
}

// EnsureConfigFile creates a default config file if missing and returns its path.
func EnsureConfigFile() (string, error) {
	path, err := ConfigPath()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := SaveTo(path, DefaultConfig()); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", fmt.Errorf("stat config %s: %w", path, err)
	}
	return path, nil
}

func isKnownProvider(id string) bool {
	return slices.Contains(KnownProviders, id)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}
	cleanup = false
	return nil
}
