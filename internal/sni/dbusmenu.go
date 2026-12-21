package sni

import (
	"fmt"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

const (
	MenuObjectPath = dbus.ObjectPath("/MenuBar")
	MenuInterface  = "com.canonical.dbusmenu"
)

// MenuItemSpec describes a declarative node in the DBusMenu tree.
type MenuItemSpec struct {
	Key         string
	Label       string
	Enabled     bool
	Visible     bool
	IsSeparator bool
	ToggleType  string // "", "checkmark", "radio"
	ToggleState int32  // 0 unchecked, 1 checked
	OnClick     func()
	Children    []MenuItemSpec
}

// LayoutItem matches com.canonical.dbusmenu's (ia{sv}av) layout node signature.
// Children MUST be []dbus.Variant (av) for Plasma/Waybar compatibility.
type LayoutItem struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

// GroupProperties matches com.canonical.dbusmenu's (ia{sv}) return element.
type GroupProperties struct {
	ID         int32
	Properties map[string]dbus.Variant
}

// MenuEvent matches com.canonical.dbusmenu's EventGroup input tuple (isvu).
type MenuEvent struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
}

type menuNode struct {
	id       int32
	props    map[string]dbus.Variant
	children []*menuNode
	onClick  func()
}

// DBusMenu implements com.canonical.dbusmenu with stable IDs and deadlock-free event dispatch.
type DBusMenu struct {
	conn *dbus.Conn

	mu          sync.RWMutex
	rev         uint32
	fingerprint string
	nextID      int32
	keyToID     map[string]int32
	nodes       map[int32]*menuNode
	root        *menuNode
}

// NewDBusMenu creates an empty DBusMenu server with root ID 0.
func NewDBusMenu(conn *dbus.Conn) *DBusMenu {
	root := &menuNode{
		id:    0,
		props: map[string]dbus.Variant{"children-display": dbus.MakeVariant("submenu")},
	}
	return &DBusMenu{
		conn:    conn,
		rev:     1,
		nextID:  1,
		keyToID: map[string]int32{"root": 0},
		nodes:   map[int32]*menuNode{0: root},
		root:    root,
	}
}

// Export registers the DBusMenu object, Properties, and Introspectable interfaces on D-Bus.
func (m *DBusMenu) Export() error {
	if err := m.conn.Export(m, MenuObjectPath, MenuInterface); err != nil {
		return fmt.Errorf("export DBusMenu: %w", err)
	}

	propsSpec := map[string]map[string]*prop.Prop{
		MenuInterface: {
			"Version":       {Value: uint32(3), Writable: false, Emit: prop.EmitConst},
			"TextDirection": {Value: "ltr", Writable: false, Emit: prop.EmitConst},
			"Status":        {Value: "normal", Writable: false, Emit: prop.EmitConst},
			"IconThemePath": {Value: []string{}, Writable: false, Emit: prop.EmitConst},
		},
	}
	props, err := prop.Export(m.conn, MenuObjectPath, propsSpec)
	if err != nil {
		return fmt.Errorf("export DBusMenu properties: %w", err)
	}

	introNode := &introspect.Node{
		Name: string(MenuObjectPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       MenuInterface,
				Properties: props.Introspection(MenuInterface),
				Methods: []introspect.Method{
					{
						Name: "GetLayout",
						Args: []introspect.Arg{
							{Name: "parentId", Type: "i", Direction: "in"},
							{Name: "recursionDepth", Type: "i", Direction: "in"},
							{Name: "propertyNames", Type: "as", Direction: "in"},
							{Name: "revision", Type: "u", Direction: "out"},
							{Name: "layout", Type: "(ia{sv}av)", Direction: "out"},
						},
					},
					{
						Name: "GetGroupProperties",
						Args: []introspect.Arg{
							{Name: "ids", Type: "ai", Direction: "in"},
							{Name: "propertyNames", Type: "as", Direction: "in"},
							{Name: "properties", Type: "a(ia{sv})", Direction: "out"},
						},
					},
					{
						Name: "GetProperty",
						Args: []introspect.Arg{
							{Name: "id", Type: "i", Direction: "in"},
							{Name: "name", Type: "s", Direction: "in"},
							{Name: "value", Type: "v", Direction: "out"},
						},
					},
					{
						Name: "Event",
						Args: []introspect.Arg{
							{Name: "id", Type: "i", Direction: "in"},
							{Name: "eventId", Type: "s", Direction: "in"},
							{Name: "data", Type: "v", Direction: "in"},
							{Name: "timestamp", Type: "u", Direction: "in"},
						},
					},
					{
						Name: "EventGroup",
						Args: []introspect.Arg{
							{Name: "events", Type: "a(isvu)", Direction: "in"},
							{Name: "idErrors", Type: "ai", Direction: "out"},
						},
					},
					{
						Name: "AboutToShow",
						Args: []introspect.Arg{
							{Name: "id", Type: "i", Direction: "in"},
							{Name: "needUpdate", Type: "b", Direction: "out"},
						},
					},
					{
						Name: "AboutToShowGroup",
						Args: []introspect.Arg{
							{Name: "ids", Type: "ai", Direction: "in"},
							{Name: "updatesNeeded", Type: "ai", Direction: "out"},
							{Name: "idErrors", Type: "ai", Direction: "out"},
						},
					},
				},
				Signals: []introspect.Signal{
					{
						Name: "LayoutUpdated",
						Args: []introspect.Arg{
							{Name: "revision", Type: "u"},
							{Name: "parent", Type: "i"},
						},
					},
					{
						Name: "ItemsPropertiesUpdated",
						Args: []introspect.Arg{
							{Name: "updatedProps", Type: "a(ia{sv})"},
							{Name: "removedProps", Type: "a(ias)"},
						},
					},
				},
			},
		},
	}
	if err := m.conn.Export(introspect.NewIntrospectable(introNode), MenuObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		return fmt.Errorf("export DBusMenu introspection: %w", err)
	}
	return nil
}

