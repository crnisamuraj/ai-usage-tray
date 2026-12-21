package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	defaultGeminiLoadCodeAssistURL = "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist"
	defaultGeminiQuotaURL          = "https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuota"
	defaultGeminiTokenURL          = "https://oauth2.googleapis.com/token"
	geminiTimeout                  = 15 * time.Second

	envGeminiClientID     = "AI_USAGE_TRAY_GEMINI_CLIENT_ID"
	envGeminiClientSecret = "AI_USAGE_TRAY_GEMINI_CLIENT_SECRET"
)

// Gemini queries Google Cloud Code quota APIs using existing ~/.gemini/oauth_creds.json.
// No OAuth client secret is embedded; optional refresh uses env vars when configured.
type Gemini struct {
	httpClient        *http.Client
	credsPath         string
	loadCodeAssistURL string
	quotaURL          string
	tokenURL          string
	getenv            func(string) string
	now               func() time.Time
}

// NewGemini creates a Gemini provider using production endpoints and ~/.gemini/oauth_creds.json.
func NewGemini() *Gemini {
	home, _ := os.UserHomeDir()
	credsPath := ""
	if home != "" {
		credsPath = filepath.Join(home, ".gemini", "oauth_creds.json")
	}
	return &Gemini{
		httpClient:        &http.Client{Timeout: geminiTimeout},
		credsPath:         credsPath,
		loadCodeAssistURL: defaultGeminiLoadCodeAssistURL,
		quotaURL:          defaultGeminiQuotaURL,
		tokenURL:          defaultGeminiTokenURL,
		getenv:            os.Getenv,
		now:               time.Now,
	}
}

func (g *Gemini) ID() string   { return "gemini" }
func (g *Gemini) Name() string { return "Gemini" }

type geminiCreds struct {
	AccessToken  string
	RefreshToken string
	ExpiryDateMs int64
}

func (g *Gemini) Refresh(ctx context.Context) (UsageSnapshot, error) {
	creds, err := g.loadCreds()
	if err != nil {
		return UsageSnapshot{}, err
	}

	now := g.now()
	if creds.ExpiryDateMs > 0 && now.UnixMilli() > (creds.ExpiryDateMs-300_000) {
		clientID := strings.TrimSpace(g.getenv(envGeminiClientID))
		clientSecret := strings.TrimSpace(g.getenv(envGeminiClientSecret))
		if clientID != "" && clientSecret != "" && creds.RefreshToken != "" {
			refreshed, err := g.refreshToken(ctx, clientID, clientSecret, creds.RefreshToken)
			if err != nil {
				return UsageSnapshot{}, fmt.Errorf("Gemini token refresh failed: %w", err)
			}
			creds.AccessToken = refreshed
		} else {
			return UsageSnapshot{}, errors.New("Gemini OAuth token expired; re-authenticate with Gemini CLI or use Antigravity")
		}
	}

	projectID, consumerTierUnsupported := g.loadCodeAssist(ctx, creds.AccessToken)
	return g.fetchQuota(ctx, creds.AccessToken, projectID, consumerTierUnsupported, now)
}

func (g *Gemini) loadCreds() (geminiCreds, error) {
	if g.credsPath == "" {
		return geminiCreds{}, errors.New("Gemini credentials path unavailable")
	}
	data, err := os.ReadFile(g.credsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return geminiCreds{}, errors.New("Gemini credentials not found (~/.gemini/oauth_creds.json)")
		}
		return geminiCreds{}, fmt.Errorf("read Gemini credentials: %w", err)
	}
	var raw struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiryDate   float64 `json:"expiry_date"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return geminiCreds{}, fmt.Errorf("parse Gemini credentials: %w", err)
	}
	if strings.TrimSpace(raw.AccessToken) == "" {
		return geminiCreds{}, errors.New("Gemini credentials missing access_token")
	}
	return geminiCreds{
		AccessToken:  raw.AccessToken,
		RefreshToken: raw.RefreshToken,
		ExpiryDateMs: int64(raw.ExpiryDate),
	}, nil
}

func (g *Gemini) refreshToken(ctx context.Context, clientID, clientSecret, refreshToken string) (string, error) {
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	form.Set("refresh_token", refreshToken)
	form.Set("grant_type", "refresh_token")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken string  `json:"access_token"`
		ExpiresIn   float64 `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", fmt.Errorf("parse token response: %w", err)
	}
	if tokenResp.AccessToken == "" {
		return "", errors.New("token response missing access_token")
	}

	_ = g.updateCredsFile(tokenResp.AccessToken, tokenResp.ExpiresIn)
	return tokenResp.AccessToken, nil
}

