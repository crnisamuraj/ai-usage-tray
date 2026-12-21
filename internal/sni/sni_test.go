package sni

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/crnisamuraj/ai-usage-tray/internal/config"
	"github.com/crnisamuraj/ai-usage-tray/internal/icon"
	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
)

func TestUnwrapUint32VariantAndResolveTheme(t *testing.T) {
	single := dbus.MakeVariant(uint32(2))
	double := dbus.MakeVariant(single)

	if got, ok := unwrapUint32Variant(single); !ok || got != 2 {
		t.Fatalf("single unwrap = (%d, %v), want (2, true)", got, ok)
	}
	if got, ok := unwrapUint32Variant(double); !ok || got != 2 {
		t.Fatalf("double unwrap = (%d, %v), want (2, true)", got, ok)
	}
	if _, ok := unwrapUint32Variant("invalid"); ok {
		t.Fatalf("expected false for string payload")
	}
	if got, ok := unwrapUint32Variant(int32(1)); !ok || got != 1 {
		t.Fatalf("int32(1) unwrap = (%d, %v), want (1, true)", got, ok)
	}
	if _, ok := unwrapUint32Variant(int32(-1)); ok {
		t.Fatalf("expected false for int32(-1)")
	}
	if got, ok := unwrapUint32Variant(uint64(2)); !ok || got != 2 {
		t.Fatalf("uint64(2) unwrap = (%d, %v), want (2, true)", got, ok)
	}
	if got, ok := unwrapUint32Variant(int(1)); !ok || got != 1 {
		t.Fatalf("int(1) unwrap = (%d, %v), want (1, true)", got, ok)
	}
	if _, ok := unwrapUint32Variant(int(-1)); ok {
		t.Fatalf("expected false for int(-1)")
	}

	if got := ResolveTheme(config.ThemeAuto, 1); got != icon.ThemeDarkPanel {
		t.Fatalf("auto+dark = %v, want ThemeDarkPanel", got)
	}
	if got := ResolveTheme(config.ThemeAuto, 2); got != icon.ThemeLightPanel {
		t.Fatalf("auto+light = %v, want ThemeLightPanel", got)
	}
	if got := ResolveTheme(config.ThemeAuto, 0); got != icon.ThemeDarkPanel {
		t.Fatalf("auto+unknown = %v, want ThemeDarkPanel", got)
	}
	if got := ResolveTheme(config.ThemeLight, 1); got != icon.ThemeLightPanel {
		t.Fatalf("forced light = %v, want ThemeLightPanel", got)
	}
	if got := ResolveTheme(config.ThemeDark, 2); got != icon.ThemeDarkPanel {
		t.Fatalf("forced dark = %v, want ThemeDarkPanel", got)
	}
}

func TestBuildTooltipPlainTextNoHTML(t *testing.T) {
	ts := time.Date(2026, 12, 21, 14, 35, 0, 0, time.Local)
	p := provider.NewCodex()
	res := ProviderResult{
		HasData: true,
		State:   provider.StateActive,
		Snapshot: provider.UsageSnapshot{
			Timestamp: ts,
			Limits: []provider.UsageLimit{
				{Label: "Session", Used: 12, Total: 100, Unit: "%", ResetDescription: "Resets in 3h 41m"},
				{Label: "Weekly", Used: 28, Total: 100, Unit: "%", ResetDescription: "Resets in 4d 17h"},
			},
		},
	}

	title, desc := BuildTooltip(p, res)
	if title != "Codex" {
		t.Fatalf("title = %q, want Codex", title)
	}
	want := "Session: 12.0% (Resets in 3h 41m)\nWeekly: 28.0% (Resets in 4d 17h)\nUpdated 14:35"
	if desc != want {
		t.Fatalf("desc = %q, want %q", desc, want)
	}
	for _, tag := range []string{"<b>", "</b>", "<br>", "&nbsp;"} {
		if strings.Contains(desc, tag) || strings.Contains(title, tag) {
			t.Fatalf("tooltip must not contain HTML tag %q", tag)
		}
	}
}

