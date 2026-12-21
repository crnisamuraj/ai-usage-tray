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
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
)

const (
	defaultClaudeUsageURL = "https://api.anthropic.com/api/oauth/usage"
	claudeAPITimeout      = 15 * time.Second
	claudeTimeout         = 30 * time.Second
	claudeAuthTimeout     = 5 * time.Second
	claudeInitialWait     = 1500 * time.Millisecond
	claudeDialogWait      = 3000 * time.Millisecond
	claudeSettleWait      = 400 * time.Millisecond
	claudeMaxSettleWait   = 1500 * time.Millisecond
	claudeTermGraceWait   = 300 * time.Millisecond
	claudePTYRows         = 40
	claudePTYCols         = 120
	claudeMaxBufferBytes  = 512 * 1024
)

var (
	ansiEscapeRx    = regexp.MustCompile(`\x1B(?:[@-Z\\-_]|\[[0-?]*[ -/]*[@-~])`)
	claudeUsageRx   = regexp.MustCompile(`(?i)(Current\s*session|Current\s*week\s*\(all\s*models\)|Current\s*week\s*\(Sonnet\s*only\)|Extra\s*usage)[^%]*?(\d{1,3})\s*%\s*used[ \t]*(Rese[^(\n]*\([^\)\n]+\)|Rese\w*s[ \t]+[A-Za-z0-9:, \t]+)?`)
	claudeTZRx      = regexp.MustCompile(`\s*\([A-Za-z0-9_+-]+(?:/[A-Za-z0-9_+-]+)?\)`)
	claudeResetPref = regexp.MustCompile(`(?i)^Rese\w*s\s*`)
	claudeDateTime  = regexp.MustCompile(`^([A-Za-z]+)\s+(\d{1,2}),?\s+(.+)$`)
)

// Claude fetches usage stats via Anthropic's OAuth usage API when valid credentials
// exist in ~/.claude/.credentials.json, falling back to CLI auth check + PTY `/status`.
type Claude struct {
	httpClient    *http.Client
	credsPath     string
	usageURL      string
	findCLI       func() (string, bool)
	workdir       func() (string, error)
	now           func() time.Time
	initialWait   time.Duration
	dialogWait    time.Duration
	settleWait    time.Duration
	maxSettleWait time.Duration
}

func waitOrDefault(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

// NewClaude creates a Claude provider using OAuth-first API discovery with CLI/PTY fallback.
func NewClaude() *Claude {
	home, _ := os.UserHomeDir()
	credsPath := ""
	if home != "" {
		credsPath = filepath.Join(home, ".claude", ".credentials.json")
	}
	return &Claude{
		httpClient: &http.Client{Timeout: claudeAPITimeout},
		credsPath:  credsPath,
		usageURL:   defaultClaudeUsageURL,
		findCLI:    func() (string, bool) { return FindCLI("claude", "/opt/claude-code/bin") },
		workdir:    claudeWorkdir,
		now:        time.Now,
	}
}

func (c *Claude) ID() string   { return "claude" }
func (c *Claude) Name() string { return "Claude" }

func claudeWorkdir() (string, error) {
	base := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		base = filepath.Join(home, ".local", "share")
	}
	dir := filepath.Join(base, "ai-usage-tray", "claude-workdir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create claude workdir: %w", err)
	}
	return dir, nil
}

