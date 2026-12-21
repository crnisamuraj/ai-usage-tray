package sni

import (
	"fmt"
	"sync"

	"github.com/godbus/dbus/v5"

	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
)

const (
	notifyDest = "org.freedesktop.Notifications"
	notifyPath = dbus.ObjectPath("/org/freedesktop/Notifications")
	notifyIf   = "org.freedesktop.Notifications"
)

// NotifyMessage describes a desktop threshold alert sent via org.freedesktop.Notifications.
type NotifyMessage struct {
	Summary  string
	Body     string
	Critical bool
}

// SendNotification dispatches a notification using the Freedesktop Notifications D-Bus spec
// (signature susssasa{sv}i) and returns the server-assigned notification ID.
func SendNotification(conn *dbus.Conn, msg NotifyMessage) (uint32, error) {
	urgency := byte(1) // normal
	if msg.Critical {
		urgency = 2 // critical
	}
	hints := map[string]dbus.Variant{
		"urgency": dbus.MakeVariant(urgency),
	}

	obj := conn.Object(notifyDest, notifyPath)
	var id uint32
	call := obj.Call(
		notifyIf+".Notify",
		0,
		"ai-usage-tray",
		uint32(0),
		"ai-usage-tray",
		msg.Summary,
		msg.Body,
		[]string{},
		hints,
		int32(-1),
	)
	if err := call.Store(&id); err != nil {
		return 0, fmt.Errorf("send desktop notification: %w", err)
	}
	return id, nil
}

// ThresholdTracker deduplicates threshold alerts per provider/limit and resets the
// watermark automatically when usage drops after a rate-limit window reset.
type ThresholdTracker struct {
	mu        sync.Mutex
	lastLevel map[string]int
}

// NewThresholdTracker returns an empty ThresholdTracker.
func NewThresholdTracker() *ThresholdTracker {
	return &ThresholdTracker{
		lastLevel: make(map[string]int),
	}
}

// Evaluate checks limits against thresholds and returns any newly crossed alert messages.
func (t *ThresholdTracker) Evaluate(providerID, providerName string, limits []provider.UsageLimit, thresholds []int) []NotifyMessage {
	if len(limits) == 0 || len(thresholds) == 0 {
		return nil
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	var msgs []NotifyMessage
	for _, lim := range limits {
		pct := lim.Percent()
		crossed := 0
		for _, th := range thresholds {
			if th >= 1 && th <= 100 && pct >= float64(th) && th > crossed {
				crossed = th
			}
		}

		key := providerID + "\x00" + lim.Label
		prev := t.lastLevel[key]
		if crossed <= prev {
			t.lastLevel[key] = crossed
			continue
		}
		t.lastLevel[key] = crossed

		body := fmt.Sprintf("Reached %d%% usage threshold", crossed)
		if lim.ResetDescription != "" {
			body += fmt.Sprintf(" (%s)", lim.ResetDescription)
		}
		msgs = append(msgs, NotifyMessage{
			Summary:  fmt.Sprintf("%s %s at %.0f%%", providerName, lim.Label, pct),
			Body:     body,
			Critical: crossed >= 95,
		})
	}
	return msgs
}
