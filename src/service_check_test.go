package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkPlatform(t *testing.T) *connectorPlatform {
	t.Helper()
	store, err := NewStore(t.TempDir(), roleConnector)
	if err != nil {
		t.Fatal(err)
	}
	p, err := newConnectorPlatform(store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func serverTarget(t *testing.T, kind string, server *httptest.Server) platformTarget {
	t.Helper()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	return platformTarget{Type: kind, Host: u.Hostname(), Port: port}
}

// fakeMedia is a Jellyfin with one account.
type fakeMedia struct {
	product         atomic.Value
	logins, logouts atomic.Int32
	active          atomic.Int32
	overlapped      atomic.Bool
	block           chan struct{}
}

func (f *fakeMedia) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /System/Info/Public":
		json.NewEncoder(w).Encode(obj{"Id": "x", "Version": "10.11.0", "ProductName": f.product.Load(), "ServerName": "private name"})
	case "POST /Users/AuthenticateByName":
		f.logins.Add(1)
		if f.active.Add(1) > 1 {
			f.overlapped.Store(true)
		}
		defer f.active.Add(-1)
		if f.block != nil {
			<-f.block
		}
		var body struct{ Username, Pw string }
		json.NewDecoder(r.Body).Decode(&body)
		if body.Username != "user" || body.Pw != "right" || !strings.Contains(r.Header.Get("X-Emby-Authorization"), "MediaBrowser") {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(obj{"AccessToken": "session", "User": obj{"Id": "u"}})
	case "POST /Sessions/Logout":
		if strings.Contains(r.Header.Get("Authorization"), `Token="session"`) {
			f.logouts.Add(1)
		}
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

func newMedia(t *testing.T, product string) (*fakeMedia, *httptest.Server) {
	media := &fakeMedia{}
	media.product.Store(product)
	server := httptest.NewServer(media)
	t.Cleanup(server.Close)
	return media, server
}

func summary(r *checkResult) string {
	out := r.State
	for _, step := range r.Steps {
		out += " " + step.ID + ":" + step.State
		if step.Code != "" {
			out += "(" + step.Code + ")"
		}
	}
	return out
}

func expectCheck(t *testing.T, r *checkResult, want string) {
	t.Helper()
	if got := summary(r); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestCheckMediaServer(t *testing.T) {
	media, server := newMedia(t, "Jellyfin Server")
	b, ctx := newCheckBoard(), context.Background()
	target := serverTarget(t, "jellyfin", server)
	expectCheck(t, b.check(ctx, target, nil, true), "passed reach:passed auth:skipped(no_account)")
	target.Username, target.Password = "user", "right"
	result := b.check(ctx, target, nil, true)
	expectCheck(t, result, "passed reach:passed auth:passed")
	if result.Steps[0].Detail != "Jellyfin 10.11.0" || media.logouts.Load() != 1 {
		t.Fatal(result.Steps[0].Detail, media.logouts.Load())
	}
	target.Password = "wrong"
	expectCheck(t, b.check(ctx, target, nil, true), "failed reach:passed auth:failed(auth_failed)")
	target.Password = ""
	expectCheck(t, b.check(ctx, target, nil, true), "failed reach:passed auth:failed(password_missing)")
	for _, kind := range []string{"emby", "plex"} {
		target.Type, target.Password = kind, "right"
		logins := media.logins.Load()
		expectCheck(t, b.check(ctx, target, nil, true), "failed reach:failed(wrong_service) auth:skipped(not_reached)")
		if media.logins.Load() != logins {
			t.Fatal("password sent to the wrong software")
		}
	}
}

func TestCheckPlexToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			io.WriteString(w, `{"MediaContainer":{"machineIdentifier":"m","version":"1.43"}}`)
		} else if r.Header.Get("X-Plex-Token") != "right" {
			w.WriteHeader(401)
		}
	}))
	defer server.Close()
	target := serverTarget(t, "plex", server)
	target.Password = "right"
	result := newCheckBoard().check(context.Background(), target, nil, true)
	expectCheck(t, result, "passed reach:passed auth:passed")
	if result.Steps[0].Detail != "Plex 1.43" {
		t.Fatal(result.Steps[0].Detail)
	}
	target.Password = "wrong"
	expectCheck(t, newCheckBoard().check(context.Background(), target, nil, true), "failed reach:passed auth:failed(auth_failed)")
}

