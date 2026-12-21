package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	defaultCopilotUserURL = "https://api.github.com/copilot_internal/user"
	copilotTimeout        = 15 * time.Second
	copilotGHTokenTimeout = 5 * time.Second
)

// Copilot queries GitHub's copilot_internal/user endpoint for quota snapshots.
type Copilot struct {
	httpClient *http.Client
	userURL    string
	configDir  func() (string, error)
	findCLI    func() (string, bool)
	getenv     func(string) string
	now        func() time.Time
}

// NewCopilot creates a GitHub Copilot provider using default token discovery.
func NewCopilot() *Copilot {
	return &Copilot{
		httpClient: &http.Client{Timeout: copilotTimeout},
		userURL:    defaultCopilotUserURL,
		configDir:  os.UserConfigDir,
		findCLI:    func() (string, bool) { return FindCLI("gh") },
		getenv:     os.Getenv,
		now:        time.Now,
	}
}

func (c *Copilot) ID() string   { return "copilot" }
func (c *Copilot) Name() string { return "Copilot" }

func (c *Copilot) Refresh(ctx context.Context) (UsageSnapshot, error) {
	token, err := c.resolveToken(ctx)
	if err != nil {
		return UsageSnapshot{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.userURL, nil)
	if err != nil {
		return UsageSnapshot{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ai-usage-tray")

	client := c.httpClient
	if client == nil {
		client = &http.Client{Timeout: copilotTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("GitHub Copilot request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return UsageSnapshot{}, fmt.Errorf("GitHub Copilot API returned HTTP %d; check Copilot access or run 'gh auth login'", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("read GitHub Copilot response: %w", err)
	}
	return parseCopilotUserJSON(body, c.now())
}

func (c *Copilot) resolveToken(ctx context.Context) (string, error) {
	if c.getenv != nil {
		for _, k := range []string{"AI_USAGE_TRAY_COPILOT_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
			if tok := strings.TrimSpace(c.getenv(k)); tok != "" {
				return tok, nil
			}
		}
	}

	if c.configDir != nil {
		if dir, err := c.configDir(); err == nil && dir != "" {
			for _, name := range []string{"apps.json", "hosts.json"} {
				p := filepath.Join(dir, "github-copilot", name)
				if tok := readCopilotTokenFile(p); tok != "" {
					return tok, nil
				}
			}
		}
	}

	if c.findCLI != nil {
		if ghBin, ok := c.findCLI(); ok {
			tctx, cancel := context.WithTimeout(ctx, copilotGHTokenTimeout)
			defer cancel()
			cmd := exec.CommandContext(tctx, ghBin, "auth", "token")
			cmd.WaitDelay = 500 * time.Millisecond
			if out, err := cmd.Output(); err == nil {
				if tok := strings.TrimSpace(string(out)); tok != "" {
					return tok, nil
				}
			}
		}
	}

	return "", errors.New("GitHub Copilot token not found (run 'gh auth login' or set GH_TOKEN)")
}

func readCopilotTokenFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var entries map[string]struct {
		OAuthToken string `json:"oauth_token"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return ""
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	fallback := ""
	for _, k := range keys {
		tok := strings.TrimSpace(entries[k].OAuthToken)
		if tok == "" {
			continue
		}
		if strings.HasPrefix(k, "github.com") {
			return tok
		}
		if fallback == "" {
			fallback = tok
		}
	}
	return fallback
}

type copilotQuotaSnapshot struct {
	PercentRemaining float64 `json:"percent_remaining"`
	QuotaRemaining   float64 `json:"quota_remaining"`
	Remaining        float64 `json:"remaining"`
	Entitlement      float64 `json:"entitlement"`
	Unlimited        bool    `json:"unlimited"`
	HasQuota         *bool   `json:"has_quota"`
}

func parseCopilotUserJSON(data []byte, now time.Time) (UsageSnapshot, error) {
	var root struct {
		QuotaSnapshots struct {
			PremiumInteractions *copilotQuotaSnapshot `json:"premium_interactions"`
			Chat                *copilotQuotaSnapshot `json:"chat"`
			Completions         *copilotQuotaSnapshot `json:"completions"`
		} `json:"quota_snapshots"`
		QuotaResetDate    string `json:"quota_reset_date"`
		QuotaResetDateUTC string `json:"quota_reset_date_utc"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse GitHub Copilot response: %w", err)
	}

	resetDesc := ""
	if t, ok := parseISO8601(root.QuotaResetDateUTC); ok {
		resetDesc = FormatResetDuration(t, now)
	} else if ds := strings.TrimSpace(root.QuotaResetDate); ds != "" {
		if t, err := time.Parse("2006-01-02", ds); err == nil {
			resetDesc = FormatResetDuration(t.UTC(), now)
		}
	}

	ordered := []struct {
		label string
		snap  *copilotQuotaSnapshot
	}{
		{"Premium", root.QuotaSnapshots.PremiumInteractions},
		{"Chat", root.QuotaSnapshots.Chat},
		{"Completions", root.QuotaSnapshots.Completions},
	}

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, 3),
	}
	sawUnlimited := false

	for _, item := range ordered {
		q := item.snap
		if q == nil {
			continue
		}
		if q.Unlimited {
			sawUnlimited = true
			continue
		}
		// Skip quota buckets that are not granted on the current plan (e.g. Free-tier
		// premium_interactions reports has_quota: false, percent_remaining: 0.0).
		if q.HasQuota != nil && !*q.HasQuota {
			continue
		}
		if q.HasQuota == nil && q.Entitlement <= 0 && q.QuotaRemaining <= 0 {
			continue
		}

		used := clampPercent(100.0 - q.PercentRemaining)
		if q.PercentRemaining == 0 && q.Entitlement > 0 && q.Remaining > 0 {
			used = clampPercent((q.Entitlement - q.Remaining) / q.Entitlement * 100.0)
		}
		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            item.label,
			Used:             used,
			Total:            100.0,
			Unit:             "%",
			ResetDescription: resetDesc,
		})
	}

	if len(snap.Limits) == 0 {
		if sawUnlimited {
			snap.Limits = append(snap.Limits, UsageLimit{
				Label:            "Copilot",
				Used:             0,
				Total:            100.0,
				Unit:             "%",
				ResetDescription: "Unlimited",
			})
			return snap, nil
		}
		return UsageSnapshot{}, errors.New("GitHub Copilot returned no quota snapshots")
	}
	return snap, nil
}
