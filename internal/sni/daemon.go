package sni

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/crnisamuraj/ai-usage-tray/internal/config"
	"github.com/crnisamuraj/ai-usage-tray/internal/icon"
	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
)

const releasesURL = "https://github.com/crnisamuraj/ai-usage-tray/releases"

var refreshIntervalPresets = []struct {
	label string
	value string
}{
	{"Manual", "manual"},
	{"1 minute", "1m"},
	{"3 minutes", "3m"},
	{"5 minutes", "5m"},
	{"10 minutes", "10m"},
	{"15 minutes", "15m"},
}

var themePresets = []struct {
	label string
	value string
}{
	{"Auto", config.ThemeAuto},
	{"Light", config.ThemeLight},
	{"Dark", config.ThemeDark},
}

// ProviderResult caches the latest fetch result for a provider.
type ProviderResult struct {
	HasData  bool
	State    provider.ProviderState
	Snapshot provider.UsageSnapshot
	Err      string
}

type providerBackoff struct {
	consecutiveErr int
	nextAllowed    time.Time
}

type daemon struct {
	version    string
	logger     *slog.Logger
	cancel     context.CancelFunc
	conn       *dbus.Conn
	item       *Item
	menu       *DBusMenu
	allProvs   []provider.Provider
	provByID   map[string]provider.Provider
	tracker    *ThresholdTracker
	sendNotify func(NotifyMessage)
	now        func() time.Time
	configPath string

	mu           sync.Mutex
	cfg          config.Config
	configMtime  time.Time
	portalScheme uint32
	results      map[string]ProviderResult
	backoff      map[string]providerBackoff
	refreshing   bool

	manualRefreshCh chan struct{}
	intervalResetCh chan struct{}
}

