package sni

import (
	"context"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	logindDest      = "org.freedesktop.login1"
	logindPath      = dbus.ObjectPath("/org/freedesktop/login1")
	logindManagerIf = "org.freedesktop.login1.Manager"
)

// WatchWakeFromSleep listens to org.freedesktop.login1.Manager.PrepareForSleep on the
// system D-Bus and invokes onWake after delay when resuming from sleep (start == false).
func WatchWakeFromSleep(ctx context.Context, conn *dbus.Conn, delay time.Duration, onWake func()) error {
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(logindManagerIf),
		dbus.WithMatchMember("PrepareForSleep"),
		dbus.WithMatchObjectPath(logindPath),
	); err != nil {
		return fmt.Errorf("subscribe to logind PrepareForSleep: %w", err)
	}

	ch := make(chan *dbus.Signal, 8)
	conn.Signal(ch)

	go func() {
		defer conn.RemoveSignal(ch)
		var timer *time.Timer
		var timerCh <-chan time.Time
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()

		for {
			select {
			case <-ctx.Done():
				return
			case <-timerCh:
				timer = nil
				timerCh = nil
				if onWake != nil {
					onWake()
				}
			case sig, ok := <-ch:
				if !ok || sig == nil {
					return
				}
				if sig.Name != logindManagerIf+".PrepareForSleep" || len(sig.Body) < 1 {
					continue
				}
				sleeping, ok := sig.Body[0].(bool)
				if !ok || sleeping {
					continue
				}
				if delay <= 0 {
					if onWake != nil {
						onWake()
					}
					continue
				}
				if timer != nil {
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(delay)
				} else {
					timer = time.NewTimer(delay)
					timerCh = timer.C
				}
			}
		}
	}()
	return nil
}