func TestDBusMenuLayoutSignaturesIDStabilityAndAsyncEvent(t *testing.T) {
	m := NewDBusMenu(nil)
	done := make(chan struct{}, 1)

	spec := []MenuItemSpec{
		{
			Key:         "item-a",
			Label:       "my_provider_a",
			Enabled:     true,
			Visible:     true,
			ToggleType:  "checkmark",
			ToggleState: 1,
			OnClick: func() {
				// Calling Update inside OnClick must never deadlock.
				m.Update([]MenuItemSpec{
					{Key: "item-a", Label: "updated", Enabled: true, Visible: true},
				})
				done <- struct{}{}
			},
		},
		{Key: "sep-1", IsSeparator: true, Visible: true},
		{
			Key:     "sub",
			Label:   "Settings",
			Enabled: true,
			Visible: true,
			Children: []MenuItemSpec{
				{Key: "sub-child", Label: "Auto", Enabled: true, Visible: true, ToggleType: "radio", ToggleState: 0},
			},
		},
	}

	if !m.Update(spec) {
		t.Fatalf("expected first Update to report changed=true")
	}
	rev1, layout1, err := m.GetLayout(0, -1, nil)
	if err != nil {
		t.Fatalf("GetLayout error: %v", err)
	}
	if layout1.ID != 0 {
		t.Fatalf("root ID = %d, want 0", layout1.ID)
	}
	if len(layout1.Children) != 3 {
		t.Fatalf("got %d root children, want 3", len(layout1.Children))
	}

	// Verify child is wrapped as dbus.Variant containing LayoutItem (`av`).
	first, ok := layout1.Children[0].Value().(LayoutItem)
	if !ok {
		t.Fatalf("child[0] variant value is %T, want LayoutItem", layout1.Children[0].Value())
	}
	// Verify underscore escaping.
	if got := first.Properties["label"].Value().(string); got != "my__provider__a" {
		t.Fatalf("escaped label = %q, want %q", got, "my__provider__a")
	}
	// Verify toggle-state is strict int32.
	if ts, ok := first.Properties["toggle-state"].Value().(int32); !ok || ts != 1 {
		t.Fatalf("toggle-state = %T(%v), want int32(1)", first.Properties["toggle-state"].Value(), first.Properties["toggle-state"].Value())
	}

	// Identical update must NOT bump revision.
	if m.Update(spec) {
		t.Fatalf("expected identical Update to report changed=false")
	}
	rev2, layout2, _ := m.GetLayout(0, -1, nil)
	if rev2 != rev1 {
		t.Fatalf("revision bumped on unchanged menu: %d -> %d", rev1, rev2)
	}
	first2 := layout2.Children[0].Value().(LayoutItem)
	if first2.ID != first.ID {
		t.Fatalf("ID not stable across updates: %d vs %d", first.ID, first2.ID)
	}

	// Async event dispatch must complete without deadlock.
	if err := m.Event(first.ID, "clicked", dbus.MakeVariant(""), 0); err != nil {
		t.Fatalf("Event error: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("OnClick handler timed out / deadlocked")
	}
}

func TestBuildTooltipAllStatesAndHelpers(t *testing.T) {
	p := provider.NewCodex()

	// Loading
	if title, desc := BuildTooltip(p, ProviderResult{}); title != "Codex" || desc != "Loading…" {
		t.Fatalf("loading tooltip = (%q, %q)", title, desc)
	}
	// Error without data
	if _, desc := BuildTooltip(p, ProviderResult{State: provider.StateError, Err: "boom   reason"}); desc != "Unavailable: boom reason" {
		t.Fatalf("error tooltip = %q", desc)
	}
	// Empty limits
	if _, desc := BuildTooltip(p, ProviderResult{HasData: true, State: provider.StateActive}); desc != "No usage data" {
		t.Fatalf("empty tooltip = %q", desc)
	}
	// Stale (prior limits + error)
	_, staleDesc := BuildTooltip(p, ProviderResult{
		HasData: true,
		State:   provider.StateStale,
		Err:     "timeout",
		Snapshot: provider.UsageSnapshot{
			Limits: []provider.UsageLimit{{Label: "Weekly", Used: 30, Total: 100, Unit: "%"}},
		},
	})
	if staleDesc != "Weekly: 30.0%\nStale: timeout" {
		t.Fatalf("stale tooltip = %q", staleDesc)
	}

	// compactReason truncation & whitespace collapse
	long := strings.Repeat("word ", 30)
	compacted := compactReason(long)
	if len([]rune(compacted)) > 72 || !strings.HasSuffix(compacted, "…") {
		t.Fatalf("compactReason = %q (len=%d)", compacted, len([]rune(compacted)))
	}

	// toggleString add / remove
	l := toggleString([]string{"codex", "gemini"}, "gemini")
	if len(l) != 1 || l[0] != "codex" {
		t.Fatalf("toggle remove got %v", l)
	}
	l = toggleString(l, "claude")
	if len(l) != 2 || l[1] != "claude" {
		t.Fatalf("toggle add got %v", l)
	}
}

func TestDBusMenuExtraMethods(t *testing.T) {
	m := NewDBusMenu(nil)
	clicked := make(chan int32, 2)
	m.Update([]MenuItemSpec{
		{Key: "a", Label: "Alpha", Enabled: true, Visible: true, OnClick: func() { clicked <- 1 }},
		{
			Key:     "sub",
			Label:   "Sub",
			Enabled: true,
			Visible: true,
			Children: []MenuItemSpec{
				{Key: "b", Label: "Beta", Enabled: true, Visible: true, OnClick: func() { clicked <- 2 }},
			},
		},
	})

	// recursionDepth=0 returns no children.
	_, root0, _ := m.GetLayout(0, 0, []string{"children-display"})
	if len(root0.Children) != 0 {
		t.Fatalf("expected 0 children with depth 0, got %d", len(root0.Children))
	}

	// Unknown parentID returns empty node.
	_, missing, _ := m.GetLayout(999, -1, nil)
	if missing.ID != 999 || len(missing.Children) != 0 {
		t.Fatalf("unexpected missing node: %+v", missing)
	}

	// Fetch real IDs.
	_, full, _ := m.GetLayout(0, -1, nil)
	idA := full.Children[0].Value().(LayoutItem).ID

	// GetGroupProperties & GetProperty
	gp, _ := m.GetGroupProperties([]int32{idA, 999}, []string{"label"})
	if len(gp) != 1 || gp[0].ID != idA || gp[0].Properties["label"].Value().(string) != "Alpha" {
		t.Fatalf("unexpected GetGroupProperties: %+v", gp)
	}
	val, _ := m.GetProperty(idA, "label")
	if val.Value().(string) != "Alpha" {
		t.Fatalf("GetProperty(label) = %v, want Alpha", val.Value())
	}
	if empty, _ := m.GetProperty(999, "label"); empty.Value().(string) != "" {
		t.Fatalf("expected empty variant for unknown ID")
	}

	// EventGroup triggers valid handler and reports missing IDs.
	errs, _ := m.EventGroup([]MenuEvent{
		{ID: idA, EventID: "clicked"},
		{ID: 999, EventID: "clicked"},
	})
	if len(errs) != 1 || errs[0] != 999 {
		t.Fatalf("EventGroup idErrors = %v, want [999]", errs)
	}
	select {
	case got := <-clicked:
		if got != 1 {
			t.Fatalf("clicked = %d, want 1", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("EventGroup click timed out")
	}

	// AboutToShow / AboutToShowGroup
	if need, _ := m.AboutToShow(0); need {
		t.Fatalf("expected AboutToShow false")
	}
	upd, errIDs, _ := m.AboutToShowGroup([]int32{0})
	if len(upd) != 0 || len(errIDs) != 0 {
		t.Fatalf("unexpected AboutToShowGroup: %v, %v", upd, errIDs)
	}
}

type stubTrayProvider struct {
	id    string
	name  string
	calls atomic.Int32
	fn    func(context.Context) (provider.UsageSnapshot, error)
}

func (s *stubTrayProvider) ID() string   { return s.id }
func (s *stubTrayProvider) Name() string { return s.name }
func (s *stubTrayProvider) Refresh(ctx context.Context) (provider.UsageSnapshot, error) {
	s.calls.Add(1)
	return s.fn(ctx)
}

func TestDaemonBuildMenuItemsAndRefreshAll(t *testing.T) {
	var failCodex atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})

	codexProv := &stubTrayProvider{
		id:   "codex",
		name: "Codex",
		fn: func(ctx context.Context) (provider.UsageSnapshot, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			if failCodex.Load() {
				return provider.UsageSnapshot{}, errors.New("network down")
			}
			return provider.UsageSnapshot{
				Timestamp: time.Now(),
				Limits:    []provider.UsageLimit{{Label: "Weekly", Used: 22, Total: 100, Unit: "%"}},
			}, nil
		},
	}
	disabledProv := &stubTrayProvider{
		id:   "claude",
		name: "Claude",
		fn: func(ctx context.Context) (provider.UsageSnapshot, error) {
			return provider.UsageSnapshot{}, nil
		},
	}

	cfg := config.Config{
		SelectedProvider: "codex",
		RefreshInterval:  "5m",
		IconTheme:        config.ThemeDark,
		Autostart:        true,
		EnabledProviders: []string{"codex"},
	}
	d := &daemon{
		version:  "v0.1.0",
		logger:   slog.Default(),
		allProvs: []provider.Provider{codexProv, disabledProv},
		provByID: map[string]provider.Provider{"codex": codexProv, "claude": disabledProv},
		cfg:      cfg,
		results:  make(map[string]ProviderResult),
	}

	// First refresh: test in-flight guard while codex is blocked.
	done := make(chan struct{})
	go func() {
		d.refreshAll(context.Background(), false)
		close(done)
	}()
	<-entered
	d.refreshAll(context.Background(), false) // must return immediately without incrementing calls
	close(release)
	<-done

	if codexProv.calls.Load() != 1 {
		t.Fatalf("expected 1 codex call (in-flight guard), got %d", codexProv.calls.Load())
	}
	if disabledProv.calls.Load() != 0 {
		t.Fatalf("disabled provider must not be refreshed, got %d calls", disabledProv.calls.Load())
	}

	d.mu.Lock()
	res1 := d.results["codex"]
	d.mu.Unlock()
	if !res1.HasData || res1.State != provider.StateActive {
		t.Fatalf("expected active snapshot, got %+v", res1)
	}

	// Second refresh fails -> transitions to StateStale preserving prior limits.
	release = make(chan struct{})
	close(release)
	failCodex.Store(true)
	d.refreshAll(context.Background(), false)

	d.mu.Lock()
	res2 := d.results["codex"]
	d.mu.Unlock()
	if !res2.HasData || res2.State != provider.StateStale || len(res2.Snapshot.Limits) != 1 || res2.Err != "network down" {
		t.Fatalf("expected stale result preserving snapshot, got %+v", res2)
	}

	// Verify buildMenuItems reflects selection, disabled omission, and strict int32 toggles.
	menu := d.buildMenuItems(cfg, map[string]ProviderResult{"codex": res2})
	var sawCodexChecked, sawClaude, sawSettings bool
	for _, it := range menu {
		if it.Key == "prov-codex" && it.Label == "✓ Codex" {
			sawCodexChecked = true
		}
		if it.Key == "prov-claude" {
			sawClaude = true
		}
		if it.Key == "settings" {
			sawSettings = true
			for _, sub := range it.Children {
				if sub.Key == "settings-autostart" && (sub.ToggleType != "checkmark" || sub.ToggleState != 1) {
					t.Fatalf("unexpected autostart toggle: %+v", sub)
				}
				if sub.Key == "settings-interval" {
					for _, opt := range sub.Children {
						if opt.Key == "interval-5m" && opt.ToggleState != 1 {
							t.Fatalf("expected interval-5m checked, got %+v", opt)
						}
					}
				}
				if sub.Key == "settings-theme" {
					for _, opt := range sub.Children {
						if opt.Key == "theme-dark" && opt.ToggleState != 1 {
							t.Fatalf("expected theme-dark checked, got %+v", opt)
						}
					}
				}
			}
		}
	}
	if !sawCodexChecked || sawClaude || !sawSettings {
		t.Fatalf("menu check failed: codex=%v claude=%v settings=%v", sawCodexChecked, sawClaude, sawSettings)
	}
}

func TestThresholdTrackerTransitions(t *testing.T) {
	tr := NewThresholdTracker()
	th := []int{80, 95}

	eval := func(pct float64, reset string) []NotifyMessage {
		return tr.Evaluate("codex", "Codex", []provider.UsageLimit{
			{Label: "Session", Used: pct, Total: 100, Unit: "%", ResetDescription: reset},
		}, th)
	}

	// Below threshold -> no alert.
	if msgs := eval(50, "Resets in 2h 0m"); len(msgs) != 0 {
		t.Fatalf("expected no alert at 50%%, got %+v", msgs)
	}
	// Crosses 80% -> 1 normal alert.
	msgs := eval(82, "Resets in 1h 30m")
	if len(msgs) != 1 || msgs[0].Critical || !strings.Contains(msgs[0].Summary, "82%") || !strings.Contains(msgs[0].Body, "80%") || !strings.Contains(msgs[0].Body, "Resets in 1h 30m") {
		t.Fatalf("unexpected 80%% alert: %+v", msgs)
	}
	// Stays at 85% -> no duplicate.
	if msgs := eval(85, "Resets in 1h 25m"); len(msgs) != 0 {
		t.Fatalf("expected no duplicate alert at 85%%, got %+v", msgs)
	}
	// Crosses 95% -> 1 critical alert.
	msgs = eval(96, "Resets in 1h 0m")
	if len(msgs) != 1 || !msgs[0].Critical || !strings.Contains(msgs[0].Body, "95%") {
		t.Fatalf("unexpected 95%% alert: %+v", msgs)
	}
	// Reset window drops usage to 5% -> watermark clears without alert.
	if msgs := eval(5, "Resets in 5h 0m"); len(msgs) != 0 {
		t.Fatalf("expected no alert on drop to 5%%, got %+v", msgs)
	}
	// Direct jump to 98% -> 1 critical alert only.
	msgs = eval(98, "Resets in 3h 0m")
	if len(msgs) != 1 || !msgs[0].Critical || !strings.Contains(msgs[0].Body, "95%") {
		t.Fatalf("expected single critical alert on jump to 98%%, got %+v", msgs)
	}
}

func TestDaemonNotificationsToggle(t *testing.T) {
	var sent []NotifyMessage
	prov := &stubTrayProvider{
		id:   "codex",
		name: "Codex",
		fn: func(ctx context.Context) (provider.UsageSnapshot, error) {
			return provider.UsageSnapshot{
				Timestamp: time.Now(),
				Limits:    []provider.UsageLimit{{Label: "Session", Used: 85, Total: 100, Unit: "%"}},
			}, nil
		},
	}

	cfg := config.Config{
		SelectedProvider: "codex",
		RefreshInterval:  "1m",
		IconTheme:        config.ThemeDark,
		Notifications:    true,
		NotifyThresholds: []int{80, 95},
		EnabledProviders: []string{"codex"},
	}
	d := &daemon{
		version:    "v0.2.0",
		logger:     slog.Default(),
		allProvs:   []provider.Provider{prov},
		provByID:   map[string]provider.Provider{"codex": prov},
		tracker:    NewThresholdTracker(),
		sendNotify: func(msg NotifyMessage) { sent = append(sent, msg) },
		cfg:        cfg,
		results:    make(map[string]ProviderResult),
	}

	d.refreshAll(context.Background(), false)
	if len(sent) != 1 || sent[0].Critical {
		t.Fatalf("expected 1 normal notification, got %+v", sent)
	}

	// Verify menu toggle exists and reflects state.
	menu := d.buildMenuItems(cfg, d.results)
	var found bool
	for _, it := range menu {
		if it.Key == "settings" {
			for _, sub := range it.Children {
				if sub.Key == "settings-notifications" {
					found = true
					if sub.ToggleType != "checkmark" || sub.ToggleState != 1 {
						t.Fatalf("unexpected notifications toggle: %+v", sub)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("settings-notifications toggle missing from menu")
	}

	// Disabled notifications suppress dispatch even for fresh tracker.
	sent = nil
	d.tracker = NewThresholdTracker()
	d.cfg.Notifications = false
	d.refreshAll(context.Background(), false)
	if len(sent) != 0 {
		t.Fatalf("expected notifications suppressed when disabled, got %+v", sent)
	}
}

func TestDaemonConfigHotReloadPreservesManualEdits(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	initial := config.DefaultConfig()
	if err := config.SaveTo(cfgPath, initial); err != nil {
		t.Fatalf("SaveTo initial: %v", err)
	}

	d := &daemon{
		version:     "v0.3.1",
		logger:      slog.Default(),
		allProvs:    []provider.Provider{provider.NewCodex()},
		provByID:    map[string]provider.Provider{"codex": provider.NewCodex()},
		configPath:  cfgPath,
		cfg:         initial,
		configMtime: statMtime(cfgPath),
		results:     make(map[string]ProviderResult),
	}

	// Simulate manual edit via "Open Config" with an updated mtime.
	edited := initial
	edited.NotifyThresholds = []int{60, 85}
	edited.RefreshInterval = "10m"
	if err := config.SaveTo(cfgPath, edited); err != nil {
		t.Fatalf("SaveTo edited: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(cfgPath, future, future); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// Simulate clicking Icon Theme -> Light in the tray menu.
	menu := d.buildMenuItems(d.cfg, d.results)
	var clickLight func()
	for _, it := range menu {
		if it.Key == "settings" {
			for _, sub := range it.Children {
				if sub.Key == "settings-theme" {
					for _, opt := range sub.Children {
						if opt.Key == "theme-light" {
							clickLight = opt.OnClick
						}
					}
				}
			}
		}
	}
	if clickLight == nil {
		t.Fatal("theme-light menu item not found")
	}
	clickLight()

	reloaded, err := config.LoadFrom(cfgPath)
	if err != nil {
		t.Fatalf("LoadFrom reloaded: %v", err)
	}
	if reloaded.IconTheme != config.ThemeLight {
		t.Fatalf("IconTheme = %q, want light", reloaded.IconTheme)
	}
	if !reflect.DeepEqual(reloaded.NotifyThresholds, []int{60, 85}) {
		t.Fatalf("manual NotifyThresholds edit was clobbered: %v", reloaded.NotifyThresholds)
	}
	if reloaded.RefreshInterval != "10m" {
		t.Fatalf("manual RefreshInterval edit was clobbered: %q", reloaded.RefreshInterval)
	}
}

func TestDaemonBackoffAndManualBypass(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var nextErr atomic.Pointer[error]
	err429 := errors.New("Claude usage API rate-limited (HTTP 429)")
	errNet := errors.New("connection reset")

	prov := &stubTrayProvider{
		id:   "codex",
		name: "Codex",
		fn: func(ctx context.Context) (provider.UsageSnapshot, error) {
			if ep := nextErr.Load(); ep != nil {
				return provider.UsageSnapshot{}, *ep
			}
			return provider.UsageSnapshot{
				Timestamp: now,
				Limits:    []provider.UsageLimit{{Label: "Weekly", Used: 10, Total: 100, Unit: "%"}},
			}, nil
		},
	}

	cfg := config.DefaultConfig()
	cfg.EnabledProviders = []string{"codex"}
	d := &daemon{
		version:  "v0.3.1",
		logger:   slog.Default(),
		allProvs: []provider.Provider{prov},
		provByID: map[string]provider.Provider{"codex": prov},
		now:      func() time.Time { return now },
		cfg:      cfg,
		results:  make(map[string]ProviderResult),
		backoff:  make(map[string]providerBackoff),
	}

	// HTTP 429 immediately backs off scheduled ticks.
	nextErr.Store(&err429)
	d.refreshAll(context.Background(), false)
	if prov.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", prov.calls.Load())
	}
	d.refreshAll(context.Background(), false)
	if prov.calls.Load() != 1 {
		t.Fatalf("scheduled tick should have backed off after 429, calls = %d", prov.calls.Load())
	}

	// Manual refresh clears backoff and runs immediately.
	nextErr.Store(nil)
	d.refreshAll(context.Background(), true)
	if prov.calls.Load() != 2 {
		t.Fatalf("manual refresh should bypass backoff, calls = %d", prov.calls.Load())
	}

	// Verify "Updated HH:MM" appears in menu items.
	menu := d.buildMenuItems(cfg, d.results)
	var sawUpdated bool
	wantLabel := "Updated " + now.Local().Format("15:04")
	for _, it := range menu {
		if it.Key == "last-updated" && it.Label == wantLabel && !it.Enabled {
			sawUpdated = true
		}
	}
	if !sawUpdated {
		t.Fatalf("expected disabled menu item %q in menu", wantLabel)
	}

	// Non-429 error retries once, then backs off on the 2nd consecutive error.
	nextErr.Store(&errNet)
	d.refreshAll(context.Background(), false) // 1st err -> no backoff yet
	d.refreshAll(context.Background(), false) // 2nd err -> backoff active
	d.refreshAll(context.Background(), false) // skipped!
	if prov.calls.Load() != 4 {
		t.Fatalf("expected 4 total calls (2 before + 2 consecutive errors, 3rd skipped), got %d", prov.calls.Load())
	}

	// Verify backoff cap at 30m.
	if got := computeBackoffDelay("HTTP 429", 10); got != 30*time.Minute {
		t.Fatalf("capped backoff = %v, want 30m", got)
	}
}

func TestDaemonMenuStatesAndClickHandlers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPIMAGE", "/opt/test.AppImage")

	p1 := &stubTrayProvider{id: "codex", name: "Codex", fn: func(context.Context) (provider.UsageSnapshot, error) { return provider.UsageSnapshot{}, nil }}
	p2 := &stubTrayProvider{id: "antigravity", name: "Antigravity", fn: func(context.Context) (provider.UsageSnapshot, error) { return provider.UsageSnapshot{}, nil }}
	p3 := &stubTrayProvider{id: "gemini", name: "Gemini", fn: func(context.Context) (provider.UsageSnapshot, error) { return provider.UsageSnapshot{}, nil }}
	p4 := &stubTrayProvider{id: "claude", name: "Claude", fn: func(context.Context) (provider.UsageSnapshot, error) { return provider.UsageSnapshot{}, nil }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfgPath, err := config.ConfigPath()
	if err != nil {
		t.Fatalf("ConfigPath: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.EnabledProviders = []string{"codex", "antigravity", "gemini", "claude"}
	if err := config.SaveTo(cfgPath, cfg); err != nil {
		t.Fatalf("SaveTo: %v", err)
	}

	d := &daemon{
		version:         "v0.3.1",
		logger:          slog.Default(),
		cancel:          cancel,
		allProvs:        []provider.Provider{p1, p2, p3, p4},
		provByID:        map[string]provider.Provider{"codex": p1, "antigravity": p2, "gemini": p3, "claude": p4},
		configPath:      cfgPath,
		cfg:             cfg,
		configMtime:     statMtime(cfgPath),
		manualRefreshCh: make(chan struct{}, 1),
		intervalResetCh: make(chan struct{}, 1),
		results: map[string]ProviderResult{
			// codex omitted -> loading state
			"antigravity": {State: provider.StateError, Err: "missing cli"},
			"gemini":      {HasData: true, State: provider.StateActive},
			"claude": {
				HasData: true,
				State:   provider.StateStale,
				Err:     "timeout",
				Snapshot: provider.UsageSnapshot{
					Timestamp: time.Now(),
					Limits:    []provider.UsageLimit{{Label: "Session", Used: 40, Total: 100, Unit: "%"}},
				},
			},
		},
	}

	findItem := func(items []MenuItemSpec, key string) (MenuItemSpec, bool) {
		for _, it := range items {
			if it.Key == key {
				return it, true
			}
			for _, sub := range it.Children {
				if sub.Key == key {
					return sub, true
				}
				for _, leaf := range sub.Children {
					if leaf.Key == key {
						return leaf, true
					}
				}
			}
		}
		return MenuItemSpec{}, false
	}

	menu := d.buildMenuItems(d.cfg, d.results)
	for _, wantKey := range []string{"stat-codex-loading", "stat-antigravity-err", "stat-gemini-empty", "stat-claude-stale"} {
		if _, ok := findItem(menu, wantKey); !ok {
			t.Fatalf("expected menu item %q", wantKey)
		}
	}

	// Click provider select, interval, provider toggle, theme, notifications, autostart, refresh-all, and quit.
	for _, k := range []string{"prov-claude", "interval-10m", "toggle-prov-gemini", "theme-dark", "settings-notifications", "settings-autostart", "refresh-all", "quit"} {
		it, ok := findItem(menu, k)
		if !ok || it.OnClick == nil {
			t.Fatalf("menu item %q missing or has nil OnClick", k)
		}
		it.OnClick()
	}

	if ctx.Err() == nil {
		t.Fatal("expected Quit OnClick to cancel context")
	}
	reloaded, err := config.LoadFrom(cfgPath)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if reloaded.SelectedProvider != "claude" || reloaded.RefreshInterval != "10m" || reloaded.IconTheme != config.ThemeDark || reloaded.Notifications || !reloaded.Autostart || reloaded.IsProviderEnabled("gemini") {
		t.Fatalf("unexpected config after click handlers: %+v", reloaded)
	}
}

func TestDaemonLoopTickerAndReset(t *testing.T) {
	var calls atomic.Int32
	prov := &stubTrayProvider{
		id:   "codex",
		name: "Codex",
		fn: func(ctx context.Context) (provider.UsageSnapshot, error) {
			calls.Add(1)
			return provider.UsageSnapshot{Timestamp: time.Now()}, nil
		},
	}

	cfg := config.DefaultConfig()
	cfg.RefreshInterval = "20ms"
	cfg.EnabledProviders = []string{"codex"}

	d := &daemon{
		version:         "v0.3.1",
		logger:          slog.Default(),
		allProvs:        []provider.Provider{prov},
		provByID:        map[string]provider.Provider{"codex": prov},
		cfg:             cfg,
		results:         make(map[string]ProviderResult),
		backoff:         make(map[string]providerBackoff),
		manualRefreshCh: make(chan struct{}, 1),
		intervalResetCh: make(chan struct{}, 1),
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.loop(ctx)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if calls.Load() < 2 {
		cancel()
		<-done
		t.Fatalf("expected ticker to trigger >=2 refreshes, got %d", calls.Load())
	}

	// Switch to manual and confirm triggerIntervalReset + triggerRefresh still work.
	d.mu.Lock()
	d.cfg.RefreshInterval = config.IntervalManual
	d.mu.Unlock()
	d.triggerIntervalReset()
	before := calls.Load()
	d.triggerRefresh()

	deadline = time.Now().Add(2 * time.Second)
	for calls.Load() <= before && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if calls.Load() <= before {
		cancel()
		<-done
		t.Fatal("expected manual triggerRefresh to run after switching to manual")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not exit on context cancel")
	}
}
