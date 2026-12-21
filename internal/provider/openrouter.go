package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultOpenRouterKeyURL     = "https://openrouter.ai/api/v1/key"
	defaultOpenRouterCreditsURL = "https://openrouter.ai/api/v1/credits"
	openRouterTimeout           = 15 * time.Second
)

// OpenRouter queries OpenRouter's /api/v1/key and (best-effort) /api/v1/credits endpoints.
type OpenRouter struct {
	httpClient  *http.Client
	keyURL      string
	creditsURL  string
	keyFilePath func() string
	getenv      func(string) string
	now         func() time.Time
}

// NewOpenRouter creates an OpenRouter provider using default env/file key discovery.
func NewOpenRouter() *OpenRouter {
	return &OpenRouter{
		httpClient: &http.Client{Timeout: openRouterTimeout},
		keyURL:     defaultOpenRouterKeyURL,
		creditsURL: defaultOpenRouterCreditsURL,
		keyFilePath: func() string {
			dir, err := os.UserConfigDir()
			if err != nil {
				return ""
			}
			return filepath.Join(dir, "ai-usage-tray", "openrouter.key")
		},
		getenv: os.Getenv,
		now:    time.Now,
	}
}

func (o *OpenRouter) ID() string   { return "openrouter" }
func (o *OpenRouter) Name() string { return "OpenRouter" }

func (o *OpenRouter) Refresh(ctx context.Context) (UsageSnapshot, error) {
	apiKey, err := o.resolveAPIKey()
	if err != nil {
		return UsageSnapshot{}, err
	}

	client := o.httpClient
	if client == nil {
		client = &http.Client{Timeout: openRouterTimeout}
	}

	keyBody, status, err := doOpenRouterGET(ctx, client, o.keyURL, apiKey)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("OpenRouter key request failed: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return UsageSnapshot{}, fmt.Errorf("OpenRouter API key rejected (HTTP %d)", status)
	}
	if status != http.StatusOK {
		return UsageSnapshot{}, fmt.Errorf("OpenRouter key API returned HTTP %d", status)
	}

	// /api/v1/credits requires an admin/management key; non-200 responses are non-fatal.
	var creditsBody []byte
	if o.creditsURL != "" {
		if cb, cStatus, cErr := doOpenRouterGET(ctx, client, o.creditsURL, apiKey); cErr == nil && cStatus == http.StatusOK {
			creditsBody = cb
		}
	}

	return parseOpenRouterUsage(keyBody, creditsBody, o.now())
}

func (o *OpenRouter) resolveAPIKey() (string, error) {
	if o.getenv != nil {
		for _, k := range []string{"AI_USAGE_TRAY_OPENROUTER_API_KEY", "OPENROUTER_API_KEY"} {
			if val := strings.TrimSpace(o.getenv(k)); val != "" {
				return val, nil
			}
		}
	}
	if o.keyFilePath != nil {
		if p := o.keyFilePath(); p != "" {
			if data, err := os.ReadFile(p); err == nil {
				line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
				if line != "" {
					return line, nil
				}
			}
		}
	}
	return "", errors.New("OpenRouter API key not set (set OPENROUTER_API_KEY or ~/.config/ai-usage-tray/openrouter.key)")
}

func doOpenRouterGET(ctx context.Context, client *http.Client, targetURL, apiKey string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func parseOpenRouterUsage(keyBody, creditsBody []byte, now time.Time) (UsageSnapshot, error) {
	var keyResp struct {
		Data struct {
			Limit          *float64 `json:"limit"`
			LimitRemaining *float64 `json:"limit_remaining"`
			LimitReset     string   `json:"limit_reset"`
			Usage          float64  `json:"usage"`
			UsageDaily     float64  `json:"usage_daily"`
			UsageWeekly    float64  `json:"usage_weekly"`
			UsageMonthly   float64  `json:"usage_monthly"`
		} `json:"data"`
	}
	if err := json.Unmarshal(keyBody, &keyResp); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse OpenRouter key response: %w", err)
	}

	d := keyResp.Data
	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, 2),
	}

	if d.Limit != nil && *d.Limit > 0 {
		limitVal := *d.Limit
		var usedUSD float64
		if d.LimitRemaining != nil {
			usedUSD = limitVal - *d.LimitRemaining
		} else {
			switch strings.ToLower(strings.TrimSpace(d.LimitReset)) {
			case "daily":
				usedUSD = d.UsageDaily
			case "weekly":
				usedUSD = d.UsageWeekly
			case "monthly":
				usedUSD = d.UsageMonthly
			default:
				usedUSD = d.Usage
			}
		}
		if usedUSD < 0 {
			usedUSD = 0
		}
		if usedUSD > limitVal {
			usedUSD = limitVal
		}

		label := "Key Limit"
		resetDesc := fmt.Sprintf("$%.2f / $%.2f", usedUSD, limitVal)
		nowUTC := now.UTC()
		switch strings.ToLower(strings.TrimSpace(d.LimitReset)) {
		case "daily":
			label = "Key (Daily)"
			nextDay := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day()+1, 0, 0, 0, 0, time.UTC)
			resetDesc = FormatResetDuration(nextDay, now)
		case "weekly":
			label = "Key (Weekly)"
			daysUntilMon := (int(time.Monday) - int(nowUTC.Weekday()) + 7) % 7
			if daysUntilMon == 0 {
				daysUntilMon = 7
			}
			nextMon := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day()+daysUntilMon, 0, 0, 0, 0, time.UTC)
			resetDesc = FormatResetDuration(nextMon, now)
		case "monthly":
			label = "Key (Monthly)"
			nextMonth := time.Date(nowUTC.Year(), nowUTC.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			resetDesc = FormatResetDuration(nextMonth, now)
		}

		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            label,
			Used:             usedUSD,
			Total:            limitVal,
			Unit:             "USD",
			ResetDescription: resetDesc,
		})
	}

	if len(creditsBody) > 0 {
		var creditsResp struct {
			Data struct {
				TotalCredits float64 `json:"total_credits"`
				TotalUsage   float64 `json:"total_usage"`
			} `json:"data"`
		}
		if err := json.Unmarshal(creditsBody, &creditsResp); err == nil && creditsResp.Data.TotalCredits > 0 {
			total := creditsResp.Data.TotalCredits
			used := creditsResp.Data.TotalUsage
			if used < 0 {
				used = 0
			}
			if used > total {
				used = total
			}
			snap.Limits = append(snap.Limits, UsageLimit{
				Label:            "Credits",
				Used:             used,
				Total:            total,
				Unit:             "USD",
				ResetDescription: fmt.Sprintf("$%.2f / $%.2f", creditsResp.Data.TotalUsage, total),
			})
		}
	}

	if len(snap.Limits) == 0 {
		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            "Spend",
			Used:             0,
			Total:            100.0,
			Unit:             "%",
			ResetDescription: fmt.Sprintf("$%.2f today · $%.2f month", d.UsageDaily, d.UsageMonthly),
		})
	}

	return snap, nil
}