func TestCheckUnreachableAndTLS(t *testing.T) {
	b, ctx := newCheckBoard(), context.Background()
	closed := platformTarget{Type: "smb", Host: "127.0.0.1", Port: freePort(t), Username: "u", Password: "p"}
	expectCheck(t, b.check(ctx, closed, nil, true), "failed reach:failed(connect_failed) auth:skipped(not_reached)")

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	target := platformTarget{Type: "jellyfin", Host: "127.0.0.1", Port: silent.Addr().(*net.TCPAddr).Port}
	expectCheck(t, b.check(short, target, nil, true), "failed reach:failed(timeout) auth:skipped(not_reached)")

	// A certificate nobody vouches for is refused before anything is sent.
	secure := httptest.NewUnstartedServer(http.NotFoundHandler())
	secure.Config.ErrorLog = log.New(io.Discard, "", 0)
	secure.StartTLS()
	defer secure.Close()
	target = serverTarget(t, "webdav", secure)
	target.SourceDescriptor = obj{"schemaVersion": 1, "kind": "webdav", "application": obj{"scheme": "https", "tlsServerName": "example.com"}}
	expectCheck(t, b.check(ctx, target, nil, true), "failed reach:failed(tls_failed) auth:skipped(not_reached)")

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer down.Close()
	expectCheck(t, b.check(ctx, serverTarget(t, "emby", down), nil, true), "failed reach:failed(service_unavailable) auth:skipped(not_reached)")
}

type fakeFiles struct{ err error }

func (f fakeFiles) List(context.Context, string) ([]fileEntry, error) { return nil, f.err }
func (f fakeFiles) Stat(context.Context, string) (fileEntry, error)   { return fileEntry{}, f.err }
func (f fakeFiles) Close() error                                      { return nil }

func TestCheckFileServices(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	for _, c := range []struct {
		kind       string
		open, list error
		want       string
	}{
		{"smb", nil, nil, "passed reach:passed auth:passed"},
		{"smb", errors.New("auth_failed"), nil, "failed reach:passed auth:failed(auth_failed)"},
		{"smb", nil, errors.New("access_denied"), "passed reach:passed auth:passed"},
		{"webdav", nil, errors.New("access_denied"), "failed reach:passed auth:failed(access_denied)"},
		{"webdav", nil, errors.New("not_found"), "failed reach:passed auth:failed(not_found)"},
		{"sftp", &hostKeyError{"host_key_unknown", "SHA256:abc"}, nil, "failed reach:passed auth:failed(host_key_unknown)"},
		{"sftp", errors.New("ssh: user secret rejected"), nil, "failed reach:passed auth:failed(protocol_error)"},
	} {
		b := newCheckBoard()
		b.openFiles = func(context.Context, platformTarget) (fileSession, error) {
			if c.open != nil {
				return nil, c.open
			}
			return fakeFiles{c.list}, nil
		}
		target := serverTarget(t, c.kind, server)
		target.Username, target.Password = "u", "secret"
		result := b.check(context.Background(), target, nil, true)
		expectCheck(t, result, c.want)
		raw, _ := json.Marshal(checkReply(result))
		if strings.Contains(string(raw), "secret") {
			t.Fatal("raw error leaked", string(raw))
		}
		if c.want[len(c.want)-9:] == "_unknown)" && !strings.Contains(string(raw), `"hostKey":"SHA256:abc"`) {
			t.Fatal(string(raw))
		}
	}
	b := newCheckBoard()
	b.adapterCheck = func(context.Context, platformTarget) error { return errors.New("auth_failed") }
	target := serverTarget(t, "mcp", server)
	target.Software = "jackett"
	expectCheck(t, b.check(context.Background(), target, nil, true), "failed reach:passed auth:failed(password_missing)")
	target.Password = "key"
	expectCheck(t, b.check(context.Background(), target, nil, true), "failed reach:passed auth:failed(auth_failed)")
}

func TestCheckMCP(t *testing.T) {
	host, port := mcpServer(t, "", "search", "start_download")
	b, ctx := newCheckBoard(), context.Background()
	target := platformTarget{Type: "mcp", Host: host, Port: port, Password: "secret-token"}
	result := b.check(ctx, target, nil, true)
	// The shared test server answers every tools/list with id 2.
	expectCheck(t, result, "passed reach:passed auth:passed")
	if len(result.tools) != 2 || result.tools[0].Name != "search" {
		t.Fatal(result.tools)
	}
	target.Password = "wrong"
	expectCheck(t, b.check(ctx, target, nil, true), "failed reach:passed auth:failed(auth_failed)")
	target.Password = ""
	expectCheck(t, b.check(ctx, target, nil, true), "failed reach:passed auth:failed(password_missing)")
	_, other := newMedia(t, "Jellyfin Server")
	expectCheck(t, b.check(ctx, serverTarget(t, "mcp", other), nil, true), "failed reach:passed auth:failed(wrong_service)")

	// Event stream that stays open, with a notification before the answer.
	stream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			ID     int
			Method string
		}
		json.NewDecoder(r.Body).Decode(&call)
		if call.ID == 0 {
			w.WriteHeader(202)
			return
		}
		answer := `{"protocolVersion":"2025-06-18","serverInfo":{"name":"files","version":"2"}}`
		if call.Method == "tools/list" {
			answer = `{"tools":[{"name":"t` + strconv.Itoa(call.ID) + `","annotations":{"readOnlyHint":true}}]`
			if call.ID == 2 {
				answer += `,"nextCursor":"more"`
			}
			answer += "}"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+strconv.Itoa(call.ID)+",\ndata: \"result\":"+answer+"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer stream.Close()
	result = b.check(ctx, serverTarget(t, "mcp", stream), nil, true)
	expectCheck(t, result, "passed reach:passed auth:passed")
	if len(result.tools) != 2 || !result.tools[1].ReadOnly || result.Steps[1].Detail != "files 2" {
		t.Fatal(result.tools, result.Steps[1].Detail)
	}
}

