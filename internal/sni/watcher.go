package sni

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/godbus/dbus/v5"
)

const (
	watcherDest   = "org.kde.StatusNotifierWatcher"
	watcherPath   = "/StatusNotifierWatcher"
	watcherIf     = "org.kde.StatusNotifierWatcher"
	dbusDest      = "org.freedesktop.DBus"
	dbusPath      = "/org/freedesktop/DBus"
	dbusInterface = "org.freedesktop.DBus"
)

// WatchAndRegister subscribes to NameOwnerChanged for org.kde.StatusNotifierWatcher
// BEFORE making the initial RegisterStatusNotifierItem call, ensuring autostart races
// and panel restarts (plasmashell --replace, Waybar reload, etc.) re-register cleanly.
func WatchAndRegister(ctx context.Context, conn *dbus.Conn, itemBusName string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}

	if err := conn.AddMatchSignal(
		dbus.WithMatchSender(dbusDest),
		dbus.WithMatchInterface(dbusInterface),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchObjectPath(dbus.ObjectPath(dbusPath)),
		dbus.WithMatchArg(0, watcherDest),
	); err != nil {
		return fmt.Errorf("subscribe to watcher NameOwnerChanged: %w", err)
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
				if sig.Name != dbusInterface+".NameOwnerChanged" || len(sig.Body) < 3 {
					continue
				}
				name, ok0 := sig.Body[0].(string)
				newOwner, ok2 := sig.Body[2].(string)
				if !ok0 || !ok2 || name != watcherDest || newOwner == "" {
					continue
				}
				logger.Info("StatusNotifierWatcher appeared; registering tray item", "owner", newOwner)
				if err := registerWithWatcher(conn, itemBusName); err != nil {
					logger.Warn("failed to re-register with StatusNotifierWatcher", "err", err)
				}
			}
		}
	}()

	if err := registerWithWatcher(conn, itemBusName); err != nil {
		logger.Warn("StatusNotifierWatcher unavailable at startup; will register when it appears", "err", err)
	}
	return nil
}

func registerWithWatcher(conn *dbus.Conn, itemBusName string) error {
	obj := conn.Object(watcherDest, dbus.ObjectPath(watcherPath))
	call := obj.Call(watcherIf+".RegisterStatusNotifierItem", 0, itemBusName)
	return call.Err
}
