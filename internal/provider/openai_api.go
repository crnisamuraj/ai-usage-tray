package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultOpenAICostsURL = "https://api.openai.com/v1/organization/costs"
	openAIAPITimeout      = 15 * time.Second
	openAIAPIMaxPages     = 5
)

// OpenAIAPI queries OpenAI's Admin API /v1/organization/costs endpoint.
type OpenAIAPI struct {
	httpClient  *http.Client
	costsURL    string
	keyFilePath func() string
	getenv      func(string) string
	now         func() time.Time
}

// NewOpenAIAPI creates an OpenAI API spend provider using default env/file key discovery.
func NewOpenAIAPI() *OpenAIAPI {
	return &OpenAIAPI{
		httpClient:  &http.Client{Timeout: openAIAPITimeout},
		costsURL:    defaultOpenAICostsURL,
		keyFilePath: defaultKeyFile("openai-admin.key"),
		getenv:      os.Getenv,
		now:         time.Now,
	}
}

func (o *OpenAIAPI) ID() string   { return "openai-api" }
func (o *OpenAIAPI) Name() string { return "OpenAI API" }

func (o *OpenAIAPI) Refresh(ctx context.Context) (UsageSnapshot, error) {
	adminKey := resolveSecret(o.getenv, []string{"AI_USAGE_TRAY_OPENAI_ADMIN_KEY", "OPENAI_ADMIN_KEY"}, o.keyFilePath)
	if adminKey == "" {
		return UsageSnapshot{}, errors.New("OpenAI Admin API key not set (set OPENAI_ADMIN_KEY or ~/.config/ai-usage-tray/openai-admin.key)")
	}

	client := o.httpClient
	if client == nil {
		client = &http.Client{Timeout: openAIAPITimeout}
	}

	now := o.now()
	nowUTC := now.UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	tomorrowStart := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day()+1, 0, 0, 0, 0, time.UTC)
	todayDate := nowUTC.Format("2006-01-02")

	base, err := url.Parse(o.costsURL)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("invalid OpenAI costs URL: %w", err)
	}

	var monthUSD, todayUSD float64
	page := ""
	headers := map[string]string{
		"Authorization": "Bearer " + adminKey,
		"Accept":        "application/json",
	}

	for range openAIAPIMaxPages {
		q := base.Query()
		q.Set("start_time", strconv.FormatInt(monthStart.Unix(), 10))
		q.Set("end_time", strconv.FormatInt(tomorrowStart.Unix(), 10))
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
			return UsageSnapshot{}, fmt.Errorf("OpenAI costs request failed: %w", err)
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return UsageSnapshot{}, fmt.Errorf("OpenAI Admin API key rejected (HTTP %d; requires an Organization Admin key)", status)
		}
		if status != http.StatusOK {
			return UsageSnapshot{}, fmt.Errorf("OpenAI costs API returned HTTP %d", status)
		}

		pMonth, pToday, hasMore, nextPage, err := parseOpenAICostsPage(body, todayDate)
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

	budgetUSD := parsePositiveFloatEnv(o.getenv, "AI_USAGE_TRAY_OPENAI_BUDGET_USD")
	return buildSpendSnapshot(monthUSD, todayUSD, budgetUSD, now), nil
}

func parseOpenAICostsPage(body []byte, todayDate string) (monthUSD, todayUSD float64, hasMore bool, nextPage string, err error) {
	var resp struct {
		Data []struct {
			StartTime int64 `json:"start_time"`
			Results   []struct {
				Amount struct {
					Value json.RawMessage `json:"value"`
				} `json:"amount"`
			} `json:"results"`
		} `json:"data"`
		HasMore  bool    `json:"has_more"`
		NextPage *string `json:"next_page"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0, 0, false, "", fmt.Errorf("parse OpenAI costs response: %w", err)
	}

	for _, bucket := range resp.Data {
		var bucketUSD float64
		for _, res := range bucket.Results {
			usd, err := parseFlexFloat(res.Amount.Value)
			if err != nil {
				return 0, 0, false, "", fmt.Errorf("parse OpenAI cost value: %w", err)
			}
			// OpenAI organization/costs returns amounts directly in USD.
			bucketUSD += usd
		}
		monthUSD += bucketUSD
		if bucket.StartTime > 0 && time.Unix(bucket.StartTime, 0).UTC().Format("2006-01-02") == todayDate {
			todayUSD += bucketUSD
		}
	}

	if resp.HasMore && resp.NextPage != nil {
		nextPage = strings.TrimSpace(*resp.NextPage)
		hasMore = nextPage != ""
	}
	return monthUSD, todayUSD, hasMore, nextPage, nil
}