func addMedia(t *testing.T, p *connectorPlatform, server *httptest.Server, password string) string {
	t.Helper()
	target := serverTarget(t, "jellyfin", server)
	if err := p.addWithAccount("Media", "jellyfin", target.Host, target.Port, platformAccount{Username: "user", Password: &password}); err != nil {
		t.Fatal(err)
	}
	return p.state.Targets[len(p.state.Targets)-1].ID
}

func changePassword(t *testing.T, p *connectorPlatform, id, password string) {
	t.Helper()
	target, _ := p.target(id)
	if err := p.changeWithAccount(id, target.Name, target.Type, target.Host, target.Port, false, false, &platformAccount{Username: "user", Password: &password}); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ready(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no " + what)
		}
	}
}

func TestCheckStaleResultIsDropped(t *testing.T) {
	media, server := newMedia(t, "Jellyfin Server")
	media.block = make(chan struct{})
	p := checkPlatform(t)
	id := addMedia(t, p, server, "right")
	if p.checks.view(id) != nil {
		t.Fatal("unchecked service has a result")
	}
	for _, change := range []func(){
		func() { changePassword(t, p, id, "other") },
		func() { p.change(id, "", "", "", 0, false, true) },
	} {
		failed := make(chan error, 1)
		logins := media.logins.Load()
		go func() {
			_, err := p.checkSaved(context.Background(), id, true)
			failed <- err
		}()
		waitFor(t, "sign-in", func() bool { return media.logins.Load() > logins })
		change()
		media.block <- struct{}{}
		if err := <-failed; err == nil || p.checks.view(id) != nil {
			t.Fatal("stale result kept", err)
		}
	}
}

