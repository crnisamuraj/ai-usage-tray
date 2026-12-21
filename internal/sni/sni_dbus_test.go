package sni

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/crnisamuraj/ai-usage-tray/internal/icon"
	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
)

func startPrivateDBus(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon not installed; skipping D-Bus integration test")
	}

	cmd := exec.Command(bin, "--session", "--print-address=1", "--nofork")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("dbus-daemon stdout pipe: %v", err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		t.Fatalf("start dbus-daemon: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read dbus-daemon address: %v", err)
	}
	addr := strings.TrimSpace(line)
	if addr == "" {
		t.Fatal("dbus-daemon printed empty address")
	}
	return addr
}

func dialPrivateBus(t *testing.T, addr string) *dbus.Conn {
	t.Helper()
	conn, err := dbus.Dial(addr)
	if err != nil {
		t.Fatalf("dbus.Dial: %v", err)
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		t.Fatalf("conn.Auth: %v", err)
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()
		t.Fatalf("conn.Hello: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
	})
	return conn
}

func TestSingleInstanceDBus(t *testing.T) {
	addr := startPrivateDBus(t)
	conn1 := dialPrivateBus(t, addr)
	conn2 := dialPrivateBus(t, addr)

	if err := AcquireSingleInstance(conn1); err != nil {
		t.Fatalf("conn1 AcquireSingleInstance failed: %v", err)
	}
	if err := AcquireSingleInstance(conn2); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("conn2 AcquireSingleInstance = %v, want ErrAlreadyRunning", err)
	}
	if err := conn1.Close(); err != nil {
		t.Fatalf("conn1 Close failed: %v", err)
	}
	// After primary owner disconnects, conn2 can acquire the name.
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := AcquireSingleInstance(conn2)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("conn2 failed to acquire after conn1 close: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSNIItemAndDBusMenuOverDBus(t *testing.T) {
	addr := startPrivateDBus(t)
	server := dialPrivateBus(t, addr)
	client := dialPrivateBus(t, addr)

	refreshed := make(chan struct{}, 1)
	clicked := make(chan struct{}, 1)

	menu := NewDBusMenu(server)
	if err := menu.Export(); err != nil {
		t.Fatalf("menu.Export: %v", err)
	}
	menu.Update([]MenuItemSpec{
		{
			Key:         "refresh",
			Label:       "Refresh_Now",
			Enabled:     true,
			Visible:     true,
			ToggleType:  "checkmark",
			ToggleState: 1,
			OnClick:     func() { clicked <- struct{}{} },
		},
	})

	item := NewItem(server, func() { refreshed <- struct{}{} })
	initPixmaps := icon.Render(nil, icon.ThemeDarkPanel)
	if err := item.Export(initPixmaps, Tooltip{Title: "Codex", Description: "Loading…"}); err != nil {
		t.Fatalf("item.Export: %v", err)
	}

	// Subscribe client to SNI signals before emitting updates.
	if err := client.AddMatchSignal(
		dbus.WithMatchInterface(SNIInterface),
		dbus.WithMatchObjectPath(SNIObjectPath),
	); err != nil {
		t.Fatalf("AddMatchSignal: %v", err)
	}
	sigCh := make(chan *dbus.Signal, 16)
	client.Signal(sigCh)
	defer client.RemoveSignal(sigCh)

	sniObj := client.Object(item.BusName(), SNIObjectPath)

	// Verify strict property wire types via GetAll.
	var props map[string]dbus.Variant
	if err := sniObj.Call("org.freedesktop.DBus.Properties.GetAll", 0, SNIInterface).Store(&props); err != nil {
		t.Fatalf("SNI Properties.GetAll: %v", err)
	}
	if b, ok := props["ItemIsMenu"].Value().(bool); !ok || !b {
		t.Fatalf("ItemIsMenu = %T(%v), want bool(true)", props["ItemIsMenu"].Value(), props["ItemIsMenu"].Value())
	}
	if s, ok := props["IconName"].Value().(string); !ok || s != "" {
		t.Fatalf("IconName = %T(%q), want empty string", props["IconName"].Value(), props["IconName"].Value())
	}
	if w, ok := props["WindowId"].Value().(int32); !ok || w != 0 {
		t.Fatalf("WindowId = %T(%v), want int32(0)", props["WindowId"].Value(), props["WindowId"].Value())
	}
	if p, ok := props["Menu"].Value().(dbus.ObjectPath); !ok || p != MenuObjectPath {
		t.Fatalf("Menu = %T(%v), want %v", props["Menu"].Value(), props["Menu"].Value(), MenuObjectPath)
	}
	if c, ok := props["Category"].Value().(string); !ok || c != "ApplicationStatus" {
		t.Fatalf("Category = %T(%v), want ApplicationStatus", props["Category"].Value(), props["Category"].Value())
	}

	// Verify SetIcon / SetTooltip emit once and deduplicate identical updates.
	limits := []provider.UsageLimit{{Label: "Weekly", Used: 25, Total: 100, Unit: "%"}}
	key := icon.RenderKey(limits, icon.ThemeDarkPanel)
	item.SetIcon(key, icon.Render(limits, icon.ThemeDarkPanel))
	item.SetIcon(key, icon.Render(limits, icon.ThemeDarkPanel)) // duplicate: no signal
	item.SetTooltip("Codex", "Weekly: 25.0%")
	item.SetTooltip("Codex", "Weekly: 25.0%") // duplicate: no signal

	var iconSignals, ttSignals int
	deadline := time.After(250 * time.Millisecond)
collectLoop:
	for {
		select {
		case sig := <-sigCh:
			switch sig.Name {
			case SNIInterface + ".NewIcon":
				iconSignals++
			case SNIInterface + ".NewToolTip":
				ttSignals++
			}
		case <-deadline:
			break collectLoop
		}
	}
	if iconSignals != 1 || ttSignals != 1 {
		t.Fatalf("expected 1 NewIcon and 1 NewToolTip signal, got icon=%d tooltip=%d", iconSignals, ttSignals)
	}

	// SecondaryActivate triggers async refresh callback.
	if err := sniObj.Call(SNIInterface+".SecondaryActivate", 0, int32(0), int32(0)).Err; err != nil {
		t.Fatalf("SecondaryActivate: %v", err)
	}
	select {
	case <-refreshed:
	case <-time.After(2 * time.Second):
		t.Fatal("SecondaryActivate callback did not fire")
	}

	// Verify Activate, ContextMenu, Scroll no-ops succeed cleanly.
	for _, call := range []*dbus.Call{
		sniObj.Call(SNIInterface+".Activate", 0, int32(0), int32(0)),
		sniObj.Call(SNIInterface+".ContextMenu", 0, int32(0), int32(0)),
		sniObj.Call(SNIInterface+".Scroll", 0, int32(1), "vertical"),
	} {
		if call.Err != nil {
			t.Fatalf("SNI method failed: %v", call.Err)
		}
	}

	// Verify DBusMenu GetLayout & Event over real D-Bus wire encoding.
	menuObj := client.Object(item.BusName(), MenuObjectPath)
	var rev uint32
	var layout LayoutItem
	if err := menuObj.Call(MenuInterface+".GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &layout); err != nil {
		t.Fatalf("DBusMenu.GetLayout over wire: %v", err)
	}
	if rev < 1 || len(layout.Children) != 1 {
		t.Fatalf("unexpected wire layout: rev=%d children=%d", rev, len(layout.Children))
	}
	var child LayoutItem
	if err := dbus.Store([]any{layout.Children[0].Value()}, &child); err != nil {
		t.Fatalf("decode child LayoutItem from wire variant: %v", err)
	}
	if got := child.Properties["label"].Value().(string); got != "Refresh__Now" {
		t.Fatalf("wire escaped label = %q, want Refresh__Now", got)
	}
	if ts, ok := child.Properties["toggle-state"].Value().(int32); !ok || ts != 1 {
		t.Fatalf("wire toggle-state = %T(%v), want int32(1)", child.Properties["toggle-state"].Value(), child.Properties["toggle-state"].Value())
	}

	if err := menuObj.Call(MenuInterface+".Event", 0, child.ID, "clicked", dbus.MakeVariant(""), uint32(0)).Err; err != nil {
		t.Fatalf("DBusMenu.Event over wire: %v", err)
	}
	select {
	case <-clicked:
	case <-time.After(2 * time.Second):
		t.Fatal("DBusMenu wire click callback did not fire")
	}

	var needUpdate bool
	if err := menuObj.Call(MenuInterface+".AboutToShow", 0, int32(0)).Store(&needUpdate); err != nil {
		t.Fatalf("DBusMenu.AboutToShow: %v", err)
	}
}