// RunTray starts the StatusNotifierItem tray daemon and blocks until ctx is canceled or Quit is selected.
func RunTray(ctx context.Context, version string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("connect to session D-Bus: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var sysConn *dbus.Conn
	if sc, err := dbus.ConnectSystemBus(); err == nil {
		sysConn = sc
		defer func() { _ = sysConn.Close() }()
	} else {
		logger.Debug("system D-Bus unavailable; wake-from-sleep refresh disabled", "err", err)
	}

	return runTrayWithConns(ctx, conn, sysConn, version, logger, provider.All())
}

func runTrayWithConns(ctx context.Context, conn, sysConn *dbus.Conn, version string, logger *slog.Logger, allProvs []provider.Provider) error {
	if logger == nil {
		logger = slog.Default()
	}

	if err := AcquireSingleInstance(conn); err != nil {
		return err
	}

	cfgPath, _ := config.ConfigPath()
	cfg, err := config.Load()
	if err != nil {
		logger.Warn("failed to load config, using defaults", "err", err)
		cfg = config.DefaultConfig()
	}
	cfg.Autostart = config.IsAutostartEnabled()
	cfgMtime := statMtime(cfgPath)

	portalScheme, err := DetectColorScheme(conn)
	if err != nil {
		logger.Debug("could not read portal color-scheme, defaulting to dark panel", "err", err)
		portalScheme = 1
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	provByID := make(map[string]provider.Provider, len(allProvs))
	for _, p := range allProvs {
		provByID[p.ID()] = p
	}

	d := &daemon{
		version:         version,
		logger:          logger,
		cancel:          cancel,
		conn:            conn,
		allProvs:        allProvs,
		provByID:        provByID,
		tracker:         NewThresholdTracker(),
		now:             time.Now,
		configPath:      cfgPath,
		cfg:             cfg,
		configMtime:     cfgMtime,
		portalScheme:    portalScheme,
		results:         make(map[string]ProviderResult, len(allProvs)),
		backoff:         make(map[string]providerBackoff, len(allProvs)),
		manualRefreshCh: make(chan struct{}, 1),
		intervalResetCh: make(chan struct{}, 1),
	}
	d.sendNotify = func(msg NotifyMessage) {
		if _, err := SendNotification(conn, msg); err != nil {
			logger.Debug("desktop notification failed", "summary", msg.Summary, "err", err)
		}
	}

	d.menu = NewDBusMenu(conn)
	d.item = NewItem(conn, d.triggerRefresh)

	if err := d.menu.Export(); err != nil {
		return err
	}

	initialTheme := ResolveTheme(cfg.IconTheme, portalScheme)
	initialPixmaps := icon.Render(nil, initialTheme)
	initialTitle, initialDesc := BuildTooltip(d.selectedProvider(), ProviderResult{})
	if err := d.item.Export(initialPixmaps, Tooltip{
		IconName:    "",
		Pixmaps:     []Pixmap{},
		Title:       initialTitle,
		Description: initialDesc,
	}); err != nil {
		return err
	}

	d.render()

	if err := WatchColorScheme(runCtx, conn, func(scheme uint32) {
		d.mu.Lock()
		d.portalScheme = scheme
		d.mu.Unlock()
		d.render()
	}); err != nil {
		logger.Debug("portal color-scheme watcher disabled", "err", err)
	}

	if err := WatchAndRegister(runCtx, conn, d.item.BusName(), logger); err != nil {
		return err
	}

	if sysConn != nil {
		if err := WatchWakeFromSleep(runCtx, sysConn, 3*time.Second, d.triggerRefresh); err != nil {
			logger.Debug("wake-from-sleep watcher disabled", "err", err)
		}
	}

	logger.Info("ai-usage-tray running", "version", version, "bus_name", d.item.BusName(), "portal_scheme", portalScheme)

	d.triggerRefresh()
	d.loop(runCtx)
	logger.Info("ai-usage-tray shutting down")
	return nil
}

func (d *daemon) loop(ctx context.Context) {
	var ticker *time.Ticker
	var tickCh <-chan time.Time

	resetTicker := func() {
		if ticker != nil {
			ticker.Stop()
			ticker = nil
			tickCh = nil
		}
		d.mu.Lock()
		dur, enabled := d.cfg.RefreshDuration()
		d.mu.Unlock()
		if enabled && dur > 0 {
			ticker = time.NewTicker(dur)
			tickCh = ticker.C
		}
	}
	resetTicker()
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-d.intervalResetCh:
			resetTicker()
		case <-tickCh:
			go d.refreshAll(ctx, false)
		case <-d.manualRefreshCh:
			go d.refreshAll(ctx, true)
		}
	}
}

func (d *daemon) triggerRefresh() {
	select {
	case d.manualRefreshCh <- struct{}{}:
	default:
	}
}

func (d *daemon) triggerIntervalReset() {
	select {
	case d.intervalResetCh <- struct{}{}:
	default:
	}
}

