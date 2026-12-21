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
	defaultDeepSeekBalanceURL = "https://api.deepseek.com/user/balance"
	deepSeekTimeout           = 15 * time.Second
)

// DeepSeek queries DeepSeek's /user/balance endpoint.
type DeepSeek struct {
	httpClient  *http.Client
	balanceURL  string
	keyFilePath func() string
	getenv      func(string) string
	now         func() time.Time
}

// NewDeepSeek creates a DeepSeek provider using default env/file key discovery.
func NewDeepSeek() *DeepSeek {
	return &DeepSeek{
		httpClient:  &http.Client{Timeout: deepSeekTimeout},
		balanceURL:  defaultDeepSeekBalanceURL,
		keyFilePath: defaultKeyFile("deepseek.key"),
		getenv:      os.Getenv,
		now:         time.Now,
	}
}

func (d *DeepSeek) ID() string   { return "deepseek" }
func (d *DeepSeek) Name() string { return "DeepSeek" }

func (d *DeepSeek) Refresh(ctx context.Context) (UsageSnapshot, error) {
	apiKey := resolveSecret(d.getenv, []string{"AI_USAGE_TRAY_DEEPSEEK_API_KEY", "DEEPSEEK_API_KEY"}, d.keyFilePath)
	if apiKey == "" {
		return UsageSnapshot{}, errors.New("DeepSeek API key not set (set DEEPSEEK_API_KEY or ~/.config/ai-usage-tray/deepseek.key)")
	}

	client := d.httpClient
	if client == nil {
		client = &http.Client{Timeout: deepSeekTimeout}
	}

	body, status, err := doJSONRequest(ctx, client, http.MethodGet, d.balanceURL, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	}, nil)
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("DeepSeek balance request failed: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return UsageSnapshot{}, fmt.Errorf("DeepSeek API key rejected (HTTP %d)", status)
	}
	if status == http.StatusPaymentRequired {
		return UsageSnapshot{}, fmt.Errorf("DeepSeek insufficient balance (HTTP %d)", status)
	}
	if status != http.StatusOK {
		return UsageSnapshot{}, fmt.Errorf("DeepSeek balance API returned HTTP %d", status)
	}

	budget := parsePositiveFloatEnv(d.getenv, "AI_USAGE_TRAY_DEEPSEEK_BUDGET")
	return parseDeepSeekBalance(body, budget, d.now())
}

func parseDeepSeekBalance(body []byte, budget float64, now time.Time) (UsageSnapshot, error) {
	var resp struct {
		IsAvailable  bool `json:"is_available"`
		BalanceInfos []struct {
			Currency        string          `json:"currency"`
			TotalBalance    json.RawMessage `json:"total_balance"`
			GrantedBalance  json.RawMessage `json:"granted_balance"`
			ToppedUpBalance json.RawMessage `json:"topped_up_balance"`
		} `json:"balance_infos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse DeepSeek balance response: %w", err)
	}

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, len(resp.BalanceInfos)),
	}

	if len(resp.BalanceInfos) == 0 {
		if !resp.IsAvailable {
			snap.Limits = append(snap.Limits, UsageLimit{
				Label:            "Balance",
				Used:             100,
				Total:            100,
				Unit:             "%",
				ResetDescription: "Unavailable / $0.00",
			})
			return snap, nil
		}
		return UsageSnapshot{}, errors.New("DeepSeek balance response contained no balance_infos")
	}

	infos := slices.Clone(resp.BalanceInfos)
	slices.SortStableFunc(infos, func(a, b struct {
		Currency        string          `json:"currency"`
		TotalBalance    json.RawMessage `json:"total_balance"`
		GrantedBalance  json.RawMessage `json:"granted_balance"`
		ToppedUpBalance json.RawMessage `json:"topped_up_balance"`
	}) int {
		ca := strings.ToUpper(strings.TrimSpace(a.Currency))
		cb := strings.ToUpper(strings.TrimSpace(b.Currency))
		if ca == cb {
			return 0
		}
		if ca == "USD" {
			return -1
		}
		if cb == "USD" {
			return 1
		}
		return strings.Compare(ca, cb)
	})

	for _, info := range infos {
		cur := strings.ToUpper(strings.TrimSpace(info.Currency))
		if cur == "" {
			cur = "USD"
		}
		total, err := parseFlexFloat(info.TotalBalance)
		if err != nil {
			return UsageSnapshot{}, fmt.Errorf("parse DeepSeek total_balance: %w", err)
		}
		granted, err := parseFlexFloat(info.GrantedBalance)
		if err != nil {
			return UsageSnapshot{}, fmt.Errorf("parse DeepSeek granted_balance: %w", err)
		}
		toppedUp, err := parseFlexFloat(info.ToppedUpBalance)
		if err != nil {
			return UsageSnapshot{}, fmt.Errorf("parse DeepSeek topped_up_balance: %w", err)
		}

		sym := currencyPrefix(cur)
		label := "Balance"
		if len(infos) > 1 {
			label = fmt.Sprintf("Balance (%s)", cur)
		}

		var detail string
		if toppedUp > 0 && granted > 0 {
			detail = fmt.Sprintf("%s%.2f left (%s%.2f top-up · %s%.2f grant)", sym, total, sym, toppedUp, sym, granted)
		} else {
			detail = fmt.Sprintf("%s%.2f left", sym, total)
		}
		if !resp.IsAvailable {
			detail += " (unavailable)"
		}

		var used, limitTotal float64
		unit := "%"
		if budget > 0 {
			used = budget - total
			if used < 0 {
				used = 0
			}
			if used > budget {
				used = budget
			}
			limitTotal = budget
			unit = cur
		} else if !resp.IsAvailable || total <= 0 {
			used = 100
			limitTotal = 100
		} else {
			used = 0
			limitTotal = 100
		}

		snap.Limits = append(snap.Limits, UsageLimit{
			Label:            label,
			Used:             used,
			Total:            limitTotal,
			Unit:             unit,
			ResetDescription: detail,
		})
	}

	return snap, nil
}

func currencyPrefix(cur string) string {
	switch cur {
	case "USD":
		return "$"
	case "CNY":
		return "¥"
	default:
		return cur + " "
	}
}
