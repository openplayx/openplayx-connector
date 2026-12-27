package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func fileNames(entries []fileEntry) []string {
	names := []string{}
	for _, entry := range entries {
		name := entry.Name
		if entry.Dir {
			name += "/"
		}
		names = append(names, name)
	}
	return names
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || err.Error() != code {
		t.Fatalf("got error %v, want %s", err, code)
	}
}

func fileContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// silentServer accepts connections and never answers; gone reports that the
// client closed one.
func silentServer(t *testing.T) (int, <-chan struct{}) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	gone := make(chan struct{}, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buffer := make([]byte, 4096)
				for {
					if _, err := conn.Read(buffer); err != nil {
						gone <- struct{}{}
						return
					}
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, gone
}

func TestFilePath(t *testing.T) {
	for value, want := range map[string]string{
		"": "/", "/": "/", "a": "/a", "/a/": "/a", "/a//b/./c": "/a/b/c",
		"/../../etc": "/etc", "/a/../../..": "/", "/a/..b": "/a/..b",
	} {
		if got, err := cleanFilePath(value); err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", value, got, err, want)
		}
	}
	_, err := cleanFilePath("/a\x00b")
	wantCode(t, err, "not_found")
}

func TestFileListOrder(t *testing.T) {
	entries := finishList([]fileEntry{
		{Name: "e10.mkv", Bytes: 5}, {Name: "E2.mkv"}, {Name: "e02.mkv"}, {Name: "b", Dir: true, Bytes: 4096}, {Name: "A", Dir: true},
		{Name: ".."}, {Name: "."}, {Name: ""}, {Name: "x/y"}, {Name: ".DS_Store", Bytes: -1, Modified: time.Date(30000, 1, 1, 0, 0, 0, 0, time.UTC)},
	})
	if got := strings.Join(fileNames(entries), " "); got != "A/ b/ .DS_Store E2.mkv e02.mkv e10.mkv" {
		t.Fatal(got)
	}
	if entries[1].Bytes != 0 || entries[2].Bytes != 0 || entries[5].Bytes != 5 {
		t.Fatal(entries)
	}
	if raw, err := json.Marshal(entries); err != nil || strings.Contains(string(raw), "modified") {
		t.Fatal(string(raw), err)
	}
	many := []fileEntry{}
	for i := range fileListLimit + 50 {
		many = append(many, fileEntry{Name: fmt.Sprint(i)})
	}
	slices.Reverse(many)
	if many = finishList(many); len(many) != fileListLimit+1 || many[0].Name != "0" || many[10].Name != "10" {
		t.Fatal(len(many), many[0])
	}
}

func TestFileFault(t *testing.T) {
	ctx := context.Background()
	ended, cancel := context.WithCancel(ctx)
	cancel()
	for _, test := range []struct {
		ctx  context.Context
		err  error
		want string
	}{
		{ctx, &os.PathError{Op: "stat", Path: "/secret", Err: os.ErrNotExist}, "not_found"},
		{ctx, os.ErrPermission, "access_denied"},
		{ctx, os.ErrDeadlineExceeded, "timeout"},
		{ctx, fmt.Errorf("wrapped: %w", fileError("tls_failed")), "tls_failed"},
		{ctx, fmt.Errorf("wrapped: %w", &hostKeyError{"host_key_changed", "x"}), "host_key_changed"},
		{ctx, errors.New("password hunter2"), "protocol_error"},
		{ended, errors.New("use of closed connection"), "timeout"},
	} {
		wantCode(t, fileFault(test.ctx, test.err, "protocol_error"), test.want)
	}
	if fileFault(ctx, nil, "protocol_error") != nil {
		t.Fatal("nil became an error")
	}
}

func TestOpenFilesDeadline(t *testing.T) {
	port, gone := silentServer(t)
	for _, kind := range []string{"smb", "webdav", "sftp"} {
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		started := time.Now()
		_, err := openFiles(ctx, platformTarget{Type: kind, Host: "127.0.0.1", Port: port, Username: "u", Password: "p"})
		cancel()
		wantCode(t, err, "timeout")
		if time.Since(started) > 3*time.Second {
			t.Fatal(kind, "did not stop at the deadline")
		}
		select {
		case <-gone:
		case <-time.After(3 * time.Second):
			t.Fatal(kind, "left the connection open")
		}
	}
	closed := freePort(t)
	for _, kind := range []string{"smb", "webdav", "sftp"} {
		_, err := openFiles(fileContext(t), platformTarget{Type: kind, Host: "127.0.0.1", Port: closed})
		wantCode(t, err, "connect_failed")
	}
	_, err := openFiles(fileContext(t), platformTarget{Type: "mcp"})
	wantCode(t, err, "unsupported_service")
}

func TestBrowseFiles(t *testing.T) {
	store, err := NewStore(t.TempDir(), roleConnector)
	if err != nil {
		t.Fatal(err)
	}
	p, err := newConnectorPlatform(store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	dav := httptest.NewServer(davHandler(t, "", "", ""))
	defer dav.Close()
	server := startSFTP(t, "u", "p", false)
	p.state.Targets = []platformTarget{
		{ID: "dav", Type: "webdav", Host: "127.0.0.1", Port: davPort(t, dav), Disabled: true},
		{ID: "ssh", Type: "sftp", Host: "127.0.0.1", Port: server.port, Username: "u", Password: "p"},
		{ID: "gone", Type: "sftp", Deleted: true},
	}
	reply, err := p.browseFiles(t.Context(), "dav", "/media/../media")
	if err != nil {
		t.Fatal(err)
	}
	view := reply.(obj)
	if view["path"] != "/media" || view["truncated"] != false || len(view["entries"].([]fileEntry)) != 3 {
		t.Fatal(view)
	}
	if reply, err = p.browseFiles(t.Context(), "ssh", "/"); err != nil {
		t.Fatal(err)
	}
	if view = reply.(obj); view["code"] != "host_key_unknown" || view["hostKey"] != server.fingerprint {
		t.Fatal(view)
	}
	_, err = p.browseFiles(t.Context(), "gone", "/")
	wantCode(t, err, "service_not_found")
	if route := platformRoutes["POST /api/platform/files"]; route.handle == nil || !route.concurrent {
		t.Fatal("route is not registered as a query")
	}
}