func (d *daemon) nowTime() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *daemon) refreshAll(ctx context.Context, manual bool) {
	d.mu.Lock()
	if d.refreshing {
		d.mu.Unlock()
		return
	}
	if d.reloadConfigIfChangedLocked() {
		d.triggerIntervalReset()
	}
	if manual && d.backoff != nil {
		clear(d.backoff)
	}
	now := d.nowTime()
	d.refreshing = true
	toFetch := make([]provider.Provider, 0, len(d.allProvs))
	for _, p := range d.allProvs {
		if !d.cfg.IsProviderEnabled(p.ID()) {
			continue
		}
		if !manual && d.backoff != nil {
			if b, ok := d.backoff[p.ID()]; ok && !b.nextAllowed.IsZero() && now.Before(b.nextAllowed) {
				continue
			}
		}
		toFetch = append(toFetch, p)
	}
	d.mu.Unlock()

	defer func() {
		d.mu.Lock()
		d.refreshing = false
		d.mu.Unlock()
		d.render()
	}()

	if len(toFetch) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, p := range toFetch {
		wg.Add(1)
		go func(p provider.Provider) {
			defer wg.Done()
			snap, err := p.Refresh(ctx)
			var notifyMsgs []NotifyMessage
			d.mu.Lock()
			if d.backoff == nil {
				d.backoff = make(map[string]providerBackoff)
			}
			if err != nil {
				errStr := err.Error()
				prev := d.results[p.ID()]
				res := ProviderResult{
					HasData:  prev.HasData,
					Snapshot: prev.Snapshot,
					State:    provider.StateError,
					Err:      errStr,
				}
				if prev.HasData {
					res.State = provider.StateStale
				}
				d.results[p.ID()] = res

				b := d.backoff[p.ID()]
				b.consecutiveErr++
				if delay := computeBackoffDelay(errStr, b.consecutiveErr); delay > 0 {
					b.nextAllowed = d.nowTime().Add(delay)
				}
				d.backoff[p.ID()] = b
			} else {
				delete(d.backoff, p.ID())
				d.results[p.ID()] = ProviderResult{
					HasData:  true,
					State:    provider.StateActive,
					Snapshot: snap,
				}
				if d.cfg.Notifications && d.tracker != nil && len(d.cfg.NotifyThresholds) > 0 {
					notifyMsgs = d.tracker.Evaluate(p.ID(), p.Name(), snap.Limits, d.cfg.NotifyThresholds)
				}
			}
			sendFn := d.sendNotify
			d.mu.Unlock()
			if sendFn != nil {
				for _, msg := range notifyMsgs {
					sendFn(msg)
				}
			}
			d.render()
		}(p)
	}
	wg.Wait()
}

func computeBackoffDelay(errMsg string, consecutiveErr int) time.Duration {
	lower := strings.ToLower(errMsg)
	isRateLimit := strings.Contains(lower, "429") || strings.Contains(lower, "rate-limit")
	var steps int
	if isRateLimit {
		steps = consecutiveErr
	} else if consecutiveErr >= 2 {
		steps = consecutiveErr - 1
	}
	if steps <= 0 {
		return 0
	}
	if steps > 3 {
		steps = 3
	}
	return time.Duration(steps) * 10 * time.Minute
}

