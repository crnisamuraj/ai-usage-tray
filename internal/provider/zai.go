package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	defaultZaiBaseURL = "https://api.z.ai"
	zaiQuotaPath      = "/api/monitor/usage/quota/limit"
	zaiTimeout        = 15 * time.Second
)

// Zai queries Z.ai / GLM Coding Plan quota limits.
type Zai struct {
	httpClient  *http.Client
	baseURL     string
	keyFilePath func() string
	getenv      func(string) string
	now         func() time.Time
}

// NewZai creates a Z.ai / GLM provider using default env/file key discovery.
func NewZai() *Zai {
	return &Zai{
		httpClient:  &http.Client{Timeout: zaiTimeout},
		baseURL:     defaultZaiBaseURL,
		keyFilePath: defaultKeyFile("zai.key"),
		getenv:      os.Getenv,
		now:         time.Now,
	}
}

func (z *Zai) ID() string   { return "zai" }
func (z *Zai) Name() string { return "Z.ai / GLM" }

func (z *Zai) Refresh(ctx context.Context) (UsageSnapshot, error) {
	apiKey := resolveSecret(z.getenv, []string{"AI_USAGE_TRAY_ZAI_API_KEY", "ZAI_API_KEY", "ZHIPU_API_KEY"}, z.keyFilePath)
	if apiKey == "" {
		return UsageSnapshot{}, errors.New("Z.ai API key not set (set ZAI_API_KEY, ZHIPU_API_KEY, or ~/.config/ai-usage-tray/zai.key)")
	}

	baseURL := strings.TrimRight(strings.TrimSpace(z.baseURL), "/")
	if z.getenv != nil {
		if override := strings.TrimRight(strings.TrimSpace(z.getenv("AI_USAGE_TRAY_ZAI_BASE_URL")), "/"); override != "" {
			baseURL = override
		}
	}
	if baseURL == "" {
		baseURL = defaultZaiBaseURL
	}

	client := z.httpClient
	if client == nil {
		client = &http.Client{Timeout: zaiTimeout}
	}

	body, status, err := doJSONRequest(ctx, client, http.MethodGet, baseURL+zaiQuotaPath, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	}, nil)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("Z.ai quota request failed: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return UsageSnapshot{}, fmt.Errorf("Z.ai API key rejected (HTTP %d)", status)
	}
	if status != http.StatusOK {
		return UsageSnapshot{}, fmt.Errorf("Z.ai quota API returned HTTP %d", status)
	}

	return parseZaiQuota(body, z.now())
}

type zaiLimitEntry struct {
	Type          string   `json:"type"`
	Unit          int      `json:"unit"`
	Number        int      `json:"number"`
	Usage         float64  `json:"usage"`
	CurrentValue  float64  `json:"currentValue"`
	Percentage    *float64 `json:"percentage"`
	NextResetTime int64    `json:"nextResetTime"`
	ResetTime     int64    `json:"resetTime"`
}

func parseZaiQuota(body []byte, now time.Time) (UsageSnapshot, error) {
	var resp struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Success *bool  `json:"success"`
		Data    struct {
			Limits []zaiLimitEntry `json:"limits"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse Z.ai quota response: %w", err)
	}
	if (resp.Code != 0 && resp.Code != 200) || (resp.Success != nil && !*resp.Success) {
		msg := strings.TrimSpace(resp.Msg)
		if msg == "" {
			msg = "request failed"
		}
		return UsageSnapshot{}, fmt.Errorf("Z.ai quota API error (code %d): %s", resp.Code, msg)
	}

	if len(resp.Data.Limits) == 0 {
		return UsageSnapshot{}, errors.New("Z.ai quota response contained no limits")
	}

	entries := slices.Clone(resp.Data.Limits)
	slices.SortStableFunc(entries, func(a, b zaiLimitEntry) int {
		pa := zaiLimitPriority(a)
		pb := zaiLimitPriority(b)
		if pa < pb {
			return -1
		}
		if pa > pb {
			return 1
		}
		return 0
	})

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, len(entries)),
	}
	for _, lim := range entries {
		var pct float64
		switch {
		case lim.Percentage != nil:
			pct = clampPercent(*lim.Percentage)
		case lim.Usage > 0:
			pct = clampPercent((lim.CurrentValue / lim.Usage) * 100.0)
		default:
			continue
		}

		resetMs := lim.NextResetTime
		if resetMs <= 0 {
			resetMs = lim.ResetTime
		}
		var resetDesc string
		if resetMs > 0 {
			resetDesc = FormatResetDuration(time.UnixMilli(resetMs), now)
		}

		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            zaiLimitLabel(lim),
			Used:             pct,
			Total:            100.0,
			Unit:             "%",
			ResetDescription: resetDesc,
		})
	}

	if len(snap.Limits) == 0 {
		return UsageSnapshot{}, errors.New("Z.ai quota response contained no usable limits")
	}
	return snap, nil
}

func zaiLimitPriority(lim zaiLimitEntry) int {
	switch strings.ToUpper(strings.TrimSpace(lim.Type)) {
	case "TOKENS_LIMIT":
		switch lim.Unit {
		case 3:
			return 1
		case 6:
			return 2
		default:
			return 3
		}
	case "TIME_LIMIT":
		return 4
	default:
		return 5
	}
}

func zaiLimitLabel(lim zaiLimitEntry) string {
	switch strings.ToUpper(strings.TrimSpace(lim.Type)) {
	case "TOKENS_LIMIT":
		switch lim.Unit {
		case 3:
			if lim.Number > 0 {
				return fmt.Sprintf("%dh Tokens", lim.Number)
			}
			return "5h Tokens"
		case 6:
			if lim.Number > 1 {
				return fmt.Sprintf("%dw Tokens", lim.Number)
			}
			return "Weekly Tokens"
		case 5:
			if lim.Number > 1 {
				return fmt.Sprintf("%dmo Tokens", lim.Number)
			}
			return "Monthly Tokens"
		default:
			return "Tokens"
		}
	case "TIME_LIMIT":
		if lim.Unit == 5 {
			return "Monthly Tools"
		}
		return "Tool Quota"
	default:
		return "Quota"
	}
}
