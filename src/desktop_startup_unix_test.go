//go:build !windows

package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDesktopStartupRoundTripInIsolatedHome(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if runtime.GOOS == "darwin" {
		content, err := desktopStartupContent("/Applications/OpenPlayX Connector.app/Contents/MacOS/openplayx-connector")
		if err != nil {
			t.Fatal(err)
		}
		path, err := desktopStartupPath()
		if err != nil {
			t.Fatal(err)
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	} else if err := setDesktopStartup(true); err != nil {
		t.Fatal(err)
	}
	on, err := desktopStartupEnabled()
	if err != nil || !on {
		t.Fatalf("startup not enabled: %v", err)
	}
	path, err := desktopStartupPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--no-browser") {
		t.Fatal("login would open an unwanted browser")
	}
	if runtime.GOOS == "darwin" && !strings.HasSuffix(path, filepath.Join("LaunchAgents", "com.openplayx.connector.plist")) {
		t.Fatal(path)
	}
	if err = setDesktopStartup(false); err != nil {
		t.Fatal(err)
	}
	on, err = desktopStartupEnabled()
	if err != nil || on {
		t.Fatalf("startup still enabled: %v", err)
	}
}
func TestDesktopExecQuoteDoesNotExpandShellAndDesktopFields(t *testing.T) {
	value := desktopExecQuote(`/a path/"$HOME` + "`" + `/%file\bin`)
	for _, literal := range []string{`\"`, `\$HOME`, "\\`", `%%file`, `\\bin`} {
		if !strings.Contains(value, literal) {
			t.Fatalf("missing escape %q in %s", literal, value)
		}
	}
}

func TestStartupRoutes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	previous := desktopExecutable
	t.Cleanup(func() { desktopExecutable = previous; desktopStore.Store(nil) })
	app := filepath.Join(t.TempDir(), "OpenPlayX Connector.app/Contents/MacOS/openplayx-connector")
	desktopExecutable = func() (string, error) { return app, nil }
	p := desktopTestPlatform(t)
	call := func(method string, data obj) (obj, error) {
		reply, err := platformRoutes[method+" /api/platform/startup"].handle(p, httptest.NewRequest(method, "/", nil), data)
		view, _ := reply.(obj)
		return view, err
	}
	// A server or container installation offers nothing to switch on.
	desktopStore.Store(nil)
	if view, err := call("GET", nil); err != nil || view["supported"] != false || view["enabled"] != false {
		t.Fatal(view, err)
	}
	if _, err := call("POST", obj{"enabled": true}); err == nil || err.Error() != "startup_unsupported" {
		t.Fatal(err)
	}
	desktopStore.Store(p.store)
	if view, err := call("GET", nil); err != nil || view["supported"] != true || view["enabled"] != false {
		t.Fatal(view, err)
	}
	if _, err := call("POST", obj{}); err == nil || err.Error() != "invalid_request" {
		t.Fatal(err)
	}
	path, _ := desktopStartupPath()
	if !strings.HasPrefix(path, os.TempDir()) {
		t.Fatal("not isolated", path)
	}
	if view, err := call("POST", obj{"enabled": true}); err != nil || view["enabled"] != true || !exists(path) {
		t.Fatal(view, err)
	}
	if view, err := call("POST", obj{"enabled": false}); err != nil || view["enabled"] != false || exists(path) {
		t.Fatal(view, err)
	}
	if runtime.GOOS == "darwin" {
		desktopExecutable = func() (string, error) { return "/usr/local/bin/openplayx-connector", nil }
		if view, _ := call("GET", nil); view["supported"] != false {
			t.Fatal("a bare binary cannot start at login on macOS")
		}
	}
}
