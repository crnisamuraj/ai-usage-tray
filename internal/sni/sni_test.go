package sni

import (
	"strings"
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
	p := provider.NewCodex()
	res := ProviderResult{
		HasData: true,
		State:   provider.StateActive,
		Snapshot: provider.UsageSnapshot{
			Timestamp: time.Now(),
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
	want := "Session: 12.0% (Resets in 3h 41m)\nWeekly: 28.0% (Resets in 4d 17h)"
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