func (g *Gemini) updateCredsFile(accessToken string, expiresIn float64) error {
	existing, err := os.ReadFile(g.credsPath)
	if err != nil {
		return err
	}
	var root map[string]any
	if err := json.Unmarshal(existing, &root); err != nil {
		return err
	}
	root["access_token"] = accessToken
	if expiresIn > 0 {
		root["expiry_date"] = float64(g.now().UnixMilli()) + expiresIn*1000
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(g.credsPath)
	tmp, err := os.CreateTemp(dir, ".oauth_creds-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, g.credsPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (g *Gemini) loadCodeAssist(ctx context.Context, accessToken string) (string, bool) {
	payload := map[string]any{
		"metadata": map[string]string{
			"ideType":    "IDE_UNSPECIFIED",
			"platform":   "PLATFORM_UNSPECIFIED",
			"pluginType": "GEMINI",
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", false
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.loadCodeAssistURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false
	}
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", false
	}
	return parseLoadCodeAssist(respBody)
}

func parseLoadCodeAssist(data []byte) (projectID string, consumerTierUnsupported bool) {
	var root struct {
		CloudAICompanionProject json.RawMessage `json:"cloudaicompanionProject"`
		IneligibleTiers         []struct {
			ReasonCode string `json:"reasonCode"`
		} `json:"ineligibleTiers"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return "", false
	}

	if len(root.CloudAICompanionProject) > 0 {
		var s string
		if err := json.Unmarshal(root.CloudAICompanionProject, &s); err == nil {
			projectID = strings.TrimSpace(s)
		} else {
			var obj struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(root.CloudAICompanionProject, &obj); err == nil {
				projectID = strings.TrimSpace(obj.ID)
			}
		}
	}

	for _, t := range root.IneligibleTiers {
		if t.ReasonCode == "UNSUPPORTED_CLIENT" {
			consumerTierUnsupported = true
			break
		}
	}
	return projectID, consumerTierUnsupported
}

func (g *Gemini) fetchQuota(ctx context.Context, accessToken, projectID string, consumerTierUnsupported bool, now time.Time) (UsageSnapshot, error) {
	payload := map[string]string{}
	if projectID != "" {
		payload["project"] = projectID
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return UsageSnapshot{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.quotaURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return UsageSnapshot{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("Gemini quota request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("read Gemini quota response: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return UsageSnapshot{}, errors.New("Gemini OAuth token rejected (HTTP 401); re-authenticate with Gemini CLI or use Antigravity")
	}
	if resp.StatusCode == http.StatusForbidden && consumerTierUnsupported {
		return UsageSnapshot{}, errors.New("Consumer Gemini CLI OAuth is no longer supported by Google; use the Antigravity (agy) provider instead")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return UsageSnapshot{}, fmt.Errorf("Gemini quota API returned HTTP %d", resp.StatusCode)
	}

	return parseGeminiQuota(respBody, now)
}

func parseGeminiQuota(data []byte, now time.Time) (UsageSnapshot, error) {
	var root struct {
		Buckets []struct {
			ModelID           string   `json:"modelId"`
			RemainingFraction *float64 `json:"remainingFraction"`
			ResetTime         string   `json:"resetTime"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse Gemini quota JSON: %w", err)
	}

	type limitInfo struct {
		usedPct   float64
		resetTime string
	}
	byModel := make(map[string]limitInfo)

	for _, b := range root.Buckets {
		modelID := strings.TrimSpace(b.ModelID)
		if modelID == "" || b.RemainingFraction == nil {
			continue
		}
		used := clampPercent((1.0 - *b.RemainingFraction) * 100.0)
		prev, exists := byModel[modelID]
		if !exists || used > prev.usedPct {
			byModel[modelID] = limitInfo{usedPct: used, resetTime: b.ResetTime}
		}
	}

	if len(byModel) == 0 {
		return UsageSnapshot{}, errors.New("Gemini returned no quota buckets")
	}

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, 2),
	}

	appendSummary := func(label, substr string) bool {
		matched := false
		var worst limitInfo
		for modelID, info := range byModel {
			if strings.Contains(strings.ToLower(modelID), substr) {
				if !matched || info.usedPct > worst.usedPct {
					worst = info
					matched = true
				}
			}
		}
		if !matched {
			return false
		}
		lim := UsageLimit{
			Label: label,
			Used:  worst.usedPct,
			Total: 100.0,
			Unit:  "%",
		}
		if t, ok := parseISO8601(worst.resetTime); ok {
			lim.ResetDescription = FormatResetDuration(t, now)
		}
		snap.Limits = append(snap.Limits, lim)
		return true
	}

	hasPro := appendSummary("Pro", "pro")
	hasFlash := appendSummary("Flash", "flash")

	if !hasPro && !hasFlash {
		keys := make([]string, 0, len(byModel))
		for k := range byModel {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			info := byModel[k]
			lim := UsageLimit{
				Label: k,
				Used:  info.usedPct,
				Total: 100.0,
				Unit:  "%",
			}
			if t, ok := parseISO8601(info.resetTime); ok {
				lim.ResetDescription = FormatResetDuration(t, now)
			}
			snap.Limits = append(snap.Limits, lim)
		}
	}

	return snap, nil
}
