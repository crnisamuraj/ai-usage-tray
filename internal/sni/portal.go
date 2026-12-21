package sni

import (
	"context"
	"fmt"
	"strings"

	"github.com/godbus/dbus/v5"

	"github.com/crnisamuraj/ai-usage-tray/internal/config"
	"github.com/crnisamuraj/ai-usage-tray/internal/icon"
)

const (
	portalDest        = "org.freedesktop.portal.Desktop"
	portalPath        = "/org/freedesktop/portal/desktop"
	portalSettingsIf  = "org.freedesktop.portal.Settings"
	portalAppearance  = "org.freedesktop.appearance"
	portalColorScheme = "color-scheme"
)

// DetectColorScheme queries org.freedesktop.portal.Settings for the desktop color scheme.
// Values: 0 = no preference, 1 = dark, 2 = light.
func DetectColorScheme(conn *dbus.Conn) (uint32, error) {
	obj := conn.Object(portalDest, dbus.ObjectPath(portalPath))
	call := obj.Call(portalSettingsIf+".Read", 0, portalAppearance, portalColorScheme)
	if call.Err != nil {
		return 0, fmt.Errorf("portal Settings.Read failed: %w", call.Err)
	}
	if len(call.Body) == 0 {
		return 0, fmt.Errorf("portal Settings.Read returned empty body")
	}
	scheme, ok := unwrapUint32Variant(call.Body[0])
	if !ok {
		return 0, fmt.Errorf("unexpected portal color-scheme payload: %T (%v)", call.Body[0], call.Body[0])
	}
	return scheme, nil
}

// WatchColorScheme listens for SettingChanged signals on org.freedesktop.appearance/color-scheme
// and invokes onChange until ctx is canceled.
func WatchColorScheme(ctx context.Context, conn *dbus.Conn, onChange func(uint32)) error {
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(portalSettingsIf),
		dbus.WithMatchMember("SettingChanged"),
		dbus.WithMatchObjectPath(dbus.ObjectPath(portalPath)),
		dbus.WithMatchArg(0, portalAppearance),
		dbus.WithMatchArg(1, portalColorScheme),
	); err != nil {
		return fmt.Errorf("subscribe to portal SettingChanged: %w", err)
	}

	ch := make(chan *dbus.Signal, 8)
	conn.Signal(ch)

	go func() {
		defer conn.RemoveSignal(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case sig, ok := <-ch:
				if !ok || sig == nil {
					return
				}
				if sig.Name != portalSettingsIf+".SettingChanged" || len(sig.Body) < 3 {
					continue
				}
				ns, ok1 := sig.Body[0].(string)
				key, ok2 := sig.Body[1].(string)
				if !ok1 || !ok2 || ns != portalAppearance || key != portalColorScheme {
					continue
				}
				if scheme, ok := unwrapUint32Variant(sig.Body[2]); ok && onChange != nil {
					onChange(scheme)
				}
			}
		}
	}()
	return nil
}

// ResolveTheme maps config icon_theme ("auto", "light", "dark") and portal color-scheme
// to the concrete icon rendering theme.
func ResolveTheme(setting string, portalScheme uint32) icon.Theme {
	switch strings.ToLower(strings.TrimSpace(setting)) {
	case config.ThemeLight:
		return icon.ThemeLightPanel
	case config.ThemeDark:
		return icon.ThemeDarkPanel
	default:
		// portalScheme == 2 means light mode -> draw dark bars on light panel.
		if portalScheme == 2 {
			return icon.ThemeLightPanel
		}
		return icon.ThemeDarkPanel
	}
}

// unwrapUint32Variant recursively unwraps nested dbus.Variant values (portal Read
// returns a double-wrapped variant `<<uint32 1>>`, whereas SettingChanged emits one).
func unwrapUint32Variant(v any) (uint32, bool) {
	for {
		switch x := v.(type) {
		case dbus.Variant:
			v = x.Value()
		case uint32:
			return x, true
		case int32:
			if x >= 0 {
				return uint32(x), true
			}
			return 0, false
		case uint64:
			return uint32(x), true
		case int:
			if x >= 0 {
				return uint32(x), true
			}
			return 0, false
		default:
			return 0, false
		}
	}
}