type fakeWatcher struct {
	ch chan string
}

func (f *fakeWatcher) RegisterStatusNotifierItem(service string) *dbus.Error {
	f.ch <- service
	return nil
}

func TestWatcherAutoRegisterAndReconnect(t *testing.T) {
	addr := startPrivateDBus(t)
	itemConn := dialPrivateBus(t, addr)
	watcher1Conn := dialPrivateBus(t, addr)
	watcher2Conn := dialPrivateBus(t, addr)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const itemBusName = "org.kde.StatusNotifierItem-99999-1"
	if err := WatchAndRegister(ctx, itemConn, itemBusName, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("WatchAndRegister: %v", err)
	}

	// Start watcher #1 AFTER WatchAndRegister (autostart race).
	w1 := &fakeWatcher{ch: make(chan string, 2)}
	if err := watcher1Conn.Export(w1, dbus.ObjectPath(watcherPath), watcherIf); err != nil {
		t.Fatalf("export watcher1: %v", err)
	}
	if _, err := watcher1Conn.RequestName(watcherDest, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("watcher1 RequestName: %v", err)
	}
	select {
	case got := <-w1.ch:
		if got != itemBusName {
			t.Fatalf("watcher1 received %q, want %q", got, itemBusName)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WatchAndRegister did not register with late-starting watcher1")
	}

	// Simulate panel restart: watcher1 releases name, watcher2 claims it.
	if _, err := watcher1Conn.ReleaseName(watcherDest); err != nil {
		t.Fatalf("watcher1 ReleaseName: %v", err)
	}
	w2 := &fakeWatcher{ch: make(chan string, 2)}
	if err := watcher2Conn.Export(w2, dbus.ObjectPath(watcherPath), watcherIf); err != nil {
		t.Fatalf("export watcher2: %v", err)
	}
	if _, err := watcher2Conn.RequestName(watcherDest, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("watcher2 RequestName: %v", err)
	}
	select {
	case got := <-w2.ch:
		if got != itemBusName {
			t.Fatalf("watcher2 received %q, want %q", got, itemBusName)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WatchAndRegister did not re-register after watcher restart")
	}
}

type fakePortalSettings struct {
	scheme uint32
}

func (f *fakePortalSettings) Read(namespace, key string) (dbus.Variant, *dbus.Error) {
	if namespace == portalAppearance && key == portalColorScheme {
		// Mirror xdg-desktop-portal's real double-wrapped variant reply.
		return dbus.MakeVariant(dbus.MakeVariant(f.scheme)), nil
	}
	return dbus.MakeVariant(uint32(0)), nil
}

func TestPortalColorSchemeReadAndWatch(t *testing.T) {
	addr := startPrivateDBus(t)
	portalConn := dialPrivateBus(t, addr)
	clientConn := dialPrivateBus(t, addr)

	ps := &fakePortalSettings{scheme: 2}
	if err := portalConn.Export(ps, dbus.ObjectPath(portalPath), portalSettingsIf); err != nil {
		t.Fatalf("export fake portal: %v", err)
	}
	if _, err := portalConn.RequestName(portalDest, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("portal RequestName: %v", err)
	}

	got, err := DetectColorScheme(clientConn)
	if err != nil {
		t.Fatalf("DetectColorScheme: %v", err)
	}
	if got != 2 {
		t.Fatalf("DetectColorScheme = %d, want 2", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	changed := make(chan uint32, 2)
	if err := WatchColorScheme(ctx, clientConn, func(s uint32) {
		changed <- s
	}); err != nil {
		t.Fatalf("WatchColorScheme: %v", err)
	}

	if err := portalConn.Emit(dbus.ObjectPath(portalPath), portalSettingsIf+".SettingChanged",
		portalAppearance, portalColorScheme, dbus.MakeVariant(uint32(1))); err != nil {
		t.Fatalf("Emit SettingChanged: %v", err)
	}

	select {
	case s := <-changed:
		if s != 1 {
			t.Fatalf("SettingChanged scheme = %d, want 1", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WatchColorScheme did not receive SettingChanged signal")
	}
}

type fakeNotifyCall struct {
	appName string
	summary string
	body    string
	urgency byte
}

type fakeNotifier struct {
	mu     sync.Mutex
	nextID uint32
	calls  []fakeNotifyCall
}

func (f *fakeNotifier) Notify(appName string, replacesID uint32, appIcon, summary, body string, actions []string, hints map[string]dbus.Variant, timeout int32) (uint32, *dbus.Error) {
	var urg byte
	if v, ok := hints["urgency"]; ok {
		if b, ok := v.Value().(byte); ok {
			urg = b
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.calls = append(f.calls, fakeNotifyCall{
		appName: appName,
		summary: summary,
		body:    body,
		urgency: urg,
	})
	return f.nextID, nil
}

func (f *fakeNotifier) snapshot() []fakeNotifyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeNotifyCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func TestSendNotificationOverDBus(t *testing.T) {
	addr := startPrivateDBus(t)
	srvConn := dialPrivateBus(t, addr)
	cliConn := dialPrivateBus(t, addr)

	n := &fakeNotifier{}
	if err := srvConn.Export(n, notifyPath, notifyIf); err != nil {
		t.Fatalf("export fake notifier: %v", err)
	}
	if _, err := srvConn.RequestName(notifyDest, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("notifier RequestName: %v", err)
	}

	id1, err := SendNotification(cliConn, NotifyMessage{Summary: "Codex Session at 82%", Body: "Reached 80% usage threshold", Critical: false})
	if err != nil {
		t.Fatalf("normal SendNotification failed: %v", err)
	}
	id2, err := SendNotification(cliConn, NotifyMessage{Summary: "Codex Session at 96%", Body: "Reached 95% usage threshold", Critical: true})
	if err != nil {
		t.Fatalf("critical SendNotification failed: %v", err)
	}
	calls := n.snapshot()
	if id1 != 1 || id2 != 2 || len(calls) != 2 {
		t.Fatalf("unexpected notification IDs/calls: id1=%d id2=%d calls=%d", id1, id2, len(calls))
	}
	if calls[0].appName != "ai-usage-tray" || calls[0].urgency != 1 {
		t.Fatalf("unexpected normal call: %+v", calls[0])
	}
	if calls[1].appName != "ai-usage-tray" || calls[1].urgency != 2 {
		t.Fatalf("unexpected critical call: %+v", calls[1])
	}
}

func TestWatchWakeFromSleepOverDBus(t *testing.T) {
	addr := startPrivateDBus(t)
	srvConn := dialPrivateBus(t, addr)
	cliConn := dialPrivateBus(t, addr)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	woke := make(chan struct{}, 2)
	if err := WatchWakeFromSleep(ctx, cliConn, 25*time.Millisecond, func() {
		woke <- struct{}{}
	}); err != nil {
		t.Fatalf("WatchWakeFromSleep: %v", err)
	}

	// PrepareForSleep(true) = going to sleep -> must NOT trigger wake callback.
	if err := srvConn.Emit(logindPath, logindManagerIf+".PrepareForSleep", true); err != nil {
		t.Fatalf("emit sleep=true: %v", err)
	}
	select {
	case <-woke:
		t.Fatal("wake callback must not fire when entering sleep")
	case <-time.After(100 * time.Millisecond):
	}

	// PrepareForSleep(false) = resumed from sleep -> MUST trigger wake callback.
	if err := srvConn.Emit(logindPath, logindManagerIf+".PrepareForSleep", false); err != nil {
		t.Fatalf("emit sleep=false: %v", err)
	}
	select {
	case <-woke:
	case <-time.After(2 * time.Second):
		t.Fatal("wake callback did not fire after PrepareForSleep(false)")
	}
}

func TestRunTrayEndToEndOverDBus(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	addr := startPrivateDBus(t)
	helperConn := dialPrivateBus(t, addr)
	trayConn := dialPrivateBus(t, addr)
	sysConn := dialPrivateBus(t, addr)
	dupConn := dialPrivateBus(t, addr)
	clientConn := dialPrivateBus(t, addr)

	// Export fake StatusNotifierWatcher and fake portal Settings before starting tray.
	watcher := &fakeWatcher{ch: make(chan string, 4)}
	if err := helperConn.Export(watcher, dbus.ObjectPath(watcherPath), watcherIf); err != nil {
		t.Fatalf("export fake watcher: %v", err)
	}
	if _, err := helperConn.RequestName(watcherDest, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("request watcher name: %v", err)
	}
	portal := &fakePortalSettings{scheme: 2}
	if err := helperConn.Export(portal, dbus.ObjectPath(portalPath), portalSettingsIf); err != nil {
		t.Fatalf("export fake portal: %v", err)
	}
	if _, err := helperConn.RequestName(portalDest, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("request portal name: %v", err)
	}

	stub := &stubTrayProvider{
		id:   "codex",
		name: "Codex",
		fn: func(ctx context.Context) (provider.UsageSnapshot, error) {
			return provider.UsageSnapshot{
				Timestamp: time.Now(),
				Limits:    []provider.UsageLimit{{Label: "Weekly", Used: 15, Total: 100, Unit: "%"}},
			}, nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- runTrayWithConns(ctx, trayConn, sysConn, "v0.3.1", slog.New(slog.NewTextHandler(io.Discard, nil)), []provider.Provider{stub})
	}()

	var itemBusName string
	select {
	case itemBusName = <-watcher.ch:
	case <-time.After(3 * time.Second):
		t.Fatal("RunTray did not register with StatusNotifierWatcher")
	}

	// Second instance must fail cleanly with ErrAlreadyRunning.
	if err := runTrayWithConns(ctx, dupConn, nil, "v0.3.1", slog.New(slog.NewTextHandler(io.Discard, nil)), []provider.Provider{stub}); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second instance err = %v, want ErrAlreadyRunning", err)
	}

	// Poll DBusMenu GetLayout until stub snapshot renders, then click Quit.
	menuObj := clientConn.Object(itemBusName, MenuObjectPath)
	var quitID int32
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var rev uint32
		var layout LayoutItem
		if err := menuObj.Call(MenuInterface+".GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &layout); err == nil {
			var sawStat bool
			for _, v := range layout.Children {
				var child LayoutItem
				if err := dbus.Store([]any{v.Value()}, &child); err != nil {
					continue
				}
				lbl, _ := child.Properties["label"].Value().(string)
				if strings.Contains(lbl, "Weekly: 15.0%") {
					sawStat = true
				}
				if lbl == "Quit" {
					quitID = child.ID
				}
			}
			if sawStat && quitID != 0 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if quitID == 0 {
		t.Fatal("did not observe rendered Weekly: 15.0% and Quit item in DBusMenu")
	}

	if err := menuObj.Call(MenuInterface+".Event", 0, quitID, "clicked", dbus.MakeVariant(""), uint32(0)).Err; err != nil {
		t.Fatalf("click Quit: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runTrayWithConns exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runTrayWithConns did not shut down after Quit click")
	}
}
