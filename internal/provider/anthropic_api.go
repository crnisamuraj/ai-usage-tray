package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultAnthropicCostReportURL = "https://api.anthropic.com/v1/organizations/cost_report"
	anthropicAPIVersion           = "2023-06-01"
	anthropicAPITimeout           = 15 * time.Second
	anthropicAPIMaxPages          = 5
)

// AnthropicAPI queries Anthropic's Admin API /v1/organizations/cost_report endpoint.
type AnthropicAPI struct {
	httpClient  *http.Client
	reportURL   string
	keyFilePath func() string
	getenv      func(string) string
	now         func() time.Time
}

// NewAnthropicAPI creates an Anthropic API spend provider using default env/file key discovery.
func NewAnthropicAPI() *AnthropicAPI {
	return &AnthropicAPI{
		httpClient:  &http.Client{Timeout: anthropicAPITimeout},
		reportURL:   defaultAnthropicCostReportURL,
		keyFilePath: defaultKeyFile("anthropic-admin.key"),
		getenv:      os.Getenv,
		now:         time.Now,
	}
}

func (a *AnthropicAPI) ID() string   { return "anthropic-api" }
func (a *AnthropicAPI) Name() string { return "Anthropic API" }

func (a *AnthropicAPI) Refresh(ctx context.Context) (UsageSnapshot, error) {
	adminKey := resolveSecret(a.getenv, []string{"AI_USAGE_TRAY_ANTHROPIC_ADMIN_KEY", "ANTHROPIC_ADMIN_KEY"}, a.keyFilePath)
	if adminKey == "" {
		return UsageSnapshot{}, errors.New("Anthropic Admin API key not set (set ANTHROPIC_ADMIN_KEY or ~/.config/ai-usage-tray/anthropic-admin.key)")
	}

	client := a.httpClient
	if client == nil {
		client = &http.Client{Timeout: anthropicAPITimeout}
	}

	now := a.now()
	nowUTC := now.UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	tomorrowStart := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day()+1, 0, 0, 0, 0, time.UTC)
	todayDate := nowUTC.Format("2006-01-02")

	base, err := url.Parse(a.reportURL)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("invalid Anthropic cost report URL: %w", err)
	}

	var monthUSD, todayUSD float64
	page := ""
	headers := map[string]string{
		"x-api-key":         adminKey,
		"anthropic-version": anthropicAPIVersion,
		"Accept":            "application/json",
	}

	for range anthropicAPIMaxPages {
		q := base.Query()
		q.Set("starting_at", monthStart.Format(time.RFC3339))
		q.Set("ending_at", tomorrowStart.Format(time.RFC3339))
		q.Set("bucket_width", "1d")
		q.Set("limit", "31")
		if page != "" {
			q.Set("page", page)
		} else {
			q.Del("page")
		}
		target := *base
		target.RawQuery = q.Encode()

		body, status, err := doJSONRequest(ctx, client, http.MethodGet, target.String(), headers, nil)
		if err != nil {
			return UsageSnapshot{}, fmt.Errorf("Anthropic cost report request failed: %w", err)
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return UsageSnapshot{}, fmt.Errorf("Anthropic Admin API key rejected (HTTP %d; requires an Admin key starting with sk-ant-admin)", status)
		}
		if status != http.StatusOK {
			return UsageSnapshot{}, fmt.Errorf("Anthropic cost report API returned HTTP %d", status)
		}

		pMonth, pToday, hasMore, nextPage, err := parseAnthropicCostReportPage(body, todayDate)
		if err != nil {
			return UsageSnapshot{}, err
		}
		monthUSD += pMonth
		todayUSD += pToday
		if !hasMore || nextPage == "" {
			break
		}
		page = nextPage
	}

	budgetUSD := parsePositiveFloatEnv(a.getenv, "AI_USAGE_TRAY_ANTHROPIC_BUDGET_USD")
	return buildSpendSnapshot(monthUSD, todayUSD, budgetUSD, now), nil
}

func parseAnthropicCostReportPage(body []byte, todayDate string) (monthUSD, todayUSD float64, hasMore bool, nextPage string, err error) {
	var resp struct {
		Data []struct {
			StartingAt string `json:"starting_at"`
			Results    []struct {
				Amount json.RawMessage `json:"amount"`
			} `json:"results"`
		} `json:"data"`
		HasMore  bool    `json:"has_more"`
		NextPage *string `json:"next_page"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0, 0, false, "", fmt.Errorf("parse Anthropic cost report: %w", err)
	}

	for _, bucket := range resp.Data {
		var bucketUSD float64
		for _, res := range bucket.Results {
			cents, err := parseFlexFloat(res.Amount)
			if err != nil {
				return 0, 0, false, "", fmt.Errorf("parse Anthropic cost amount: %w", err)
			}
			// Anthropic cost_report returns decimal strings measured in USD cents (lowest currency unit).
			bucketUSD += cents / 100.0
		}
		monthUSD += bucketUSD
		if t, ok := parseISO8601(bucket.StartingAt); ok && t.UTC().Format("2006-01-02") == todayDate {
			todayUSD += bucketUSD
		}
	}

	if resp.HasMore && resp.NextPage != nil {
		nextPage = strings.TrimSpace(*resp.NextPage)
		hasMore = nextPage != ""
	}
	return monthUSD, todayUSD, hasMore, nextPage, nil
}

func buildSpendSnapshot(monthUSD, todayUSD, budgetUSD float64, now time.Time) UsageSnapshot {
	if budgetUSD > 0 {
		used := monthUSD
		if used < 0 {
			used = 0
		}
		if used > budgetUSD {
			used = budgetUSD
		}
		return UsageSnapshot{
			Timestamp: now,
			Limits: []UsageLimit{{
				Label:            "Monthly Spend",
				Used:             used,
				Total:            budgetUSD,
				Unit:             "USD",
				ResetDescription: fmt.Sprintf("$%.2f / $%.2f · $%.2f today", monthUSD, budgetUSD, todayUSD),
			}},
		}
	}
	return UsageSnapshot{
		Timestamp: now,
		Limits: []UsageLimit{{
			Label:            "Monthly Spend",
			Used:             0,
			Total:            100.0,
			Unit:             "%",
			ResetDescription: fmt.Sprintf("$%.2f month · $%.2f today", monthUSD, todayUSD),
		}},
	}
}