// Update replaces the menu tree using stable IDs per logical Key. It only increments
// revision and emits LayoutUpdated when the structural content actually changed.
// Returns true if LayoutUpdated was triggered.
func (m *DBusMenu) Update(items []MenuItemSpec) bool {
	fp := computeMenuFingerprint(items)

	m.mu.Lock()
	nodes := make(map[int32]*menuNode, len(items)+8)
	root := &menuNode{
		id:    0,
		props: map[string]dbus.Variant{"children-display": dbus.MakeVariant("submenu")},
	}
	nodes[0] = root

	root.children = m.buildNodesLocked(items, nodes)
	m.nodes = nodes
	m.root = root

	changed := fp != m.fingerprint
	var rev uint32
	if changed {
		m.fingerprint = fp
		m.rev++
		rev = m.rev
	}
	m.mu.Unlock()

	if changed && m.conn != nil {
		_ = m.conn.Emit(MenuObjectPath, MenuInterface+".LayoutUpdated", rev, int32(0))
	}
	return changed
}

func (m *DBusMenu) buildNodesLocked(specs []MenuItemSpec, nodes map[int32]*menuNode) []*menuNode {
	out := make([]*menuNode, 0, len(specs))
	for _, spec := range specs {
		id := m.idForKeyLocked(spec.Key)
		props := make(map[string]dbus.Variant, 6)

		if spec.IsSeparator {
			props["type"] = dbus.MakeVariant("separator")
			props["visible"] = dbus.MakeVariant(spec.Visible)
		} else {
			props["label"] = dbus.MakeVariant(escapeMenuLabel(spec.Label))
			props["enabled"] = dbus.MakeVariant(spec.Enabled)
			props["visible"] = dbus.MakeVariant(spec.Visible)
			if spec.ToggleType != "" {
				props["toggle-type"] = dbus.MakeVariant(spec.ToggleType)
				// Strict int32 required by DBusMenu spec (0=unchecked, 1=checked).
				state := int32(0)
				if spec.ToggleState != 0 {
					state = 1
				}
				props["toggle-state"] = dbus.MakeVariant(state)
			}
			if len(spec.Children) > 0 {
				props["children-display"] = dbus.MakeVariant("submenu")
			}
		}

		node := &menuNode{
			id:      id,
			props:   props,
			onClick: spec.OnClick,
		}
		if len(spec.Children) > 0 {
			node.children = m.buildNodesLocked(spec.Children, nodes)
		}
		nodes[id] = node
		out = append(out, node)
	}
	return out
}

func (m *DBusMenu) idForKeyLocked(key string) int32 {
	if key == "" {
		id := m.nextID
		m.nextID++
		return id
	}
	if id, ok := m.keyToID[key]; ok {
		return id
	}
	id := m.nextID
	m.nextID++
	m.keyToID[key] = id
	return id
}

