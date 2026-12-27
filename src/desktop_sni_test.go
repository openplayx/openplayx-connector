package main

import (
	"github.com/godbus/dbus/v5"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDesktopSNIMenuLayoutAndActions(t *testing.T) {
	tray := newSNI(nil, nil)
	if sig := dbus.SignatureOf(tray.layout(0, -1, nil)).String(); sig != "(ia{sv}av)" {
		t.Fatalf("incompatible DBusMenu signature %s", sig)
	}
	_, layout, err := tray.GetLayout(0, -1, nil)
	if err != nil || len(layout.Children) != 10 {
		t.Fatalf("bad menu: %v", err)
	}
	if tray.properties(1)["enabled"].Value() != false {
		t.Fatal("status line should be disabled")
	}
	tray.startup = true
	if tray.properties(5)["toggle-state"].Value() != int32(1) {
		t.Fatal("startup checkmark missing")
	}
	if _, _, err = tray.GetLayout(99, -1, nil); err == nil {
		t.Fatal("invalid item accepted")
	}
	called := make(chan int32, 1)
	tray.action = func(id int32) error { called <- id; return nil }
	if err = tray.Event(8, "clicked", dbus.MakeVariant(int32(0)), 0); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-called:
		if id != 8 {
			t.Fatal(id)
		}
	case <-time.After(time.Second):
		t.Fatal("Quit did not dispatch")
	}
	pixmap, pixelErr := sniPixels()
	if pixelErr != nil || len(pixmap.Data) != int(pixmap.Width*pixmap.Height)*4 {
		t.Fatalf("invalid tray pixels: %v", pixelErr)
	}
}
func TestDesktopSNILiveDBusProtocol(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Skip("run under dbus-run-session to verify the live protocol")
	}
	server, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	tray := newSNI(nil, server)
	called := make(chan int32, 1)
	tray.action = func(id int32) error { called <- id; return nil }
	if err = tray.export(); err != nil {
		t.Fatal(err)
	}
	client, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	target := server.Names()[0]
	var revision uint32
	var layout sniLayout
	if err = client.Object(target, sniMenuPath).Call(menuInterface+".GetLayout", 0, int32(0), int32(-1), []string{}).Store(&revision, &layout); err != nil {
		t.Fatal(err)
	}
	var description string
	if call := server.Object(server.Names()[0], sniPath).Call("org.freedesktop.DBus.Introspectable.Introspect", 0); call.Store(&description) != nil {
		t.Fatal(call.Err)
	}
	for _, property := range []string{`name="IconPixmap"`, `name="Menu"`, `name="ToolTip"`} {
		if !strings.Contains(description, property) {
			t.Fatalf("missing introspection property %s", property)
		}
	}
	if revision != 1 || len(layout.Children) != 10 {
		t.Fatalf("bad remote layout: %+v", layout)
	}
	var value dbus.Variant
	if err = client.Object(target, sniPath).Call("org.freedesktop.DBus.Properties.Get", 0, "org.kde.StatusNotifierItem", "IconPixmap").Store(&value); err != nil {
		t.Fatal(err)
	}
	if value.Signature().String() != "a(iiay)" {
		t.Fatal(value.Signature())
	}
	tray.mu.Lock()
	tray.state = "ready"
	tray.mu.Unlock()
	tray.changed()
	if err = client.Object(target, sniPath).Call("org.freedesktop.DBus.Properties.Get", 0, "org.kde.StatusNotifierItem", "ToolTip").Store(&value); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(value.String(), desktopStatusLabel("ready")) {
		t.Fatal("tooltip did not refresh")
	}
	if call := client.Object(target, sniMenuPath).Call(menuInterface+".Event", 0, int32(4), "clicked", dbus.MakeVariant(int32(0)), uint32(0)); call.Err != nil {
		t.Fatal(call.Err)
	}
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("remote Open action not delivered")
	}
}
