package main

// StatusNotifierItem/DBusMenu integration is pure Go: Linux server packages keep
// CGO disabled and do not acquire a GTK runtime dependency.
import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

//go:embed desktop-assets/icon.png
var desktopMarkPNG []byte

const sniPath = dbus.ObjectPath("/StatusNotifierItem")
const sniMenuPath = dbus.ObjectPath("/MenuBar")
const menuInterface = "com.canonical.dbusmenu"

type sniPixmap struct {
	Width, Height int32
	Data          []byte
}
type sniTooltip struct {
	IconName           string
	Pixmap             []sniPixmap
	Title, Description string
}
type sniLayout struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}
type sniProperties struct {
	ID         int32
	Properties map[string]dbus.Variant
}
type sniEvent struct {
	ID        int32
	Event     string
	Data      dbus.Variant
	Timestamp uint32
}
type sniTray struct {
	conn     *dbus.Conn
	store    *Store
	props    *prop.Properties
	mu       sync.Mutex
	state    string
	counts   [2]string // available locally, verified remotely; see desktopCounts
	startup  bool
	revision uint32
	quit     chan struct{}
	once     sync.Once
	action   func(int32) error
}

func newSNI(store *Store, conn *dbus.Conn) *sniTray {
	t := &sniTray{conn: conn, store: store, state: "connecting", revision: 1, quit: make(chan struct{})}
	t.action = func(id int32) error {
		switch id {
		case 4:
			return openDesktopRecord(store)
		case 5:
			on, err := desktopStartupEnabled()
			if err != nil {
				return err
			}
			return setDesktopStartup(!on)
		case 6:
			return exec.Command("xdg-open", store.dir).Start()
		case 8:
			if !desktopLinuxConfirm(desktopQuitQuestion()) {
				return nil
			}
			if err := stopDesktop(store); err != nil {
				return err
			}
			t.once.Do(func() { close(t.quit) })
		}
		return nil
	}
	return t
}
func sniPixels() (sniPixmap, error) {
	img, err := png.Decode(bytes.NewReader(desktopMarkPNG))
	if err != nil {
		return sniPixmap{}, err
	}
	b := img.Bounds()
	pixels := make([]byte, 0, b.Dx()*b.Dy()*4)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			pixels = append(pixels, c.A, c.R, c.G, c.B)
		}
	}
	return sniPixmap{int32(b.Dx()), int32(b.Dy()), pixels}, nil
}
func (t *sniTray) export() error {
	pixmap, err := sniPixels()
	if err != nil {
		return err
	}
	p := func(value any) *prop.Prop { return &prop.Prop{Value: value, Writable: false, Emit: prop.EmitTrue} }
	properties := map[string]*prop.Prop{"Category": p("ApplicationStatus"), "Id": p("openplayx-connector"), "Title": p("OpenPlayX Connector"), "Status": p("Active"), "WindowId": p(uint32(0)), "IconName": p(""), "IconPixmap": p([]sniPixmap{pixmap}), "ToolTip": p(sniTooltip{"", []sniPixmap{}, "OpenPlayX Connector", desktopStatusLabel(t.state)}), "ItemIsMenu": p(true), "Menu": p(sniMenuPath)}
	t.props, err = prop.Export(t.conn, sniPath, map[string]map[string]*prop.Prop{"org.kde.StatusNotifierItem": properties, "org.freedesktop.StatusNotifierItem": properties})
	if err != nil {
		return err
	}
	for _, name := range []string{"org.kde.StatusNotifierItem", "org.freedesktop.StatusNotifierItem"} {
		if err = t.conn.Export(t, sniPath, name); err != nil {
			return err
		}
	}
	if err = t.conn.Export(t, sniMenuPath, menuInterface); err != nil {
		return err
	}
	menuProps, err := prop.Export(t.conn, sniMenuPath, map[string]map[string]*prop.Prop{menuInterface: {"Version": p(uint32(4)), "TextDirection": p("ltr"), "Status": p("normal"), "IconThemePath": p([]string{})}})
	if err != nil {
		return err
	}
	for path, interfaces := range map[dbus.ObjectPath][]string{sniPath: {"org.kde.StatusNotifierItem", "org.freedesktop.StatusNotifierItem"}, sniMenuPath: {menuInterface}} {
		node := &introspect.Node{Name: string(path), Interfaces: []introspect.Interface{prop.IntrospectData}}
		for _, name := range interfaces {
			props := t.props
			signals := []introspect.Signal{{Name: "NewToolTip"}}
			if path == sniMenuPath {
				props = menuProps
				signals = []introspect.Signal{{Name: "LayoutUpdated", Args: []introspect.Arg{{Name: "revision", Type: "u"}, {Name: "parent", Type: "i"}}}}
			}
			node.Interfaces = append(node.Interfaces, introspect.Interface{Name: name, Methods: introspect.Methods(t), Properties: props.Introspection(name), Signals: signals})
		}
		if err = t.conn.Export(introspect.NewIntrospectable(node), path, "org.freedesktop.DBus.Introspectable"); err != nil {
			return err
		}
	}
	return nil
}
func (t *sniTray) register() error {
	for _, name := range []string{"org.kde.StatusNotifierWatcher", "org.freedesktop.StatusNotifierWatcher"} {
		call := t.conn.Object(name, "/StatusNotifierWatcher").Call(name+".RegisterStatusNotifierItem", 0, string(sniPath))
		if call.Err == nil {
			return nil
		}
	}
	return errors.New("desktop tray is unavailable; enable StatusNotifier/AppIndicator support in your desktop environment, or use the management page and the launcher's Quit action")
}
func (t *sniTray) changed() {
	t.mu.Lock()
	t.revision++
	revision := t.revision
	state := t.state
	t.mu.Unlock()
	if t.props != nil {
		for _, name := range []string{"org.kde.StatusNotifierItem", "org.freedesktop.StatusNotifierItem"} {
			t.props.SetMust(name, "ToolTip", sniTooltip{"", []sniPixmap{}, "OpenPlayX Connector", desktopStatusLabel(state)})
			_ = t.conn.Emit(sniPath, name+".NewToolTip")
		}
	}
	if t.conn != nil {
		_ = t.conn.Emit(sniMenuPath, menuInterface+".LayoutUpdated", revision, int32(0))
	}
}
func (t *sniTray) properties(id int32) map[string]dbus.Variant {
	t.mu.Lock()
	state, on, counts := t.state, t.startup, t.counts
	t.mu.Unlock()
	v := func(label string, enabled bool) map[string]dbus.Variant {
		return map[string]dbus.Variant{"label": dbus.MakeVariant(label), "enabled": dbus.MakeVariant(enabled), "visible": dbus.MakeVariant(true)}
	}
	switch id {
	case 0:
		return map[string]dbus.Variant{"children-display": dbus.MakeVariant("submenu")}
	case 1:
		return v("OpenPlayX Connector · "+desktopStatusLabel(state), false)
	case 2:
		return v("v"+version, false)
	case 3, 7:
		return map[string]dbus.Variant{"type": dbus.MakeVariant("separator")}
	case 4:
		return v(desktopText("Open management page", "打开管理页面"), true)
	case 5:
		p := v(desktopText("Start at login", "登录时启动"), true)
		p["toggle-type"] = dbus.MakeVariant("checkmark")
		toggle := int32(0)
		if on {
			toggle = 1
		}
		p["toggle-state"] = dbus.MakeVariant(toggle)
		return p
	case 6:
		return v(desktopText("Show logs", "查看日志"), true)
	case 9, 10:
		p := v(counts[id-9], false)
		p["visible"] = dbus.MakeVariant(counts[id-9] != "")
		return p
	case 8:
		return v(desktopText("Quit Connector", "退出 Connector"), true)
	}
	return nil
}
func (t *sniTray) layout(id, depth int32, names []string) sniLayout {
	p := t.properties(id)
	if len(names) > 0 {
		selected := map[string]dbus.Variant{}
		for _, name := range names {
			if value, ok := p[name]; ok {
				selected[name] = value
			}
		}
		p = selected
	}
	result := sniLayout{id, p, []dbus.Variant{}}
	if id == 0 && depth != 0 {
		for _, child := range []int32{1, 9, 10, 2, 3, 4, 5, 6, 7, 8} {
			result.Children = append(result.Children, dbus.MakeVariant(t.layout(child, 0, names)))
		}
	}
	return result
}
func (t *sniTray) GetLayout(parent, depth int32, names []string) (uint32, sniLayout, *dbus.Error) {
	if parent < 0 || parent > 10 {
		return 0, sniLayout{}, dbus.MakeFailedError(errors.New("unknown menu item"))
	}
	t.mu.Lock()
	r := t.revision
	t.mu.Unlock()
	return r, t.layout(parent, depth, names), nil
}
func (t *sniTray) GetGroupProperties(ids []int32, names []string) ([]sniProperties, *dbus.Error) {
	if len(ids) == 0 {
		ids = []int32{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	}
	result := []sniProperties{}
	for _, id := range ids {
		if id >= 0 && id <= 10 {
			result = append(result, sniProperties{id, t.layout(id, 0, names).Properties})
		}
	}
	return result, nil
}
func (t *sniTray) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	p := t.properties(id)
	if v, ok := p[name]; ok {
		return v, nil
	}
	return dbus.Variant{}, dbus.MakeFailedError(errors.New("unknown menu property"))
}
func (t *sniTray) Event(id int32, event string, data dbus.Variant, timestamp uint32) *dbus.Error {
	if event != "clicked" {
		return nil
	}
	if id != 4 && id != 5 && id != 6 && id != 8 {
		return dbus.MakeFailedError(errors.New("menu item is not actionable"))
	}
	go func() {
		if err := t.action(id); err != nil {
			fmt.Fprintln(os.Stderr, err)
			desktopLinuxNotice(err.Error())
		}
		t.AboutToShow(0)
	}()
	return nil
}
func (t *sniTray) EventGroup(events []sniEvent) ([]int32, *dbus.Error) {
	failed := []int32{}
	for _, event := range events {
		if t.Event(event.ID, event.Event, event.Data, event.Timestamp) != nil {
			failed = append(failed, event.ID)
		}
	}
	return failed, nil
}
func (t *sniTray) AboutToShow(id int32) (bool, *dbus.Error) {
	on, _ := desktopStartupEnabled()
	t.mu.Lock()
	changed := t.startup != on
	t.startup = on
	t.mu.Unlock()
	if changed {
		t.changed()
	}
	return changed, nil
}
func (t *sniTray) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	updated := []int32{}
	for _, id := range ids {
		changed, _ := t.AboutToShow(id)
		if changed {
			updated = append(updated, id)
		}
	}
	return updated, []int32{}, nil
}
func (t *sniTray) Activate(x, y int32) *dbus.Error {
	go func() {
		if err := t.action(4); err != nil {
			desktopLinuxNotice(err.Error())
		}
	}()
	return nil
}
func (t *sniTray) SecondaryActivate(x, y int32) *dbus.Error           { return t.Activate(x, y) }
func (t *sniTray) ContextMenu(x, y int32) *dbus.Error                 { return nil } // Hosts render the exported DBusMenu.
func (t *sniTray) Scroll(delta int32, orientation string) *dbus.Error { return nil }
func desktopLinuxNotice(message string) {
	for _, dialog := range []struct {
		name string
		args []string
	}{{"zenity", []string{"--error", "--title=OpenPlayX Connector", "--text=" + message}}, {"kdialog", []string{"--error", message, "--title", "OpenPlayX Connector"}}, {"notify-send", []string{"OpenPlayX Connector", message}}} {
		if path, err := exec.LookPath(dialog.name); err == nil {
			_ = exec.Command(path, dialog.args...).Run()
			return
		}
	}
}

