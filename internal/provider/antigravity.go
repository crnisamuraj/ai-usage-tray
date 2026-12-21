package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

const antigravityTimeout = 15 * time.Second

// Antigravity fetches usage quotas from `agy usage --json`.
type Antigravity struct {
	findCLI func() (string, bool)
	now     func() time.Time
}

// NewAntigravity creates an Antigravity provider using the default CLI discovery.
func NewAntigravity() *Antigravity {
	return &Antigravity{
		findCLI: func() (string, bool) {
			return FindCLI("agy", "~/.gemini/antigravity-cli/bin", "/usr/lib/antigravity-cli")
		},
		now: time.Now,
	}
}

func (a *Antigravity) ID() string   { return "antigravity" }
func (a *Antigravity) Name() string { return "Antigravity" }

func (a *Antigravity) Refresh(ctx context.Context) (UsageSnapshot, error) {
	bin, ok := a.findCLI()
	if !ok {
		return UsageSnapshot{}, errors.New("agy CLI not found")
	}

	tctx, cancel := context.WithTimeout(ctx, antigravityTimeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, bin, "usage", "--json")
	cmd.WaitDelay = 500 * time.Millisecond
	stderr := &boundedBuffer{max: 4096}
	cmd.Stderr = stderr

	out, err := cmd.Output()
	if err != nil {
		if tctx.Err() != nil {
			return UsageSnapshot{}, fmt.Errorf("agy timed out: %w", tctx.Err())
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return UsageSnapshot{}, fmt.Errorf("agy usage failed: %s", truncateDiag(msg))
		}
		return UsageSnapshot{}, fmt.Errorf("agy usage failed: %w", err)
	}
	return parseAntigravityJSON(out, a.now())
}

type agyUsageResponse struct {
	Command struct {
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					Name              string   `json:"name"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
					Disabled          bool     `json:"disabled"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func parseAntigravityJSON(data []byte, now time.Time) (UsageSnapshot, error) {
	var parsed agyUsageResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse agy usage JSON: %w", err)
	}

	groups := parsed.Command.Data.Groups
	if len(groups) == 0 {
		return UsageSnapshot{}, errors.New("agy usage response contains no groups")
	}

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, len(groups)*2),
	}

	for _, g := range groups {
		groupShort := shortenAgyGroup(g.Name)

		type rankedLimit struct {
			rank  int
			limit UsageLimit
		}
		ranked := make([]rankedLimit, 0, len(g.Buckets))

		for _, b := range g.Buckets {
			if b.Disabled || b.RemainingFraction == nil {
				continue
			}
			used := clampPercent((1.0 - *b.RemainingFraction) * 100.0)
			lim := UsageLimit{
				Label: agyWindowLabel(groupShort, b.Window, b.Name),
				Used:  used,
				Total: 100.0,
				Unit:  "%",
			}
			if t, ok := parseISO8601(b.ResetTime); ok {
				lim.ResetDescription = FormatResetDuration(t, now)
			}
			ranked = append(ranked, rankedLimit{
				rank:  agyWindowRank(b.Window),
				limit: lim,
			})
		}

		sort.SliceStable(ranked, func(i, j int) bool {
			return ranked[i].rank < ranked[j].rank
		})
		for _, r := range ranked {
			snap.Limits = append(snap.Limits, r.limit)
		}
	}

	if len(snap.Limits) == 0 {
		return UsageSnapshot{}, errors.New("agy returned no active quota buckets")
	}
	return snap, nil
}

func shortenAgyGroup(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(lower, "gemini"):
		return "Gemini"
	case strings.Contains(lower, "claude") && strings.Contains(lower, "gpt"):
		return "Claude/GPT"
	case strings.Contains(lower, "claude"):
		return "Claude"
	default:
		return strings.TrimSpace(raw)
	}
}

func agyWindowRank(window string) int {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "5h", "session":
		return 0
	case "weekly":
		return 1
	default:
		return 2
	}
}

func agyWindowLabel(groupShort, window, bucketName string) string {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "5h":
		return fmt.Sprintf("%s (5h)", groupShort)
	case "weekly":
		return fmt.Sprintf("%s (Weekly)", groupShort)
	default:
		if bn := strings.TrimSpace(bucketName); bn != "" {
			return fmt.Sprintf("%s (%s)", groupShort, bn)
		}
		return groupShort
	}
}
