package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func gatewayFor(t *testing.T, accessed func(string)) *serviceGateway {
	t.Helper()
	g := newServiceGateway(accessed)
	t.Cleanup(func() { g.routed(nil) })
	return g
}

func gatewayTarget(kind, address string) platformTarget {
	host, port, _ := net.SplitHostPort(address)
	number, _ := strconv.Atoi(port)
	return platformTarget{ID: "a", Name: "A", Type: kind, Host: host, Port: number}
}

func routedAddress(g *serviceGateway, target platformTarget) string {
	routed := g.routed([]platformTarget{target})[0]
	return net.JoinHostPort(routed.Host, strconv.Itoa(routed.Port))
}

func gatewayDial(t *testing.T, address string) *net.TCPConn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	return conn.(*net.TCPConn)
}

func tcpService(t *testing.T, serve func(*net.TCPConn)) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				serve(conn.(*net.TCPConn))
			}()
		}
	}()
	return listener.Addr().String()
}

func echoService(t *testing.T) string {
	return tcpService(t, func(conn *net.TCPConn) { _, _ = io.Copy(conn, conn) })
}

// ends reports that the peer closed the connection.
func ends(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err := io.Copy(io.Discard, conn)
	return !errors.Is(err, os.ErrDeadlineExceeded)
}

func TestGatewayPassThrough(t *testing.T) {
	g := gatewayFor(t, nil)
	conn := gatewayDial(t, routedAddress(g, gatewayTarget("other_tcp", echoService(t))))
	for _, text := range []string{"a", "bcd"} {
		_, _ = io.WriteString(conn, text)
		got := make([]byte, len(text))
		if _, err := io.ReadFull(conn, got); err != nil || string(got) != text {
			t.Fatal(string(got), err)
		}
	}
	// 32 MiB both ways, then a half close that must still return everything.
	data := make([]byte, 32<<20)
	_, _ = rand.Read(data)
	go func() {
		_, _ = conn.Write(data)
		_ = conn.CloseWrite()
	}()
	got, err := io.ReadAll(conn)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("transfer changed", len(got), err)
	}
}