func TestCheckRequestsJoin(t *testing.T) {
	media, server := newMedia(t, "Jellyfin Server")
	media.block = make(chan struct{})
	p := checkPlatform(t)
	id := addMedia(t, p, server, "right")
	results := make(chan *checkResult, 5)
	for range 5 {
		go func() {
			result, _ := p.checkSaved(context.Background(), id, true)
			results <- result
		}()
	}
	waitFor(t, "sign-in", func() bool { return media.logins.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	close(media.block)
	first := <-results
	for range 4 {
		if next := <-results; next == nil || next.State != "passed" {
			t.Fatal("no result")
		}
	}
	if first.State != "passed" || p.checks.view(id) == nil || media.overlapped.Load() || media.logins.Load() == 5 {
		t.Fatal(first, media.logins.Load())
	}
}

func TestWatchChecksNeverRepeatsARejectedSignIn(t *testing.T) {
	media, server := newMedia(t, "Jellyfin Server")
	p := checkPlatform(t)
	b := p.checks
	b.tick, b.settle, b.interval, b.authInterval = time.Millisecond, time.Millisecond, 10*time.Millisecond, 0
	id := addMedia(t, p, server, "wrong")
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { p.watchChecks(ctx); close(stopped) }()
	defer func() { cancel(); <-stopped }()
	last := func() *checkResult { result, _ := b.view(id).(*checkResult); return result }
	settled := func(after time.Time) func() bool {
		return func() bool { r := last(); return r != nil && r.At.After(after) }
	}
	for range 5 {
		waitFor(t, "check", settled(time.Now()))
	}
	expectCheck(t, last(), "failed reach:passed auth:failed(auth_failed)")
	if media.logins.Load() != 1 {
		t.Fatal("rejected sign-in repeated", media.logins.Load())
	}
	// The user may try again, and a new password is tried by itself.
	if _, err := p.checkSaved(ctx, id, true); err != nil || media.logins.Load() != 2 {
		t.Fatal(err, media.logins.Load())
	}
	changePassword(t, p, id, "right")
	waitFor(t, "sign-in with the new password", func() bool { r := last(); return r != nil && r.State == "passed" })
	logins := media.logins.Load()
	waitFor(t, "repeated sign-in while it passes", func() bool { return media.logins.Load() > logins })
	// A disabled service is left alone.
	target, _ := p.target(id)
	if err := p.change(id, target.Name, target.Type, target.Host, target.Port, true, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	logins = media.logins.Load()
	time.Sleep(50 * time.Millisecond)
	if media.logins.Load() != logins {
		t.Fatal("disabled service checked")
	}
}

func TestCheckRemembersRejectionThroughAnOutage(t *testing.T) {
	media, server := newMedia(t, "Jellyfin Server")
	p := checkPlatform(t)
	id := addMedia(t, p, server, "wrong")
	run := func() *checkResult {
		result, err := p.checkSaved(context.Background(), id, false)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	run()
	media.product.Store("") // the port answers as something else for a while
	expectCheck(t, run(), "failed reach:failed(wrong_service) auth:skipped(not_reached)")
	media.product.Store("Jellyfin Server")
	expectCheck(t, run(), "failed reach:passed auth:failed(auth_failed)")
	if media.logins.Load() != 1 {
		t.Fatal(media.logins.Load())
	}
}

func TestCheckDraft(t *testing.T) {
	_, server := newMedia(t, "Jellyfin Server")
	thief, elsewhere := newMedia(t, "Jellyfin Server")
	p := checkPlatform(t)
	id := addMedia(t, p, server, "right")
	saved, _ := p.target(id)
	other := serverTarget(t, "jellyfin", elsewhere)
	call := func(data obj) (obj, error) {
		reply, err := platformRoutes["POST /api/platform/check/draft"].handle(p, httptest.NewRequest("POST", "/api/platform/check/draft", nil), data)
		result, _ := reply.(obj)
		return result, err
	}
	form := func(target platformTarget, extra obj) obj {
		data := obj{"type": target.Type, "host": target.Host, "port": target.Port, "username": "user", "id": id}
		for key, value := range extra {
			data[key] = value
		}
		return data
	}
	for _, c := range []struct {
		data obj
		want string
	}{
		{form(saved, nil), "passed reach:passed auth:passed"},
		{form(saved, obj{"password": ""}), "passed reach:passed auth:passed"},
		{form(saved, obj{"password": "wrong"}), "failed reach:passed auth:failed(auth_failed)"},
		{form(saved, obj{"id": ""}), "failed reach:passed auth:failed(password_missing)"},
		{form(other, nil), "failed reach:passed auth:failed(password_missing)"},
		{form(saved, obj{"sourceDescriptor": obj{"schemaVersion": 1, "kind": "jellyfin", "application": obj{"scheme": "http", "tlsServerName": "other.example"}}}), "failed reach:passed auth:failed(password_missing)"},
	} {
		reply, err := call(c.data)
		if err != nil {
			t.Fatal(err)
		}
		expectCheck(t, reply["check"].(*checkResult), c.want)
	}
	if thief.logins.Load() != 0 {
		t.Fatal("saved password used for another address")
	}
	if p.checks.view(id) != nil {
		t.Fatal("a draft changed the saved result")
	}
	for want, data := range map[string]obj{
		"management_port_denied":    form(platformTarget{Type: "jellyfin", Host: "127.0.0.1", Port: managementPort}, nil),
		"invalid_service":           form(platformTarget{Type: "jellyfin", Host: "8.8.8.8", Port: 80}, nil),
		"invalid_port":              {"type": "smb", "host": "127.0.0.1"},
		"invalid_source_descriptor": form(saved, obj{"sourceDescriptor": "x"}),
		"service_not_found":         form(saved, obj{"id": "missing"}),
	} {
		if _, err := call(data); err == nil || err.Error() != want {
			t.Errorf("got %v want %s", err, want)
		}
	}
	host, port := mcpServer(t, "", "search")
	reply, err := call(obj{"type": "mcp", "host": host, "port": port, "password": "secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(reply)
	if tools, _ := reply["tools"].([]obj); len(tools) != 1 || strings.Contains(string(raw), "secret-token") {
		t.Fatal(string(raw))
	}
}

func TestCheckRouteAndView(t *testing.T) {
	_, server := newMedia(t, "Jellyfin Server")
	p := checkPlatform(t)
	id := addMedia(t, p, server, "right")
	request := httptest.NewRequest("POST", "/api/platform/check", nil)
	route := platformRoutes["POST /api/platform/check"]
	if !route.concurrent {
		t.Fatal("a check must not block other operations")
	}
	if _, err := route.handle(p, request, obj{"id": id}); err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(p.view()["services"])
	second, _ := json.Marshal(p.view()["services"])
	if string(first) != string(second) || !strings.Contains(string(first), `"check":{"state":"passed"`) || strings.Contains(string(first), "private name") {
		t.Fatal(string(first))
	}
	if _, err := route.handle(p, request, obj{"id": "missing"}); err == nil || err.Error() != "service_not_found" {
		t.Fatal(err)
	}
}