// desktopLinuxConfirm asks with the dialog tool of the desktop. Without one
// there is no way to ask, and the user did choose Quit.
func desktopLinuxConfirm(question string) bool {
	for _, dialog := range []struct {
		name string
		args []string
	}{{"zenity", []string{"--question", "--title=OpenPlayX Connector", "--text=" + question}}, {"kdialog", []string{"--warningcontinuecancel", question, "--title", "OpenPlayX Connector"}}} {
		if path, err := exec.LookPath(dialog.name); err == nil {
			return exec.Command(path, dialog.args...).Run() == nil
		}
	}
	return true
}
func runSNITray(store *Store) error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("desktop session bus is unavailable: %w", err)
	}
	defer conn.Close()
	t := newSNI(store, conn)
	if err = t.export(); err != nil {
		return err
	}
	// Session autostart may precede the panel's watcher. Give it a bounded chance.
	for attempt := 0; attempt < 5; attempt++ {
		err = t.register()
		if err == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		return err
	}
	_ = conn.AddMatchSignal(dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchInterface("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged"))
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-t.quit:
			return nil
		case signal := <-signals:
			if signal != nil && len(signal.Body) == 3 && (signal.Body[0] == "org.kde.StatusNotifierWatcher" || signal.Body[0] == "org.freedesktop.StatusNotifierWatcher") && signal.Body[2] != "" {
				_ = t.register()
			}
		case <-conn.Context().Done():
			return errors.New("desktop session ended")
		case <-ticker.C:
			state, err := desktopOwnerCall(store, "status")
			if err != nil && !exists(store.file("desktop.json")) {
				return nil
			}
			value := stringValue(state["state"])
			if err != nil {
				value = "unavailable"
			}
			local, remote := desktopCounts(state)
			t.mu.Lock()
			changed := t.state != value || t.counts != [2]string{local, remote}
			t.state, t.counts = value, [2]string{local, remote}
			t.mu.Unlock()
			if changed {
				t.changed()
			}
		}
	}
}