func TestGatewayServiceSpeaksFirstAndHalfClose(t *testing.T) {
	g := gatewayFor(t, nil)
	late := make(chan string, 1)
	conn := gatewayDial(t, routedAddress(g, gatewayTarget("sftp", tcpService(t, func(c *net.TCPConn) {
		_, _ = io.WriteString(c, "hello")
		_ = c.CloseWrite()
		raw, _ := io.ReadAll(c)
		late <- string(raw)
	}))))
	if raw, err := io.ReadAll(conn); err != nil || string(raw) != "hello" {
		t.Fatal(string(raw), err)
	}
	_, _ = io.WriteString(conn, "after")
	_ = conn.CloseWrite()
	select {
	case got := <-late:
		if got != "after" {
			t.Fatal(got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("half close not passed on")
	}
}

func TestGatewayListenerIsStableAndRevocationCuts(t *testing.T) {
	g := gatewayFor(t, nil)
	target := gatewayTarget("other_tcp", echoService(t))
	address := routedAddress(g, target)
	conn := gatewayDial(t, address)
	_, _ = io.WriteString(conn, "x")
	_, _ = io.ReadFull(conn, make([]byte, 1))
	target.Name, target.Synced = "renamed", true
	if routedAddress(g, target) != address {
		t.Fatal("port changed")
	}
	_, _ = io.WriteString(conn, "y")
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Fatal("unrelated change cut the connection", err)
	}
	_, port, _ := net.SplitHostPort(address)
	number, _ := strconv.Atoi(port)
	if !gatewayPort(number) {
		t.Fatal("port not marked as the gateway's")
	}
	// A new address keeps the port and ends the old connections.
	next := gatewayTarget("other_tcp", tcpService(t, func(c *net.TCPConn) { _, _ = io.WriteString(c, "new") }))
	if routedAddress(g, next) != address || !ends(conn) {
		t.Fatal("address change not applied")
	}
	if raw, _ := io.ReadAll(gatewayDial(t, address)); string(raw) != "new" {
		t.Fatal(string(raw))
	}
	for name, change := range map[string]func(*platformTarget){
		"unshared": func(t *platformTarget) { no := false; t.Shared = &no },
		"disabled": func(t *platformTarget) { t.Disabled = true },
		"deleted":  func(t *platformTarget) { t.Deleted = true },
	} {
		shared := target
		address = routedAddress(g, shared)
		conn = gatewayDial(t, address)
		_, _ = io.WriteString(conn, "x")
		_, _ = io.ReadFull(conn, make([]byte, 1))
		change(&shared)
		if got := g.routed([]platformTarget{shared})[0]; got.Host != shared.Host || got.Port != shared.Port {
			t.Fatal(name, "still routed")
		}
		if !ends(conn) {
			t.Fatal(name, "connection survived")
		}
		if extra, err := net.DialTimeout("tcp", address, time.Second); err == nil {
			extra.Close()
			t.Fatal(name, "listener survived")
		}
	}
	if gatewayPort(number) {
		t.Fatal("closed port still marked")
	}
}

func TestGatewayFailsClosedWithoutListener(t *testing.T) {
	g := gatewayFor(t, nil)
	g.listen = func() (net.Listener, error) { return nil, errors.New("no ports") }
	plain := gatewayTarget("smb", "192.168.1.2:445")
	filtered := gatewayTarget("mcp", "192.168.1.2:80")
	filtered.ID, filtered.Tools = "b", &toolPolicy{}
	adapter := gatewayTarget("mcp", "192.168.1.2:9117")
	adapter.ID, adapter.Software = "c", "jackett"
	targets := []platformTarget{plain, filtered, adapter}
	for _, gateway := range []*serviceGateway{g, nil} {
		got := gateway.routed(targets)
		if got[0].Disabled || got[0].Host != plain.Host || !got[1].Disabled || !got[2].Disabled || targets[1].Disabled {
			t.Fatal(got)
		}
	}
	// An address the plan refuses is not hidden behind the loopback one.
	if got := gatewayFor(t, nil).routed([]platformTarget{gatewayTarget("smb", "8.8.8.8:445")})[0]; got.Host != "8.8.8.8" {
		t.Fatal(got.Host)
	}
}

func TestTrafficEvidence(t *testing.T) {
	setup := func(status string) string {
		return "\x00\x00\x00\x40\xfeSMB\x40\x00\x01\x00" + status + "\x01\x00" + strings.Repeat("\x00", 48)
	}
	negotiate := "\x00\x00\x00\x40\xfeSMB\x40\x00\x01\x00\x00\x00\x00\x00\x00\x00" + strings.Repeat("\x00", 48)
	hello := "\x16\x03\x01 hello"
	for _, c := range []struct {
		name, kind string
		steps      []string // ">" from the App, "<" from the service
		want       bool
	}{
		{"banner only", "other_tcp", []string{"<hi"}, false},
		{"no answer", "other_tcp", []string{">hi"}, false},
		{"both", "other_tcp", []string{"<hi", ">a", "<b"}, true},
		{"http ok", "jellyfin", []string{">GET", "<HTTP/1.1 200 OK"}, true},
		{"http refused", "webdav", []string{">GET", "<HTTP/1.1 401 Unauthorized"}, false},
		{"http then signed in", "webdav", []string{">GET", "<HTTP/1.1 401 Unauthorized", ">GET", "<HTTP/1.1 207 Multi"}, true},
		{"tls handshake", "plex", []string{">" + hello, "<\x16\x03\x03", "<more"}, false},
		{"tls data", "plex", []string{">" + hello, "<\x16\x03\x03", ">\x17\x03\x03", "<\x17\x03\x03"}, true},
		{"smb refused", "smb", []string{">n", "<" + negotiate, ">s", "<" + setup("\x16\x00\x00\xc0"), ">s", "<" + setup("\x6d\x00\x00\xc0")}, false},
		{"smb signed in", "smb", []string{">n", "<" + negotiate, ">s", "<" + setup("\x00\x00\x00\x00")}, true},
		{"sftp refused", "sftp", []string{"<SSH-2.0-x", ">k", "<" + strings.Repeat("k", 3000), ">a", "<no"}, false},
		{"sftp listing", "sftp", []string{"<SSH-2.0-x", ">k", "<" + strings.Repeat("k", 3000), ">a", "<" + strings.Repeat("l", 1500)}, true},
	} {
		e, got := &trafficEvidence{kind: c.kind}, false
		for _, step := range c.steps {
			if step[0] == '>' {
				e.sent([]byte(step[1:]))
			} else {
				got = e.received([]byte(step[1:]))
			}
		}
		if got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for range 200 {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

func TestGatewayAccessedUsesPlatformLock(t *testing.T) {
	p, _ := accountPlatform(t)
	target := gatewayTarget("other_tcp", echoService(t))
	p.state.Targets = []platformTarget{target}
	t.Cleanup(func() { p.gateway.routed(nil) })
	remote := func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.state.Targets[0].Remote != nil }

	p.mu.Lock()
	address := routedAddress(p.gateway, target)
	conn := gatewayDial(t, address)
	_, _ = io.WriteString(conn, "x")
	// Data flows and the plan can be recomputed while the platform is busy.
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	p.gateway.routed(p.state.Targets)
	p.mu.Unlock()
	eventually(t, "read not reported", remote)

	p.mu.Lock()
	p.state.Targets[0].Remote = nil
	p.mu.Unlock()
	gatewayDial(t, address).Close()
	time.Sleep(50 * time.Millisecond)
	if remote() {
		t.Fatal("a port probe counted as a read")
	}
}

// mcpUpstream answers like a lenient MCP server and records what it ran.
type mcpUpstream struct {
	url    string
	bodies chan string
	header chan http.Header
	reply  atomic.Pointer[func(http.ResponseWriter, *http.Request)]
}

const (
	toolsRequest = `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`
	toolsReply   = `{"jsonrpc":"2.0","id":7,"result":{"tools":[{"name":"search","inputSchema":{"type":"object","b":1,"a":12345678901234567890}},{"name":"wipe"}],"nextCursor":"n"}}`
)

func newMCPUpstream(t *testing.T) *mcpUpstream {
	u := &mcpUpstream{bodies: make(chan string, 100), header: make(chan http.Header, 100)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		u.header <- r.Header
		u.bodies <- r.Method + " " + r.Host + " " + string(raw)
		if reply := u.reply.Load(); reply != nil {
			(*reply)(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(raw), "tools/list") {
			_, _ = io.WriteString(w, toolsReply)
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`)
	}))
	t.Cleanup(server.Close)
	u.url = strings.TrimPrefix(server.URL, "http://")
	return u
}

func (u *mcpUpstream) answer(reply func(http.ResponseWriter, *http.Request)) { u.reply.Store(&reply) }

func (u *mcpUpstream) received() (string, http.Header) {
	select {
	case body := <-u.bodies:
		return body, <-u.header
	default:
		return "", nil
	}
}

func post(t *testing.T, address, body string, headers ...string) (int, string, http.Header) {
	t.Helper()
	request, _ := http.NewRequest("POST", "http://"+address+"/mcp", strings.NewReader(body))
	request.Host = "app.example"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer app")
	for i := 0; i < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(raw), response.Header
}

func TestGatewayMCPPolicy(t *testing.T) {
	var reads atomic.Int32
	reported := func(want int32) func() bool { return func() bool { return reads.Load() == want } }
	g := gatewayFor(t, func(string) { reads.Add(1) })
	upstream := newMCPUpstream(t)
	target := gatewayTarget("mcp", upstream.url)
	legacy := routedAddress(g, target)
	open := gatewayDial(t, legacy)
	if _, body, _ := post(t, legacy, toolsRequest); body != toolsReply {
		t.Fatal("without a policy nothing changes", body)
	}
	upstream.received()
	eventually(t, "legacy read not reported", reported(1))
	target.Tools = &toolPolicy{Allowed: []string{"search"}}
	address := routedAddress(g, target)
	if address != legacy || !ends(open) {
		t.Fatal("unfiltered connection survived the policy")
	}

	if _, body, _ := post(t, address, toolsRequest); body != strings.Replace(toolsReply, `,{"name":"wipe"}`, "", 1) {
		t.Fatal(body)
	}
	eventually(t, "list not reported", reported(2))
	upstream.received()

	// The service sees the host and token the App sent.
	call := `{"jsonrpc":"2.0","id":9007199254740993,"method":"tools/call","params":{"name":"search","arguments":{"q":"a","Q":"b"}}}`
	if status, _, _ := post(t, address, call, "Mcp-Name", "wipe", "Mcp-Method", "x", "Accept-Encoding", "gzip"); status != 200 {
		t.Fatal(status)
	}
	if got, h := upstream.received(); got != "POST app.example "+call || h.Get("Authorization") != "Bearer app" || h.Get("Mcp-Name") != "search" || h.Get("Mcp-Method") != "tools/call" || h.Get("Accept-Encoding") != "" {
		t.Fatal(got, h)
	}
	eventually(t, "call not reported", reported(3))

	wipe := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"wipe"}}`
	for name, c := range map[string]struct {
		body   string
		status int
		header []string
	}{
		"denied":           {wipe, 200, nil},
		"escaped":          {`{"jsonrpc":"2.0","id":7,"\u006dethod":"tools\/call","params":{"name":"\u0077ipe"}}`, 200, nil},
		"batch":            {`[{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"search"}},` + wipe + `]`, 200, nil},
		"notification":     {`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"wipe"}}`, 400, nil},
		"two methods":      {`{"jsonrpc":"2.0","id":7,"method":"ping","method":"tools/call","params":{"name":"wipe"}}`, 400, nil},
		"two names":        {`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search","name":"wipe"}}`, 400, nil},
		"escaped twice":    {`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search","\u006eame":"wipe"}}`, 400, nil},
		"case of method":   {`{"jsonrpc":"2.0","id":7,"method":"ping","Method":"tools/call","params":{"name":"wipe"}}`, 400, nil},
		"case of name":     {`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search","NAME":"wipe"}}`, 400, nil},
		"case of params":   {`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search"},"Param\u017f":{"name":"wipe"}}`, 400, nil},
		"method value":     {`{"jsonrpc":"2.0","id":7,"method":"Tools/Call","params":{"name":"wipe"}}`, 400, nil},
		"method space":     {`{"jsonrpc":"2.0","id":7,"method":"tools/call ","params":{"name":"wipe"}}`, 400, nil},
		"method and reply": {`{"jsonrpc":"2.0","id":7,"result":{},"method":"tools/call","params":{"name":"wipe"}}`, 400, nil},
		"trailing":         {`{"jsonrpc":"2.0","id":7,"method":"ping"}` + wipe, 400, nil},
		"nested batch":     {`[[` + wipe + `]]`, 400, nil},
		"empty batch":      {`[]`, 400, nil},
		"positional":       {`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":["wipe"]}`, 400, nil},
		"not utf-8":        {strings.Replace(wipe, "wipe", "wipe\xff", 1), 400, nil},
		"text":             {wipe, 415, []string{"Content-Type", "text/plain"}},
		"utf-7":            {toolsRequest, 415, []string{"Content-Type", "application/json; charset=utf-7"}},
		"compressed":       {"\x1f\x8b", 415, []string{"Content-Encoding", "gzip"}},
		"upgrade":          {`{}`, 400, []string{"Connection", "Upgrade", "Upgrade", "h2c"}},
		"batch header":     {`[` + toolsRequest + `]`, 400, []string{"Mcp-Method", "tools/list"}},
		"too large":        {`{"jsonrpc":"2.0","id":7,"method":"` + strings.Repeat("a", mcpRequestLimit) + `"}`, 413, nil},
	} {
		status, body, _ := post(t, address, c.body, c.header...)
		if status != c.status || !strings.Contains(body, `"error"`) {
			t.Errorf("%s: %d %.200s", name, status, body)
		}
		if got, _ := upstream.received(); got != "" {
			t.Errorf("%s: forwarded %.200s", name, got)
		}
		if name == "batch" && (!strings.Contains(body, "batch_refused") || !strings.Contains(body, `"id":9`) || body[0] != '[') {
			t.Error(body)
		}
	}
	for _, c := range [][2]string{{"POST", "/admin"}, {"GET", "/mcp/../admin"}, {"GET", "/%6dcp"}, {"PUT", "/mcp"}, {"OPTIONS", "/mcp"}} {
		conn := gatewayDial(t, address)
		_, _ = io.WriteString(conn, c[0]+" "+c[1]+" HTTP/1.1\r\nHost: a\r\nContent-Length: 0\r\n\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		if got, _ := upstream.received(); !strings.Contains(line, " 404 ") && !strings.Contains(line, " 405 ") || got != "" {
			t.Error(c, line, got)
		}
	}
	if reads.Load() != 3 {
		t.Fatal("a refused call counted as a read")
	}

	// A changed policy applies at once, on the same port; empty means none.
	target.Tools = &toolPolicy{Allowed: []string{}}
	if routedAddress(g, target) != address {
		t.Fatal("port changed")
	}
	if _, body, _ := post(t, address, toolsRequest); !strings.Contains(body, `"tools":[]`) {
		t.Fatal(body)
	}
	upstream.received()
	_, body, _ := post(t, address, call)
	if got, _ := upstream.received(); !strings.Contains(body, "tool_not_allowed") || !strings.Contains(body, "9007199254740993") || got != "" {
		t.Fatal(body, got)
	}
}

func TestGatewayMCPResponses(t *testing.T) {
	g := gatewayFor(t, nil)
	upstream := newMCPUpstream(t)
	target := gatewayTarget("mcp", upstream.url)
	target.Tools = &toolPolicy{Allowed: []string{"search"}}
	address := routedAddress(g, target)
	for _, c := range []struct {
		name, kind, encoding, body, want string
		code, status                     int
	}{
		{"sse", "text/event-stream", "", ": hi\r\nid: 1\r\nevent: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\r\ndata: \"result\":{\"tools\":[{\"name\":\"wipe\"},{\"name\":\"search\"}]}}\r\n\r\n",
			": hi\nid: 1\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"tools\":[{\"name\":\"search\"}]}}\n\n", 200, 200},
		{"sse priming and CR", "text/event-stream; charset=utf-8", "", "id: 0\rdata:\r\rdata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/x\"}\r\r",
			"id: 0\ndata: \n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/x\"}\n\n", 200, 200},
		{"batch", "application/json", "", `[{"jsonrpc":"2.0","id":7,"result":{"tools":[{"name":"wipe"}]}},{"jsonrpc":"2.0","id":8,"result":{}}]`,
			`[{"jsonrpc":"2.0","id":7,"result":{"tools":[]}},{"jsonrpc":"2.0","id":8,"result":{}}]`, 200, 200},
		{"wrong type", "text/plain", "", toolsReply, "response_not_inspectable", 200, 502},
		{"gzip", "application/json", "gzip", toolsReply, "response_not_inspectable", 200, 502},
		{"twice", "application/json", "", `{"jsonrpc":"2.0","id":7,"result":{},"result":{"tools":[{"name":"wipe"}]}}`, "response_not_inspectable", 200, 502},
		{"case", "application/json", "", `{"jsonrpc":"2.0","id":7,"result":{"Tools":[{"name":"wipe"}]}}`, "response_not_inspectable", 200, 502},
		{"error status", "application/json", "", `{"error":"unauthorized"}`, `{"error":"unauthorized"}`, 401, 401},
		{"error text", "text/html", "", `<p>`, "", 404, 404},
		{"accepted", "text/plain", "", `Accepted`, "", 202, 202},
	} {
		upstream.answer(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", c.kind)
			w.Header().Set("Mcp-Session-Id", "s1")
			if c.encoding != "" {
				w.Header().Set("Content-Encoding", c.encoding)
			}
			w.WriteHeader(c.code)
			_, _ = io.WriteString(w, c.body)
		})
		status, body, header := post(t, address, toolsRequest)
		if status != c.status || body != c.want && !(status == 502 && strings.Contains(body, c.want) && !strings.Contains(body, "wipe")) {
			t.Errorf("%s: %d %q", c.name, status, body)
		}
		if status != 502 && header.Get("Mcp-Session-Id") != "s1" {
			t.Errorf("%s: session lost", c.name)
		}
	}
	// An event that cannot be checked ends the stream.
	upstream.answer(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: nonsense wipe\n\n")
	})
	if _, body, _ := post(t, address, toolsRequest); strings.Contains(body, "wipe") {
		t.Fatal(body)
	}
}

func TestGatewayMCPStreamIsLiveAndRevocable(t *testing.T) {
	g := gatewayFor(t, nil)
	upstream := newMCPUpstream(t)
	next, gone := make(chan string), make(chan bool, 1)
	upstream.answer(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_ = http.NewResponseController(w).Flush()
		for {
			select {
			case event := <-next:
				_, _ = io.WriteString(w, event)
				_ = http.NewResponseController(w).Flush()
			case <-r.Context().Done():
				gone <- true
				return
			}
		}
	})
	target := gatewayTarget("mcp", upstream.url)
	target.Tools = &toolPolicy{Allowed: []string{"search"}}
	address := routedAddress(g, target)
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	request, _ := http.NewRequest("DELETE", "http://"+address+"/mcp", nil)
	if response, err := client.Do(request); err != nil || response.StatusCode != 204 {
		t.Fatal(response, err)
	}
	response, err := client.Get("http://" + address + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	for _, id := range []string{"1", "2"} {
		next <- "data: {\"jsonrpc\":\"2.0\",\"method\":\"n" + id + "\"}\n\n"
		if line, err := reader.ReadString('\n'); err != nil || !strings.Contains(line, "n"+id) {
			t.Fatal(line, err)
		}
		_, _ = reader.ReadString('\n')
	}
	// The policy of the moment applies to a list on an already open stream.
	target.Tools = &toolPolicy{}
	routedAddress(g, target)
	next <- "data: " + toolsReply + "\n\n"
	if line, err := reader.ReadString('\n'); err != nil || !strings.Contains(line, `"tools":[]`) {
		t.Fatal(line, err)
	}
	g.routed(nil)
	if _, err := io.ReadAll(reader); err == nil {
		t.Fatal("stream ended normally")
	}
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Fatal("service still serves the stream")
	}
}

func TestGatewayAdapter(t *testing.T) {
	var reads atomic.Int32
	g := gatewayFor(t, func(string) { reads.Add(1) })
	indexer := adapterJackett(t).target
	target := gatewayTarget("mcp", "127.0.0.1:1")
	target.Software, target.AdapterToken, target.Password = "jackett", "adapter-token", "fake-key"
	address := routedAddress(g, target)
	name := adapterTools(target)[0].Name
	ask := func(method, params string) (int, string) {
		status, body, _ := post(t, address, `{"jsonrpc":"2.0","id":7,"method":"`+method+`","params":`+params+`}`, "Authorization", "Bearer adapter-token")
		return status, body
	}
	call := `{"name":"` + name + `","arguments":{"query":"x"}}`
	if status, _, _ := post(t, address, toolsRequest); status != 401 {
		t.Fatal("token not checked", status)
	}
	if status, body := ask("tools/list", "{}"); status != 200 || !strings.Contains(body, `"`+name+`"`) {
		t.Fatal(status, body)
	}
	if _, body := ask("tools/call", call); !strings.Contains(body, `"isError":true`) {
		t.Fatal(body)
	}
	handler := g.routes["a"].link.adapter.Load()
	target.Name, target.Tools = "renamed", &toolPolicy{}
	if routedAddress(g, target) != address || g.routes["a"].link.adapter.Load() != handler {
		t.Fatal("port or handler changed")
	}
	if _, body := ask("tools/list", "{}"); !strings.Contains(body, `"tools":[]`) {
		t.Fatal(body)
	}
	if _, body := ask("tools/call", call); !strings.Contains(body, "tool_not_allowed") {
		t.Fatal(body)
	}
	time.Sleep(30 * time.Millisecond)
	if reads.Load() != 0 {
		t.Fatal("the adapter's own answers counted as a read")
	}
	// A new address and token replace the handler; now the software answers.
	target.Host, target.Port, target.Password, target.Tools, target.AdapterToken = indexer.Host, indexer.Port, indexer.Password, nil, "other"
	if routedAddress(g, target) != address {
		t.Fatal("port changed")
	}
	if status, _ := ask("tools/list", "{}"); status != 401 {
		t.Fatal("old token still accepted", status)
	}
	target.AdapterToken = "adapter-token"
	routedAddress(g, target)
	if _, body := ask("tools/call", call); strings.Contains(body, `"isError":true`) {
		t.Fatal(body)
	}
	eventually(t, "search not reported", func() bool { return reads.Load() == 1 })
}

func TestAdapterEndpointStreamsAndSurvivesPanic(t *testing.T) {
	call := func(handler http.HandlerFunc) (*http.Response, error) {
		a := &adapterEndpoint{handler: handler}
		a.once.Do(func() {})
		u, _ := url.Parse("http://x/mcp?a=1")
		return a.roundTrip((&http.Request{Method: "GET", URL: u, Header: http.Header{}}).WithContext(context.Background()))
	}
	response, err := call(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/mcp?a=1" {
			t.Error(r.RequestURI)
		}
		_, _ = io.WriteString(w, "ok")
	})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := io.ReadAll(response.Body); response.StatusCode != 200 || string(raw) != "ok" {
		t.Fatal(string(raw))
	}
	if response, err = call(func(http.ResponseWriter, *http.Request) { panic("x") }); err != nil || response.StatusCode != 500 {
		t.Fatal(response, err)
	}
}
