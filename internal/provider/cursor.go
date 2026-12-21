package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultCursorUsageURL = "https://cursor.com/api/usage-summary"
	cursorTimeout         = 15 * time.Second
	cursorSQLiteTimeout   = 3 * time.Second
)

// Cursor queries Cursor's /api/usage-summary endpoint using WorkosCursorSessionToken.
type Cursor struct {
	httpClient   *http.Client
	usageURL     string
	keyFilePath  func() string
	stateDBPath  func() string
	readSQLiteFn func(ctx context.Context, dbPath string) (string, error)
	getenv       func(string) string
	now          func() time.Time
}

// NewCursor creates a Cursor provider using env, key file, or read-only sqlite3 CLI discovery.
func NewCursor() *Cursor {
	return &Cursor{
		httpClient:  &http.Client{Timeout: cursorTimeout},
		usageURL:    defaultCursorUsageURL,
		keyFilePath: defaultKeyFile("cursor.key"),
		stateDBPath: func() string {
			dir, err := os.UserConfigDir()
			if err != nil {
				return ""
			}
			return filepath.Join(dir, "Cursor", "User", "globalStorage", "state.vscdb")
		},
		readSQLiteFn: readCursorAccessTokenSQLite,
		getenv:       os.Getenv,
		now:          time.Now,
	}
}

func (c *Cursor) ID() string   { return "cursor" }
func (c *Cursor) Name() string { return "Cursor" }

func (c *Cursor) Refresh(ctx context.Context) (UsageSnapshot, error) {
	sessionToken, err := c.resolveSessionToken(ctx)
	if err != nil {
		return UsageSnapshot{}, err
	}

	client := c.httpClient
	if client == nil {
		client = &http.Client{Timeout: cursorTimeout}
	}

	body, status, err := doJSONRequest(ctx, client, http.MethodGet, c.usageURL, map[string]string{
		"Cookie":  "WorkosCursorSessionToken=" + sessionToken,
		"Accept":  "application/json",
		"Origin":  "https://cursor.com",
		"Referer": "https://cursor.com/dashboard",
	}, nil)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("Cursor usage request failed: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return UsageSnapshot{}, fmt.Errorf("Cursor session token rejected (HTTP %d)", status)
	}
	if status != http.StatusOK {
		return UsageSnapshot{}, fmt.Errorf("Cursor usage API returned HTTP %d", status)
	}

	return parseCursorUsage(body, c.now())
}

func (c *Cursor) resolveSessionToken(ctx context.Context) (string, error) {
	raw := resolveSecret(c.getenv, []string{"AI_USAGE_TRAY_CURSOR_SESSION_TOKEN", "CURSOR_SESSION_TOKEN"}, c.keyFilePath)
	if raw != "" {
		return normalizeCursorSessionToken(raw)
	}

	if c.stateDBPath != nil && c.readSQLiteFn != nil {
		if dbPath := c.stateDBPath(); dbPath != "" {
			if _, err := os.Stat(dbPath); err == nil {
				tok, err := c.readSQLiteFn(ctx, dbPath)
				if err == nil && strings.TrimSpace(tok) != "" {
					return normalizeCursorSessionToken(tok)
				}
			}
		}
	}

	return "", errors.New("Cursor session token not set (set CURSOR_SESSION_TOKEN, ~/.config/ai-usage-tray/cursor.key, or install sqlite3 to read Cursor state.vscdb)")
}

func readCursorAccessTokenSQLite(ctx context.Context, dbPath string) (string, error) {
	sqliteBin, ok := FindCLI("sqlite3")
	if !ok {
		return "", errors.New("sqlite3 CLI not found")
	}
	qCtx, cancel := context.WithTimeout(ctx, cursorSQLiteTimeout)
	defer cancel()

	cmd := exec.CommandContext(qCtx, sqliteBin, "-readonly", dbPath, "SELECT value FROM ItemTable WHERE key = 'cursorAuth/accessToken' LIMIT 1;")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func normalizeCursorSessionToken(raw string) (string, error) {
	tok := strings.TrimSpace(raw)
	tok = strings.TrimPrefix(tok, "WorkosCursorSessionToken=")
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return "", errors.New("Cursor session token is empty")
	}
	if strings.Contains(tok, "%3A%3A") {
		return tok, nil
	}
	if strings.Contains(tok, "::") {
		return strings.Replace(tok, "::", "%3A%3A", 1), nil
	}

	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return "", errors.New("invalid Cursor token format (expected WorkosCursorSessionToken '<user_id>::<jwt>' or raw access JWT)")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("decode Cursor JWT payload: %w", err)
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("parse Cursor JWT payload: %w", err)
	}
	sub := strings.TrimSpace(claims.Sub)
	if sub == "" {
		return "", errors.New("Cursor JWT missing sub claim (provide '<user_id>::<jwt>' in CURSOR_SESSION_TOKEN)")
	}
	userID := sub
	if _, after, ok := strings.Cut(sub, "|"); ok && strings.TrimSpace(after) != "" {
		userID = strings.TrimSpace(after)
	}
	return userID + "%3A%3A" + tok, nil
}

