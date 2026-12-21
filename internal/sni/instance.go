package sni

import (
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
)

// WellKnownName is the session D-Bus name used to enforce a single tray instance.
const WellKnownName = "io.github.crnisamuraj.AiUsageTray"

// ErrAlreadyRunning is returned when another ai-usage-tray instance owns WellKnownName.
var ErrAlreadyRunning = errors.New("ai-usage-tray is already running")

// AcquireSingleInstance acquires WellKnownName with NameFlagDoNotQueue.
func AcquireSingleInstance(conn *dbus.Conn) error {
	reply, err := conn.RequestName(WellKnownName, dbus.NameFlagDoNotQueue)
	if err != nil {
		return fmt.Errorf("request D-Bus name %s: %w", WellKnownName, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return ErrAlreadyRunning
	}
	return nil
}