func (c *Claude) Refresh(ctx context.Context) (UsageSnapshot, error) {
	if c.credsPath != "" && c.usageURL != "" {
		if snap, handled, err := c.fetchOAuthUsage(ctx); handled {
			return snap, err
		}
	}

	bin, ok := c.findCLI()
	if !ok {
		return UsageSnapshot{}, errors.New("claude CLI not found")
	}
	if err := checkClaudeAuth(ctx, bin); err != nil {
		return UsageSnapshot{}, err
	}
	dir, err := c.workdir()
	if err != nil {
		return UsageSnapshot{}, err
	}

	tctx, cancel := context.WithTimeout(ctx, claudeTimeout)
	defer cancel()

	cmd := exec.Command(bin)
	cmd.Dir = dir
	cmd.Env = buildClaudeEnv(os.Environ())

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{
		Rows: claudePTYRows,
		Cols: claudePTYCols,
	})
	if err != nil {
		return UsageSnapshot{}, fmt.Errorf("start claude PTY: %w", err)
	}

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	defer cleanupClaudeProcess(ptmx, cmd, exited)

	chunks := make(chan []byte, 32)
	readErr := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case chunks <- cp:
				case <-tctx.Done():
					return
				}
			}
			if rerr != nil {
				readErr <- rerr
				return
			}
		}
	}()

	var (
		rawBuf         strings.Builder
		statusSent     bool
		themeDismissed bool
		trustDismissed bool
		arrowsSent     int
		lastSnap       UsageSnapshot
		hasUsage       bool
		initDelay      = waitOrDefault(c.initialWait, claudeInitialWait)
		dialogDelay    = waitOrDefault(c.dialogWait, claudeDialogWait)
		settleDelay    = waitOrDefault(c.settleWait, claudeSettleWait)
		maxSettleDelay = waitOrDefault(c.maxSettleWait, claudeMaxSettleWait)
		debounceTimer  = time.NewTimer(initDelay)
		settleTimer    *time.Timer
		settleCapTimer *time.Timer
		settleCh       <-chan time.Time
		settleCapCh    <-chan time.Time
	)
	defer debounceTimer.Stop()
	defer func() {
		if settleTimer != nil {
			settleTimer.Stop()
		}
		if settleCapTimer != nil {
			settleCapTimer.Stop()
		}
	}()

	resetTimer := func(t *time.Timer, d time.Duration) {
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		t.Reset(d)
	}

	for {
		select {
		case <-tctx.Done():
			if hasUsage {
				return lastSnap, nil
			}
			return UsageSnapshot{}, fmt.Errorf("claude /status timed out: %w", tctx.Err())

		case chunk := <-chunks:
			if rawBuf.Len() < claudeMaxBufferBytes {
				rawBuf.Write(chunk)
			}

			if !statusSent {
				resetTimer(debounceTimer, initDelay)
				continue
			}

			stripped := stripANSI(rawBuf.String())
			if arrowsSent == 0 && strings.Contains(stripped, "Config") && strings.Contains(stripped, "Usage") {
				_, _ = ptmx.Write([]byte("\x1b[C"))
				arrowsSent = 1
				continue
			}
			if arrowsSent == 1 && strings.Contains(stripped, "Auto-compact") {
				_, _ = ptmx.Write([]byte("\x1b[C"))
				arrowsSent = 2
				continue
			}
			if arrowsSent == 2 {
				if snap, ok := parseClaudeUsage(rawBuf.String(), c.now()); ok {
					lastSnap = snap
					if !hasUsage {
						hasUsage = true
						settleTimer = time.NewTimer(settleDelay)
						settleCapTimer = time.NewTimer(maxSettleDelay)
						settleCh = settleTimer.C
						settleCapCh = settleCapTimer.C
					} else {
						resetTimer(settleTimer, settleDelay)
					}
				}
			}

		case <-debounceTimer.C:
			if statusSent {
				continue
			}
			stripped := stripANSI(rawBuf.String())
			compact := removeWhitespace(stripped)

			if !themeDismissed && strings.Contains(compact, "Darkmode") && strings.Contains(compact, "Lightmode") {
				themeDismissed = true
				rawBuf.Reset()
				_, _ = ptmx.Write([]byte("\r"))
				resetTimer(debounceTimer, dialogDelay)
				continue
			}
			if !trustDismissed && (strings.Contains(compact, "Itrustthisfolder") || strings.Contains(compact, "trustthisfolder")) {
				trustDismissed = true
				rawBuf.Reset()
				_, _ = ptmx.Write([]byte("\x1b[B\r"))
				resetTimer(debounceTimer, dialogDelay)
				continue
			}
			if isClaudeAgentsView(stripped) {
				return UsageSnapshot{}, errors.New("Claude CLI opened agents view; cannot scrape /status")
			}
			_, _ = ptmx.Write([]byte("/status\r"))
			statusSent = true

		case <-settleCh:
			if snap, ok := parseClaudeUsage(rawBuf.String(), c.now()); ok {
				return snap, nil
			}
			return lastSnap, nil

		case <-settleCapCh:
			if snap, ok := parseClaudeUsage(rawBuf.String(), c.now()); ok {
				return snap, nil
			}
			return lastSnap, nil

		case err := <-readErr:
			if hasUsage {
				return lastSnap, nil
			}
			if snap, ok := parseClaudeUsage(rawBuf.String(), c.now()); ok {
				return snap, nil
			}
			if err != nil {
				return UsageSnapshot{}, fmt.Errorf("claude exited before usage was parsed: %w", err)
			}
			return UsageSnapshot{}, errors.New("claude exited before usage was parsed")

		case <-exited:
			if hasUsage {
				return lastSnap, nil
			}
			if snap, ok := parseClaudeUsage(rawBuf.String(), c.now()); ok {
				return snap, nil
			}
			return UsageSnapshot{}, errors.New("claude exited before usage was parsed")
		}
	}
}

