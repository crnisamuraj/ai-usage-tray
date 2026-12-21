package sni

import (
	"fmt"
	"os"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/crnisamuraj/ai-usage-tray/internal/icon"
)

const (
	SNIObjectPath = dbus.ObjectPath("/StatusNotifierItem")
	SNIInterface  = "org.kde.StatusNotifierItem"
)

// Pixmap matches D-Bus SNI's a(iiay) struct (width, height, big-endian ARGB32 bytes).
type Pixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

// Tooltip matches D-Bus SNI's (sa(iiay)ss) struct.
// Title and Description use plain text with '\n' only (no HTML tags).
type Tooltip struct {
	IconName    string
	Pixmaps     []Pixmap
	Title       string
	Description string
}

// Item exports org.kde.StatusNotifierItem on the session D-Bus.
type Item struct {
	conn      *dbus.Conn
	busName   string
	props     *prop.Properties
	onRefresh func()

	mu         sync.Mutex
	iconKey    string
	tooltipKey string
}

// NewItem creates a StatusNotifierItem bound to conn.
func NewItem(conn *dbus.Conn, onRefresh func()) *Item {
	return &Item{
		conn:      conn,
		busName:   fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid()),
		onRefresh: onRefresh,
	}
}

// BusName returns the KDE-convention SNI bus name (org.kde.StatusNotifierItem-<pid>-1).
func (it *Item) BusName() string {
	return it.busName
}

// Export requests the SNI bus name and exports /StatusNotifierItem with strict property types.
func (it *Item) Export(initialPixmaps []icon.Pixmap, initialTooltip Tooltip) error {
	reply, err := it.conn.RequestName(it.busName, dbus.NameFlagDoNotQueue)
	if err != nil {
		return fmt.Errorf("request SNI bus name %s: %w", it.busName, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("could not own SNI bus name %s (reply %d)", it.busName, reply)
	}

	if err := it.conn.Export(it, SNIObjectPath, SNIInterface); err != nil {
		return fmt.Errorf("export SNI object: %w", err)
	}

	if initialTooltip.Pixmaps == nil {
		initialTooltip.Pixmaps = []Pixmap{}
	}

	propsSpec := map[string]map[string]*prop.Prop{
		SNIInterface: {
			"Category":            {Value: "ApplicationStatus", Writable: false, Emit: prop.EmitConst},
			"Id":                  {Value: "ai-usage-tray", Writable: false, Emit: prop.EmitConst},
			"Title":               {Value: "ai-usage-tray", Writable: false, Emit: prop.EmitTrue},
			"Status":              {Value: "Active", Writable: false, Emit: prop.EmitTrue},
			"WindowId":            {Value: int32(0), Writable: false, Emit: prop.EmitConst},
			"IconName":            {Value: "", Writable: false, Emit: prop.EmitConst},
			"IconThemePath":       {Value: "", Writable: false, Emit: prop.EmitConst},
			"IconPixmap":          {Value: toSNIPixmaps(initialPixmaps), Writable: false, Emit: prop.EmitFalse},
			"OverlayIconName":     {Value: "", Writable: false, Emit: prop.EmitConst},
			"OverlayIconPixmap":   {Value: []Pixmap{}, Writable: false, Emit: prop.EmitConst},
			"AttentionIconName":   {Value: "", Writable: false, Emit: prop.EmitConst},
			"AttentionIconPixmap": {Value: []Pixmap{}, Writable: false, Emit: prop.EmitConst},
			"AttentionMovieName":  {Value: "", Writable: false, Emit: prop.EmitConst},
			"Menu":                {Value: MenuObjectPath, Writable: false, Emit: prop.EmitConst},
			"ItemIsMenu":          {Value: true, Writable: false, Emit: prop.EmitConst},
			"ToolTip":             {Value: initialTooltip, Writable: false, Emit: prop.EmitFalse},
		},
	}

	props, err := prop.Export(it.conn, SNIObjectPath, propsSpec)
	if err != nil {
		return fmt.Errorf("export SNI properties: %w", err)
	}
	it.props = props

	introNode := &introspect.Node{
		Name: string(SNIObjectPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       SNIInterface,
				Properties: props.Introspection(SNIInterface),
				Methods: []introspect.Method{
					{
						Name: "Activate",
						Args: []introspect.Arg{
							{Name: "x", Type: "i", Direction: "in"},
							{Name: "y", Type: "i", Direction: "in"},
						},
					},
					{
						Name: "ContextMenu",
						Args: []introspect.Arg{
							{Name: "x", Type: "i", Direction: "in"},
							{Name: "y", Type: "i", Direction: "in"},
						},
					},
					{
						Name: "SecondaryActivate",
						Args: []introspect.Arg{
							{Name: "x", Type: "i", Direction: "in"},
							{Name: "y", Type: "i", Direction: "in"},
						},
					},
					{
						Name: "Scroll",
						Args: []introspect.Arg{
							{Name: "delta", Type: "i", Direction: "in"},
							{Name: "orientation", Type: "s", Direction: "in"},
						},
					},
				},
				Signals: []introspect.Signal{
					{Name: "NewTitle"},
					{Name: "NewIcon"},
					{Name: "NewAttentionIcon"},
					{Name: "NewOverlayIcon"},
					{Name: "NewToolTip"},
					{Name: "NewStatus", Args: []introspect.Arg{{Name: "status", Type: "s"}}},
				},
			},
		},
	}
	if err := it.conn.Export(introspect.NewIntrospectable(introNode), SNIObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		return fmt.Errorf("export SNI introspection: %w", err)
	}
	return nil
}