func statMtime(path string) time.Time {
	if path == "" {
		return time.Time{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func (d *daemon) reloadConfigIfChangedLocked() bool {
	if d.configPath == "" {
		return false
	}
	mt := statMtime(d.configPath)
	if mt.IsZero() || mt.Equal(d.configMtime) {
		return false
	}
	loaded, err := config.LoadFrom(d.configPath)
	if err != nil {
		d.logger.Warn("failed to hot-reload config", "err", err)
		return false
	}
	intervalChanged := !strings.EqualFold(d.cfg.RefreshInterval, loaded.RefreshInterval)
	loaded.Autostart = d.cfg.Autostart
	d.cfg = loaded
	d.configMtime = mt
	return intervalChanged
}

func (d *daemon) saveConfigLocked() {
	cfgCopy := d.cfg
	var err error
	if d.configPath != "" {
		err = config.SaveTo(d.configPath, cfgCopy)
	} else {
		err = config.Save(cfgCopy)
	}
	if err != nil {
		d.logger.Warn("failed to save config", "err", err)
		return
	}
	if d.configPath != "" {
		d.configMtime = statMtime(d.configPath)
	}
}

func (d *daemon) selectedProvider() provider.Provider {
	d.mu.Lock()
	sel := d.cfg.SelectedProvider
	d.mu.Unlock()
	if p, ok := d.provByID[sel]; ok {
		return p
	}
	return d.allProvs[0]
}

func (d *daemon) render() {
	d.mu.Lock()
	cfgCopy := d.cfg
	scheme := d.portalScheme
	resultsCopy := make(map[string]ProviderResult, len(d.results))
	for k, v := range d.results {
		resultsCopy[k] = v
	}
	d.mu.Unlock()

	theme := ResolveTheme(cfgCopy.IconTheme, scheme)
	selProv := d.provByID[cfgCopy.SelectedProvider]
	if selProv == nil {
		selProv = d.allProvs[0]
	}
	selRes := resultsCopy[selProv.ID()]

	var limits []provider.UsageLimit
	if selRes.HasData {
		limits = selRes.Snapshot.Limits
	}
	if d.item != nil {
		d.item.SetIcon(icon.RenderKey(limits, theme), icon.Render(limits, theme))

		title, desc := BuildTooltip(selProv, selRes)
		d.item.SetTooltip(title, desc)
	}

	if d.menu != nil {
		menuItems := d.buildMenuItems(cfgCopy, resultsCopy)
		d.menu.Update(menuItems)
	}
}

func (d *daemon) buildMenuItems(cfg config.Config, results map[string]ProviderResult) []MenuItemSpec {
	items := []MenuItemSpec{
		{
			Key:     "header",
			Label:   fmt.Sprintf("ai-usage-tray %s", d.version),
			Enabled: true,
			Visible: true,
			OnClick: func() { openExternal(releasesURL, d.logger) },
		},
	}

	for _, p := range d.allProvs {
		if !cfg.IsProviderEnabled(p.ID()) {
			continue
		}
		id := p.ID()
		name := p.Name()
		prefix := "  "
		if cfg.SelectedProvider == id {
			prefix = "✓ "
		}
		items = append(items,
			MenuItemSpec{Key: "sep-" + id, IsSeparator: true, Visible: true},
			MenuItemSpec{
				Key:     "prov-" + id,
				Label:   prefix + name,
				Enabled: true,
				Visible: true,
				OnClick: func() {
					d.mu.Lock()
					intervalChanged := d.reloadConfigIfChangedLocked()
					d.cfg.SelectedProvider = id
					d.saveConfigLocked()
					d.mu.Unlock()
					if intervalChanged {
						d.triggerIntervalReset()
					}
					d.render()
				},
			},
		)

		res, ok := results[id]
		switch {
		case !ok:
			items = append(items, MenuItemSpec{
				Key:     "stat-" + id + "-loading",
				Label:   "    Loading…",
				Enabled: false,
				Visible: true,
			})
		case res.State == provider.StateError && !res.HasData:
			items = append(items, MenuItemSpec{
				Key:     "stat-" + id + "-err",
				Label:   "    Unavailable: " + compactReason(res.Err),
				Enabled: false,
				Visible: true,
			})
		case len(res.Snapshot.Limits) == 0:
			items = append(items, MenuItemSpec{
				Key:     "stat-" + id + "-empty",
				Label:   "    No usage data",
				Enabled: false,
				Visible: true,
			})
		default:
			for idx, lim := range res.Snapshot.Limits {
				items = append(items, MenuItemSpec{
					Key:     fmt.Sprintf("stat-%s-%d", id, idx),
					Label:   "    " + formatLimitLine(lim),
					Enabled: false,
					Visible: true,
				})
			}
			if res.State == provider.StateStale && res.Err != "" {
				items = append(items, MenuItemSpec{
					Key:     "stat-" + id + "-stale",
					Label:   "    Stale: " + compactReason(res.Err),
					Enabled: false,
					Visible: true,
				})
			}
		}
	}

	// Settings submenu
	intervalChildren := make([]MenuItemSpec, 0, len(refreshIntervalPresets))
	for _, preset := range refreshIntervalPresets {
		val := preset.value
		checked := int32(0)
		if strings.EqualFold(cfg.RefreshInterval, val) {
			checked = 1
		}
		intervalChildren = append(intervalChildren, MenuItemSpec{
			Key:         "interval-" + val,
			Label:       preset.label,
			Enabled:     true,
			Visible:     true,
			ToggleType:  "radio",
			ToggleState: checked,
			OnClick: func() {
				d.mu.Lock()
				d.reloadConfigIfChangedLocked()
				d.cfg.RefreshInterval = val
				d.saveConfigLocked()
				d.mu.Unlock()
				d.triggerIntervalReset()
				d.render()
			},
		})
	}

	providerChildren := make([]MenuItemSpec, 0, len(d.allProvs))
	for _, p := range d.allProvs {
		id := p.ID()
		enabled := cfg.IsProviderEnabled(id)
		checked := int32(0)
		if enabled {
			checked = 1
		}
		providerChildren = append(providerChildren, MenuItemSpec{
			Key:         "toggle-prov-" + id,
			Label:       p.Name(),
			Enabled:     true,
			Visible:     true,
			ToggleType:  "checkmark",
			ToggleState: checked,
			OnClick: func() {
				d.mu.Lock()
				intervalChanged := d.reloadConfigIfChangedLocked()
				d.cfg.EnabledProviders = toggleString(d.cfg.EnabledProviders, id)
				d.cfg = d.cfg.Normalize()
				d.saveConfigLocked()
				d.mu.Unlock()
				if intervalChanged {
					d.triggerIntervalReset()
				}
				d.render()
				d.triggerRefresh()
			},
		})
	}

	themeChildren := make([]MenuItemSpec, 0, len(themePresets))
	for _, preset := range themePresets {
		val := preset.value
		checked := int32(0)
		if strings.EqualFold(cfg.IconTheme, val) {
			checked = 1
		}
		themeChildren = append(themeChildren, MenuItemSpec{
			Key:         "theme-" + val,
			Label:       preset.label,
			Enabled:     true,
			Visible:     true,
			ToggleType:  "radio",
			ToggleState: checked,
			OnClick: func() {
				d.mu.Lock()
				intervalChanged := d.reloadConfigIfChangedLocked()
				d.cfg.IconTheme = val
				d.saveConfigLocked()
				d.mu.Unlock()
				if intervalChanged {
					d.triggerIntervalReset()
				}
				d.render()
			},
		})
	}

	autostartState := int32(0)
	if cfg.Autostart {
		autostartState = 1
	}
	notifyState := int32(0)
	if cfg.Notifications {
		notifyState = 1
	}

	settingsChildren := []MenuItemSpec{
		{
			Key:      "settings-interval",
			Label:    "Refresh Interval",
			Enabled:  true,
			Visible:  true,
			Children: intervalChildren,
		},
		{
			Key:      "settings-providers",
			Label:    "Providers",
			Enabled:  true,
			Visible:  true,
			Children: providerChildren,
		},
		{
			Key:      "settings-theme",
			Label:    "Icon Theme",
			Enabled:  true,
			Visible:  true,
			Children: themeChildren,
		},
		{
			Key:         "settings-notifications",
			Label:       "Notifications",
			Enabled:     true,
			Visible:     true,
			ToggleType:  "checkmark",
			ToggleState: notifyState,
			OnClick: func() {
				d.mu.Lock()
				intervalChanged := d.reloadConfigIfChangedLocked()
				d.cfg.Notifications = !d.cfg.Notifications
				d.saveConfigLocked()
				d.mu.Unlock()
				if intervalChanged {
					d.triggerIntervalReset()
				}
				d.render()
			},
		},
		{
			Key:         "settings-autostart",
			Label:       "Run at Startup",
			Enabled:     true,
			Visible:     true,
			ToggleType:  "checkmark",
			ToggleState: autostartState,
			OnClick: func() {
				d.mu.Lock()
				d.reloadConfigIfChangedLocked()
				next := !d.cfg.Autostart
				d.mu.Unlock()
				if err := config.SetAutostart(next); err != nil {
					d.logger.Warn("failed to update autostart", "err", err)
					return
				}
				d.mu.Lock()
				intervalChanged := d.reloadConfigIfChangedLocked()
				d.cfg.Autostart = next
				d.saveConfigLocked()
				d.mu.Unlock()
				if intervalChanged {
					d.triggerIntervalReset()
				}
				d.render()
			},
		},
		{
			Key:     "settings-open-config",
			Label:   "Open Config",
			Enabled: true,
			Visible: true,
			OnClick: func() {
				path, err := config.EnsureConfigFile()
				if err != nil {
					d.logger.Warn("failed to prepare config file", "err", err)
					return
				}
				openExternal(path, d.logger)
			},
		},
	}

	var latestUpdate time.Time
	for _, p := range d.allProvs {
		if !cfg.IsProviderEnabled(p.ID()) {
			continue
		}
		if res, ok := results[p.ID()]; ok && res.HasData && res.Snapshot.Timestamp.After(latestUpdate) {
			latestUpdate = res.Snapshot.Timestamp
		}
	}

	items = append(items,
		MenuItemSpec{Key: "sep-actions", IsSeparator: true, Visible: true},
		MenuItemSpec{
			Key:      "settings",
			Label:    "Settings",
			Enabled:  true,
			Visible:  true,
			Children: settingsChildren,
		},
	)
	if !latestUpdate.IsZero() {
		items = append(items, MenuItemSpec{
			Key:     "last-updated",
			Label:   "Updated " + latestUpdate.Local().Format("15:04"),
			Enabled: false,
			Visible: true,
		})
	}
	items = append(items,
		MenuItemSpec{
			Key:     "refresh-all",
			Label:   "Refresh All",
			Enabled: true,
			Visible: true,
			OnClick: d.triggerRefresh,
		},
		MenuItemSpec{Key: "sep-quit", IsSeparator: true, Visible: true},
		MenuItemSpec{
			Key:     "quit",
			Label:   "Quit",
			Enabled: true,
			Visible: true,
			OnClick: d.cancel,
		},
	)

	return items
}

// BuildTooltip builds a plain-text (no HTML) tooltip title and multi-line description.
func BuildTooltip(p provider.Provider, res ProviderResult) (title, description string) {
	title = p.Name()
	var lines []string
	switch {
	case !res.HasData && res.State == provider.StateError && res.Err != "":
		lines = append(lines, "Unavailable: "+compactReason(res.Err))
	case !res.HasData:
		lines = append(lines, "Loading…")
	case len(res.Snapshot.Limits) == 0:
		lines = append(lines, "No usage data")
	default:
		for _, lim := range res.Snapshot.Limits {
			lines = append(lines, formatLimitLine(lim))
		}
		if res.State == provider.StateStale && res.Err != "" {
			lines = append(lines, "Stale: "+compactReason(res.Err))
		}
	}
	if res.HasData && !res.Snapshot.Timestamp.IsZero() {
		lines = append(lines, "Updated "+res.Snapshot.Timestamp.Local().Format("15:04"))
	}
	return title, strings.Join(lines, "\n")
}

func formatLimitLine(lim provider.UsageLimit) string {
	line := fmt.Sprintf("%s: %.1f%%", lim.Label, lim.Percent())
	if lim.ResetDescription != "" {
		line += fmt.Sprintf(" (%s)", lim.ResetDescription)
	}
	return line
}

func compactReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const maxLen = 72
	if len(s) > maxLen {
		return s[:maxLen-1] + "…"
	}
	return s
}

func toggleString(list []string, target string) []string {
	out := make([]string, 0, len(list)+1)
	found := false
	for _, s := range list {
		if s == target {
			found = true
			continue
		}
		out = append(out, s)
	}
	if !found {
		out = append(out, target)
	}
	return out
}

func openExternal(target string, logger *slog.Logger) {
	cmd := exec.Command("xdg-open", target)
	if err := cmd.Start(); err != nil {
		logger.Warn("xdg-open failed", "target", target, "err", err)
		return
	}
	go func() { _ = cmd.Wait() }()
}