func (c *Claude) fetchOAuthUsage(ctx context.Context) (UsageSnapshot, bool, error) {
	data, err := os.ReadFile(c.credsPath)
	if err != nil {
		return UsageSnapshot{}, false, nil
	}
	var creds struct {
		ClaudeAiOauth *struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &creds); err != nil || creds.ClaudeAiOauth == nil {
		return UsageSnapshot{}, false, nil
	}
	token := strings.TrimSpace(creds.ClaudeAiOauth.AccessToken)
	if token == "" {
		return UsageSnapshot{}, false, nil
	}
	now := c.now()
	if exp := creds.ClaudeAiOauth.ExpiresAt; exp > 0 && now.UnixMilli() >= exp-60_000 {
		return UsageSnapshot{}, false, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.usageURL, nil)
	if err != nil {
		return UsageSnapshot{}, false, nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("User-Agent", "claude-code/2.1.0")
	req.Header.Set("Accept", "application/json")

	client := c.httpClient
	if client == nil {
		client = &http.Client{Timeout: claudeAPITimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return UsageSnapshot{}, false, nil
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests {
		return UsageSnapshot{}, true, errors.New("Claude usage API rate-limited (HTTP 429)")
	}
	if resp.StatusCode != http.StatusOK {
		return UsageSnapshot{}, false, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return UsageSnapshot{}, false, nil
	}
	snap, err := parseClaudeOAuthUsage(body, now)
	if err != nil {
		return UsageSnapshot{}, false, nil
	}
	return snap, true, nil
}

type claudeOAuthWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
}

func parseClaudeOAuthUsage(data []byte, now time.Time) (UsageSnapshot, error) {
	var raw struct {
		FiveHour       *claudeOAuthWindow `json:"five_hour"`
		SevenDay       *claudeOAuthWindow `json:"seven_day"`
		SevenDaySonnet *claudeOAuthWindow `json:"seven_day_sonnet"`
		ExtraUsage     *struct {
			IsEnabled   bool     `json:"is_enabled"`
			Utilization *float64 `json:"utilization"`
		} `json:"extra_usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return UsageSnapshot{}, fmt.Errorf("parse Claude OAuth usage: %w", err)
	}

	snap := UsageSnapshot{
		Timestamp: now,
		Limits:    make([]UsageLimit, 0, 4),
	}
	appendWin := func(label string, w *claudeOAuthWindow) {
		if w == nil || w.Utilization == nil {
			return
		}
		lim := UsageLimit{
			Label: label,
			Used:  clampPercent(*w.Utilization),
			Total: 100.0,
			Unit:  "%",
		}
		if t, ok := parseISO8601(w.ResetsAt); ok {
			lim.ResetDescription = FormatResetDuration(t, now)
		}
		snap.Limits = append(snap.Limits, lim)
	}

	appendWin("Session", raw.FiveHour)
	appendWin("Weekly (all)", raw.SevenDay)
	appendWin("Weekly (Sonnet)", raw.SevenDaySonnet)
	if raw.ExtraUsage != nil && raw.ExtraUsage.IsEnabled && raw.ExtraUsage.Utilization != nil {
		snap.Limits = append(snap.Limits, UsageLimit{
			Label: "Extra",
			Used:  clampPercent(*raw.ExtraUsage.Utilization),
			Total: 100.0,
			Unit:  "%",
		})
	}

	if len(snap.Limits) == 0 {
		return UsageSnapshot{}, errors.New("Claude OAuth usage response contained no active windows")
	}
	return snap, nil
}

func checkClaudeAuth(ctx context.Context, bin string) error {
	authCtx, cancel := context.WithTimeout(ctx, claudeAuthTimeout)
	defer cancel()

	cmd := exec.CommandContext(authCtx, bin, "auth", "status", "--json")
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if len(out) == 0 && err != nil {
		// Older Claude CLI versions may not implement `auth status --json`; fall through to PTY.
		return nil
	}
	loggedIn, ok := parseClaudeAuthStatus(out)
	if ok && !loggedIn {
		return errors.New("Claude CLI not logged in (run 'claude auth login')")
	}
	return nil
}

func parseClaudeAuthStatus(data []byte) (loggedIn bool, ok bool) {
	var parsed struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || parsed.LoggedIn == nil {
		return false, false
	}
	return *parsed.LoggedIn, true
}

func isClaudeAgentsView(stripped string) bool {
	compact := removeWhitespace(strings.ToLower(stripped))
	return strings.Contains(compact, "claudeagents") || strings.Contains(compact, "describeataskforanewsession")
}

func cleanupClaudeProcess(ptmx *os.File, cmd *exec.Cmd, exited <-chan struct{}) {
	_ = ptmx.Close()
	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	go func() {
		select {
		case <-exited:
			return
		case <-time.After(claudeTermGraceWait):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}
	}()
}

func buildClaudeEnv(base []string) []string {
	hasTerm := false
	hasColorTerm := false
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		if strings.HasPrefix(kv, "TERM=") && len(kv) > len("TERM=") {
			hasTerm = true
		}
		if strings.HasPrefix(kv, "COLORTERM=") && len(kv) > len("COLORTERM=") {
			hasColorTerm = true
		}
		out = append(out, kv)
	}
	if !hasTerm {
		out = append(out, "TERM=xterm-256color")
	}
	if !hasColorTerm {
		out = append(out, "COLORTERM=truecolor")
	}
	return out
}

func stripANSI(s string) string {
	return ansiEscapeRx.ReplaceAllString(s, "")
}

func removeWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r != ' ' && r != '\t' && r != '\r' && r != '\n' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func parseClaudeUsage(output string, now time.Time) (UsageSnapshot, bool) {
	clean := stripANSI(output)
	matches := claudeUsageRx.FindAllStringSubmatch(clean, -1)
	if len(matches) == 0 {
		return UsageSnapshot{}, false
	}

	byLabel := make(map[string]UsageLimit, len(matches))
	order := make([]string, 0, len(matches))

	for _, m := range matches {
		rawLabel := strings.ToLower(removeWhitespace(m[1]))
		var label string
		switch {
		case strings.HasPrefix(rawLabel, "currentsession"):
			label = "Session"
		case strings.Contains(rawLabel, "allmodels"):
			label = "Weekly (all)"
		case strings.Contains(rawLabel, "sonnetonly"):
			label = "Weekly (Sonnet)"
		case strings.HasPrefix(rawLabel, "extra"):
			label = "Extra"
		default:
			continue
		}

		pct, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			continue
		}

		lim := UsageLimit{
			Label: label,
			Used:  clampPercent(pct),
			Total: 100.0,
			Unit:  "%",
		}
		if len(m) >= 4 && strings.TrimSpace(m[3]) != "" {
			if resetAt := parseClaudeResetTime(m[3], now); !resetAt.IsZero() {
				lim.ResetDescription = FormatResetDuration(resetAt, now)
			}
		}

		if _, exists := byLabel[label]; !exists {
			order = append(order, label)
		}
		byLabel[label] = lim
	}

	if len(order) == 0 {
		return UsageSnapshot{}, false
	}

	limits := make([]UsageLimit, 0, len(order))
	for _, label := range order {
		limits = append(limits, byLabel[label])
	}
	return UsageSnapshot{
		Timestamp: now,
		Limits:    limits,
	}, true
}

func parseClaudeResetTime(raw string, now time.Time) time.Time {
	s := strings.TrimSpace(raw)
	s = claudeTZRx.ReplaceAllString(s, "")
	s = claudeResetPref.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	// Strip trailing punctuation or extra text after am/pm if present.
	s = strings.TrimRight(s, ".,;)")
	loc := now.Location()

	if m := claudeDateTime.FindStringSubmatch(s); m != nil {
		monthDay := m[1] + " " + m[2]
		timePart := strings.ToLower(strings.TrimSpace(m[3]))
		candidateStr := fmt.Sprintf("%d %s %s", now.Year(), monthDay, timePart)
		t, err := parseClaudeDateTime(candidateStr, loc)
		if err != nil {
			return time.Time{}
		}
		// Handle Dec -> Jan year rollover when parsed date is >1 day in the past.
		if t.Before(now.Add(-24 * time.Hour)) {
			nextYearStr := fmt.Sprintf("%d %s %s", now.Year()+1, monthDay, timePart)
			if t2, err2 := parseClaudeDateTime(nextYearStr, loc); err2 == nil {
				return t2
			}
		}
		return t
	}

	timePart := strings.ToLower(s)
	var tod time.Time
	var err error
	tod, err = time.ParseInLocation("3:04pm", timePart, loc)
	if err != nil {
		tod, err = time.ParseInLocation("3pm", timePart, loc)
		if err != nil {
			return time.Time{}
		}
	}
	candidate := time.Date(now.Year(), now.Month(), now.Day(), tod.Hour(), tod.Minute(), 0, 0, loc)
	if candidate.Before(now.Add(-5 * time.Minute)) {
		candidate = candidate.Add(24 * time.Hour)
	}
	return candidate
}

func parseClaudeDateTime(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.ParseInLocation("2006 Jan 2 3:04pm", s, loc); err == nil {
		return t, nil
	}
	return time.ParseInLocation("2006 Jan 2 3pm", s, loc)
}
