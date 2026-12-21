package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const codexTimeout = 15 * time.Second

// Codex fetches rate limits from `codex app-server` over line-delimited JSON-RPC.
type Codex struct {
	findCLI func() (string, bool)
	now     func() time.Time
}

// NewCodex creates a Codex provider using the default CLI discovery.
func NewCodex() *Codex {
	return &Codex{
		findCLI: func() (string, bool) { return FindCLI("codex") },
		now:     time.Now,
	}
}

func (c *Codex) ID() string   { return "codex" }
func (c *Codex) Name() string { return "Codex" }

func (c *Codex) Refresh(ctx context.Context) (UsageSnapshot, error) {
	bin, ok := c.findCLI()
	if !ok {
		return UsageSnapshot{}, errors.New("codex CLI not found")
	}

	tctx, cancel := context.WithTimeout(ctx, codexTimeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, bin, "-s", "read-only", "-a", "never", "app-server")
	cmd.WaitDelay = 500 * time.Millisecond

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("open codex stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return UsageSnapshot{}, fmt.Errorf("open codex stdout: %w", err)
	}
	stderr := &boundedBuffer{max: 4096}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return UsageSnapshot{}, fmt.Errorf("start codex app-server: %w", err)
	}

	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	writeMsg := func(v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		data = append(data, '\n')
		_, err = stdin.Write(data)
		return err
	}

	initReq := map[string]any{
		"id":     1,
		"method": "initialize",
		"params": map[string]any{
			"clientInfo": map[string]any{
				"name":    "ai-usage-tray",
				"version": "0.1.0",
			},
		},
	}
	if err := writeMsg(initReq); err != nil {
		return UsageSnapshot{}, fmt.Errorf("send codex initialize: %w", err)
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg codexRPCMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.ID == nil {
			continue
		}
		if msg.Error != nil {
			errMsg := strings.TrimSpace(msg.Error.Message)
			if errMsg == "" {
				errMsg = fmt.Sprintf("code %d", msg.Error.Code)
			}
			return UsageSnapshot{}, fmt.Errorf("codex RPC error: %s", errMsg)
		}

		switch *msg.ID {
		case 1:
			if err := writeMsg(map[string]any{"method": "initialized"}); err != nil {
				return UsageSnapshot{}, fmt.Errorf("send codex initialized: %w", err)
			}
			if err := writeMsg(map[string]any{"id": 2, "method": "account/rateLimits/read"}); err != nil {
				return UsageSnapshot{}, fmt.Errorf("send codex rateLimits/read: %w", err)
			}
		case 2:
			snap, err := parseCodexRateLimits(msg.Result, c.now())
			if err != nil {
				return UsageSnapshot{}, err
			}
			return snap, nil
		}
	}

	if err := tctx.Err(); err != nil {
		return UsageSnapshot{}, fmt.Errorf("codex timed out: %w", err)
	}
	if err := scanner.Err(); err != nil {
		return UsageSnapshot{}, fmt.Errorf("read codex output: %w", err)
	}
	if errStr := strings.TrimSpace(stderr.String()); errStr != "" {
		return UsageSnapshot{}, fmt.Errorf("codex exited without rate limits: %s", truncateDiag(errStr))
	}
	return UsageSnapshot{}, errors.New("codex exited without returning rate limits")
}

type codexRPCMessage struct {
	ID     *int            `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *codexRPCError  `json:"error"`
}

type codexRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type codexRateLimitsResult struct {
	RateLimits *struct {
		Primary   *codexWindow `json:"primary"`
		Secondary *codexWindow `json:"secondary"`
	} `json:"rateLimits"`
}

type codexWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins int     `json:"windowDurationMins"`
	ResetsAt           *int64  `json:"resetsAt"`
	ResetDescription   string  `json:"resetDescription"`
}

func parseCodexRateLimits(resultRaw []byte, now time.Time) (UsageSnapshot, error) {
	var parsed codexRateLimitsResult
	if err := json.Unmarshal(resultRaw, &parsed); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse codex rateLimits: %w", err)
	}
	if parsed.RateLimits == nil {
		return UsageSnapshot{}, errors.New("codex response missing rateLimits")
	}

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, 2),
	}

	parseWin := func(label string, w *codexWindow) UsageLimit {
		lim := UsageLimit{
			Label: label,
			Used:  clampPercent(w.UsedPercent),
			Total: 100.0,
			Unit:  "%",
		}
		if w.ResetsAt != nil && *w.ResetsAt > 0 {
			lim.ResetDescription = FormatResetDuration(time.Unix(*w.ResetsAt, 0).UTC(), now)
		}
		if lim.ResetDescription == "" {
			lim.ResetDescription = strings.TrimSpace(w.ResetDescription)
		}
		return lim
	}

	primary := parsed.RateLimits.Primary
	secondary := parsed.RateLimits.Secondary

	if primary != nil {
		label := "Session"
		if secondary == nil && primary.WindowDurationMins >= 7200 {
			label = "Weekly"
		}
		snap.Limits = append(snap.Limits, parseWin(label, primary))
	}
	if secondary != nil {
		snap.Limits = append(snap.Limits, parseWin("Weekly", secondary))
	}

	if len(snap.Limits) == 0 {
		return UsageSnapshot{}, errors.New("codex returned no rate limit windows")
	}
	return snap, nil
}

type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var _ io.Writer = (*boundedBuffer)(nil)

func truncateDiag(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const maxLen = 180
	if len(s) > maxLen {
		return s[:maxLen] + "..."
	}
	return s
}