// SetIcon updates IconPixmap and emits NewIcon only when renderKey changed.
func (it *Item) SetIcon(renderKey string, pixmaps []icon.Pixmap) {
	it.mu.Lock()
	if renderKey == it.iconKey {
		it.mu.Unlock()
		return
	}
	it.iconKey = renderKey
	it.mu.Unlock()

	if it.props != nil {
		it.props.SetMust(SNIInterface, "IconPixmap", toSNIPixmaps(pixmaps))
	}
	_ = it.conn.Emit(SNIObjectPath, SNIInterface+".NewIcon")
}

// SetTooltip updates ToolTip and emits NewToolTip only when text changed.
func (it *Item) SetTooltip(title, description string) {
	key := title + "\x00" + description
	it.mu.Lock()
	if key == it.tooltipKey {
		it.mu.Unlock()
		return
	}
	it.tooltipKey = key
	it.mu.Unlock()

	tt := Tooltip{
		IconName:    "",
		Pixmaps:     []Pixmap{},
		Title:       title,
		Description: description,
	}
	if it.props != nil {
		it.props.SetMust(SNIInterface, "ToolTip", tt)
	}
	_ = it.conn.Emit(SNIObjectPath, SNIInterface+".NewToolTip")
}

// Activate is a no-op because ItemIsMenu is true (hosts open the DBusMenu directly).
func (it *Item) Activate(x, y int32) *dbus.Error {
	return nil
}

// ContextMenu is a no-op because the menu is exposed via com.canonical.dbusmenu.
func (it *Item) ContextMenu(x, y int32) *dbus.Error {
	return nil
}

// SecondaryActivate handles middle-click by triggering Refresh All asynchronously.
func (it *Item) SecondaryActivate(x, y int32) *dbus.Error {
	if it.onRefresh != nil {
		go it.onRefresh()
	}
	return nil
}

// Scroll is a no-op.
func (it *Item) Scroll(delta int32, orientation string) *dbus.Error {
	return nil
}

func toSNIPixmaps(src []icon.Pixmap) []Pixmap {
	out := make([]Pixmap, len(src))
	for i, p := range src {
		out[i] = Pixmap{
			Width:  p.Width,
			Height: p.Height,
			Data:   p.Data,
		}
	}
	return out
}