type cursorPlanUsage struct {
	Used             *float64 `json:"used"`
	TotalSpend       *float64 `json:"totalSpend"`
	Limit            *float64 `json:"limit"`
	APIPercentUsed   *float64 `json:"apiPercentUsed"`
	TotalPercentUsed *float64 `json:"totalPercentUsed"`
}

func parseCursorUsage(body []byte, now time.Time) (UsageSnapshot, error) {
	var resp struct {
		BillingCycleEnd json.RawMessage `json:"billingCycleEnd"`
		IsUnlimited     bool            `json:"isUnlimited"`
		IndividualUsage struct {
			Plan     *cursorPlanUsage `json:"plan"`
			OnDemand *struct {
				Enabled bool     `json:"enabled"`
				Used    *float64 `json:"used"`
				Limit   *float64 `json:"limit"`
			} `json:"onDemand"`
		} `json:"individualUsage"`
		PlanUsage *cursorPlanUsage `json:"planUsage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse Cursor usage response: %w", err)
	}

	cycleEnd := parseCursorTimestamp(resp.BillingCycleEnd)
	resetDesc := FormatResetDuration(cycleEnd, now)

	plan := resp.IndividualUsage.Plan
	if plan == nil {
		plan = resp.PlanUsage
	}

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, 2),
	}

	var primaryPct float64
	hasPrimary := false
	if plan != nil {
		switch {
		case plan.TotalPercentUsed != nil:
			primaryPct = clampPercent(*plan.TotalPercentUsed)
			hasPrimary = true
		case plan.Limit != nil && *plan.Limit > 0:
			var used float64
			if plan.Used != nil {
				used = *plan.Used
			} else if plan.TotalSpend != nil {
				used = *plan.TotalSpend
			}
			primaryPct = clampPercent((used / *plan.Limit) * 100.0)
			hasPrimary = true
		}
	}

	if hasPrimary {
		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            "Plan",
			Used:             primaryPct,
			Total:            100.0,
			Unit:             "%",
			ResetDescription: resetDesc,
		})
	}

	if od := resp.IndividualUsage.OnDemand; od != nil && od.Enabled && od.Limit != nil && *od.Limit > 0 {
		var used float64
		if od.Used != nil {
			used = *od.Used
		}
		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            "On-Demand",
			Used:             clampPercent((used / *od.Limit) * 100.0),
			Total:            100.0,
			Unit:             "%",
			ResetDescription: resetDesc,
		})
	} else if plan != nil && plan.APIPercentUsed != nil {
		apiPct := clampPercent(*plan.APIPercentUsed)
		if !hasPrimary || math.Abs(apiPct-primaryPct) >= 0.05 {
			snap.Limits = append(snap.Limits, UsageLimit{
				Label:            "API Pool",
				Used:             apiPct,
				Total:            100.0,
				Unit:             "%",
				ResetDescription: resetDesc,
			})
		}
	}

	if len(snap.Limits) == 0 && resp.IsUnlimited {
		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            "Plan",
			Used:             0,
			Total:            100.0,
			Unit:             "%",
			ResetDescription: "Unlimited",
		})
	}

	if len(snap.Limits) == 0 {
		return UsageSnapshot{}, errors.New("Cursor usage response contained no quota data")
	}

	return snap, nil
}

func parseCursorTimestamp(raw json.RawMessage) time.Time {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return time.Time{}
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err == nil {
			if t, ok := parseISO8601(str); ok {
				return t
			}
		}
	}
	if ms, err := parseFlexFloat(raw); err == nil && ms > 0 {
		return time.UnixMilli(int64(ms))
	}
	return time.Time{}
}