func (m *DBusMenu) GetLayout(parentID int32, recursionDepth int32, propertyNames []string) (uint32, LayoutItem, *dbus.Error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	node, ok := m.nodes[parentID]
	if !ok {
		return m.rev, LayoutItem{ID: parentID, Properties: map[string]dbus.Variant{}, Children: []dbus.Variant{}}, nil
	}
	return m.rev, buildLayoutItem(node, recursionDepth, propertyNames), nil
}

func buildLayoutItem(node *menuNode, depth int32, propertyNames []string) LayoutItem {
	item := LayoutItem{
		ID:         node.id,
		Properties: filterProps(node.props, propertyNames),
		Children:   make([]dbus.Variant, 0),
	}
	if depth == 0 || len(node.children) == 0 {
		return item
	}
	nextDepth := depth
	if depth > 0 {
		nextDepth = depth - 1
	}
	item.Children = make([]dbus.Variant, 0, len(node.children))
	for _, child := range node.children {
		item.Children = append(item.Children, dbus.MakeVariant(buildLayoutItem(child, nextDepth, propertyNames)))
	}
	return item
}

func (m *DBusMenu) GetGroupProperties(ids []int32, propertyNames []string) ([]GroupProperties, *dbus.Error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]GroupProperties, 0, len(ids))
	for _, id := range ids {
		node, ok := m.nodes[id]
		if !ok {
			continue
		}
		out = append(out, GroupProperties{
			ID:         id,
			Properties: filterProps(node.props, propertyNames),
		})
	}
	return out, nil
}

func (m *DBusMenu) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	node, ok := m.nodes[id]
	if !ok {
		return dbus.MakeVariant(""), nil
	}
	if v, exists := node.props[name]; exists {
		return v, nil
	}
	return dbus.MakeVariant(""), nil
}

func (m *DBusMenu) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	if eventID != "clicked" {
		return nil
	}
	m.mu.RLock()
	var fn func()
	if node, ok := m.nodes[id]; ok {
		fn = node.onClick
	}
	m.mu.RUnlock()

	if fn != nil {
		// Dispatch asynchronously outside lock so handlers may safely call Update().
		go fn()
	}
	return nil
}

func (m *DBusMenu) EventGroup(events []MenuEvent) ([]int32, *dbus.Error) {
	var missing []int32
	var handlers []func()

	m.mu.RLock()
	for _, ev := range events {
		node, ok := m.nodes[ev.ID]
		if !ok {
			missing = append(missing, ev.ID)
			continue
		}
		if ev.EventID == "clicked" && node.onClick != nil {
			handlers = append(handlers, node.onClick)
		}
	}
	m.mu.RUnlock()

	for _, fn := range handlers {
		go fn()
	}
	if missing == nil {
		missing = []int32{}
	}
	return missing, nil
}

func (m *DBusMenu) AboutToShow(id int32) (bool, *dbus.Error) {
	return false, nil
}

func (m *DBusMenu) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	return []int32{}, []int32{}, nil
}

func filterProps(src map[string]dbus.Variant, names []string) map[string]dbus.Variant {
	if len(names) == 0 {
		dst := make(map[string]dbus.Variant, len(src))
		for k, v := range src {
			dst[k] = v
		}
		return dst
	}
	dst := make(map[string]dbus.Variant, len(names))
	for _, n := range names {
		if v, ok := src[n]; ok {
			dst[n] = v
		}
	}
	return dst
}

// escapeMenuLabel doubles literal underscores so DBusMenu hosts do not swallow them as mnemonics.
func escapeMenuLabel(s string) string {
	return strings.ReplaceAll(s, "_", "__")
}

func computeMenuFingerprint(items []MenuItemSpec) string {
	var b strings.Builder
	writeMenuFingerprint(&b, items, 0)
	return b.String()
}

func writeMenuFingerprint(b *strings.Builder, items []MenuItemSpec, depth int) {
	for _, it := range items {
		fmt.Fprintf(b, "%d|%s|%s|%t|%t|%t|%s|%d\n",
			depth, it.Key, it.Label, it.Enabled, it.Visible, it.IsSeparator, it.ToggleType, it.ToggleState)
		if len(it.Children) > 0 {
			writeMenuFingerprint(b, it.Children, depth+1)
		}
	}
}
