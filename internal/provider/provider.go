package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ProviderState represents the runtime status of a provider.
type ProviderState int

const (
	StateActive ProviderState = iota
	StateError
	StateStale
	StateDisabled
)

// String returns a lowercase status string for CLI and JSON output.
func (s ProviderState) String() string {
	switch s {
	case StateActive:
		return "active"
	case StateError:
		return "error"
	case StateStale:
		return "stale"
	case StateDisabled:
		return "disabled"
	default:
		return "unknown"
	}
}

// UsageLimit represents a single rate-limit bucket (e.g., 5h session or weekly).
type UsageLimit struct {
	Label            string  `json:"label"`
	Used             float64 `json:"used"`
	Total            float64 `json:"total"`
	Unit             string  `json:"unit"`
	ResetDescription string  `json:"reset_description,omitempty"`
}

// Percent returns the clamped usage percentage in [0, 100], or 0 if Total <= 0.
func (l UsageLimit) Percent() float64 {
	if l.Total <= 0 {
		return 0
	}
	return clampPercent((l.Used / l.Total) * 100.0)
}

// UsageSnapshot holds the result of a single provider refresh.
type UsageSnapshot struct {
	Limits       []UsageLimit `json:"limits"`
	Timestamp    time.Time    `json:"timestamp"`
	ErrorMessage string       `json:"error_message,omitempty"`
}

// Provider fetches usage limits for a single AI coding service.
type Provider interface {
	ID() string
	Name() string
	Refresh(ctx context.Context) (UsageSnapshot, error)
}

// Order lists all built-in provider IDs in canonical display order.
var Order = []string{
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

// All returns a fresh slice of all built-in providers in canonical order.
func All() []Provider {
	return []Provider{
		NewCodex(),
		NewAntigravity(),
		NewGemini(),
		NewClaude(),
		NewCopilot(),
		NewCursor(),
		NewOpenRouter(),
		NewDeepSeek(),
		NewZai(),
		NewAnthropicAPI(),
		NewOpenAIAPI(),
	}
}

// ByID returns the built-in provider with the given ID (case-insensitive).
func ByID(id string) (Provider, bool) {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "codex":
		return NewCodex(), true
	case "antigravity":
		return NewAntigravity(), true
	case "gemini":
		return NewGemini(), true
	case "claude":
		return NewClaude(), true
	case "copilot":
		return NewCopilot(), true
	case "cursor":
		return NewCursor(), true
	case "openrouter":
		return NewOpenRouter(), true
	case "deepseek":
		return NewDeepSeek(), true
	case "zai":
		return NewZai(), true
	case "anthropic-api":
		return NewAnthropicAPI(), true
	case "openai-api":
		return NewOpenAIAPI(), true
	default:
		return nil, false
	}
}

// FindCLI locates an executable binary by checking PATH first, then extraDirs,
// then common user/system installation directories (needed when launched from a
// desktop session or autostart entry with a stripped PATH).
func FindCLI(name string, extraDirs ...string) (string, bool) {
	if p, err := exec.LookPath(name); err == nil {
		if isExecutableFile(p) {
			return p, true
		}
	}

	home, _ := os.UserHomeDir()
	candidates := make([]string, 0, len(extraDirs)+6)
	candidates = append(candidates, extraDirs...)
	candidates = append(candidates,
		"~/.local/bin",
		"~/.npm/bin",
		"~/.local/share/mise/shims",
		"~/.cargo/bin",
		"/home/linuxbrew/.linuxbrew/bin",
		"/usr/local/bin",
	)

	seen := make(map[string]struct{}, len(candidates))
	for _, dir := range candidates {
		dir = expandHome(dir, home)
		if dir == "" {
			continue
		}
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}

		p := filepath.Join(dir, name)
		if isExecutableFile(p) {
			return p, true
		}
	}
	return "", false
}

// FormatResetDuration formats the remaining time until resetAt relative to now.
// Returns "" if resetAt is zero or not in the future.
func FormatResetDuration(resetAt, now time.Time) string {
	if resetAt.IsZero() {
		return ""
	}
	secsLeft := int64(resetAt.Sub(now).Seconds())
	if secsLeft <= 0 {
		return ""
	}
	days := secsLeft / 86400
	hours := (secsLeft % 86400) / 3600
	mins := (secsLeft % 3600) / 60

	if days > 0 {
		return fmt.Sprintf("Resets in %dd %dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("Resets in %dh %dm", hours, mins)
	}
	if mins < 1 {
		mins = 1
	}
	return fmt.Sprintf("Resets in %dm", mins)
}

func clampPercent(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func expandHome(p, home string) string {
	if p == "" {
		return ""
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		if home == "" {
			return ""
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

func parseISO8601(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func defaultKeyFile(filename string) func() string {
	return func() string {
		dir, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		return filepath.Join(dir, "ai-usage-tray", filename)
	}
}

func resolveSecret(getenv func(string) string, envVars []string, keyFilePath func() string) string {
	if getenv != nil {
		for _, k := range envVars {
			if val := strings.TrimSpace(getenv(k)); val != "" {
				return val
			}
		}
	}
	if keyFilePath != nil {
		if p := keyFilePath(); p != "" {
			if data, err := os.ReadFile(p); err == nil {
				line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
				if line != "" {
					return line
				}
			}
		}
	}
	return ""
}

func parsePositiveFloatEnv(getenv func(string) string, envVar string) float64 {
	if getenv == nil {
		return 0
	}
	raw := strings.TrimSpace(getenv(envVar))
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func doJSONRequest(ctx context.Context, client *http.Client, method, targetURL string, headers map[string]string, body io.Reader) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return nil, 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}

func parseFlexFloat(raw json.RawMessage) (float64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, err
		}
		str = strings.TrimSpace(str)
		if str == "" {
			return 0, nil
		}
		v, err := strconv.ParseFloat(str, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("invalid numeric string %q", str)
		}
		return v, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid number %q", s)
	}
	return v, nil
}
