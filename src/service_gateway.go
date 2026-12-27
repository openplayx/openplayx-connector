package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// serviceGateway stands between frpc and the shared services. Every shared
// service gets a loopback listener, so withdrawing it also cuts the open
// connections, the tools of an MCP server can be limited, and a read by a
// Space device is noticed.
type serviceGateway struct {
	accessed func(id string)
	listen   func() (net.Listener, error)

	mu     sync.Mutex // taken with connectorPlatform.mu held, never before it
	routes map[string]*gatewayRoute
	// Tools last seen per service (service_tools.go).
	offered map[string]offeredTools
}

func newServiceGateway(accessed func(id string)) *serviceGateway {
	return &serviceGateway{accessed: accessed, routes: map[string]*gatewayRoute{}, offered: map[string]offeredTools{},
		listen: func() (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }}
}

// routed returns the targets with the addresses frpc must forward to. The
// caller holds connectorPlatform.mu, so nothing here waits for the network or
// calls accessed.
func (g *serviceGateway) routed(targets []platformTarget) []platformTarget {
	result := slices.Clone(targets)
	if g == nil {
		for i := range result {
			if result[i].linkKind() != linkPlain {
				result[i].Disabled = true
			}
		}
		return result
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	live := map[string]bool{}
	for i := range result {
		t := &result[i]
		// platformPlan refuses an invalid address; keep it visible there.
		if t.Deleted || t.Disabled || !t.shared() || !platformHost(t.Host) || t.Port < 1 || t.Port > 65535 {
			continue
		}
		route := g.routes[t.ID]
		if route == nil {
			listener, err := g.listen()
			if err != nil {
				// Without the gateway nothing would enforce the policy.
				if t.linkKind() != linkPlain {
					t.Disabled = true
				}
				continue
			}
			route = &gatewayRoute{listener: listener, port: listener.Addr().(*net.TCPAddr).Port}
			gatewayPorts.Store(route.port, true)
			route.configure(*t, g.accessed)
			g.routes[t.ID] = route
			go route.accept()
		} else {
			route.configure(*t, g.accessed)
		}
		live[t.ID] = true
		t.Host, t.Port = "127.0.0.1", route.port
	}
	// Closed last: a port freed here must not go to another service while frpc
	// still forwards the old one to it.
	for id, route := range g.routes {
		if !live[id] {
			route.close()
			delete(g.routes, id)
		}
	}
	return result
}

// gatewayPorts are the loopback ports in use by gateways.
var gatewayPorts sync.Map

// gatewayPort reports a port the network scan must leave alone: the service
// would be found twice, and the scan would look like a read by the App.
func gatewayPort(port int) bool {
	_, used := gatewayPorts.Load(port)
	return used
}

type linkKind string

const (
	linkPlain   linkKind = "plain"
	linkMCP     linkKind = "mcp"
	linkAdapter linkKind = "adapter"
)

func (t platformTarget) linkKind() linkKind {
	switch {
	case t.adapter():
		return linkAdapter
	case t.Type == "mcp" && t.Tools != nil && !t.tlsApplication():
		return linkMCP
	}
	return linkPlain
}

// tlsApplication reports TLS between the App and the service: the Connector
// only sees encrypted bytes.
func (t platformTarget) tlsApplication() bool {
	return t.application("scheme") == "https" && !t.adapter()
}

func (t platformTarget) application(key string) string {
	application, _ := t.SourceDescriptor["application"].(map[string]any)
	return stringValue(application[key])
}

// mcpPaths are the paths the MCP endpoint may be at.
func (t platformTarget) mcpPaths() []string {
	if t.adapter() {
		return []string{"/mcp"}
	}
	if path := t.application("basePath"); path != "" && path != "/" {
		return []string{path}
	}
	return append([]string{"/"}, mcpProbePaths...)
}

// gatewayRoute is the stable listener of one service.
type gatewayRoute struct {
	listener net.Listener
	port     int
	mu       sync.Mutex
	link     *serviceLink
}

func (r *gatewayRoute) current() *serviceLink {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.link
}

func (r *gatewayRoute) configure(t platformTarget, accessed func(string)) {
	kind := t.linkKind()
	key := strings.Join([]string{string(kind), t.Type, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), strings.Join(t.mcpPaths(), " ")}, "|")
	if kind == linkAdapter {
		// Its address is only used by the handler, which update replaces.
		key = string(kind)
	}
	r.mu.Lock()
	previous := r.link
	if previous == nil || previous.key != key {
		r.link = newServiceLink(kind, key, t, accessed)
	}
	r.link.update(t)
	if previous == r.link {
		previous = nil
	}
	r.mu.Unlock()
	if previous != nil {
		previous.close()
	}
}

func (r *gatewayRoute) accept() {
	for {
		conn, err := r.listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(50 * time.Millisecond) // e.g. out of file descriptors
			continue
		}
		go r.current().serve(conn)
	}
}

func (r *gatewayRoute) close() {
	gatewayPorts.Delete(r.port)
	_ = r.listener.Close()
	r.current().close()
}

// serviceLink is what the connections of a route depend on. A different
// address or mode gets a new link and ends the connections of the old one.
type serviceLink struct {
	id, key, kind, address string
	paths                  []string
	accessed               func(string)
	reporting              atomic.Bool
	ctx                    context.Context
	cancel                 context.CancelFunc

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]bool

	// Filtered modes only.
	policy   atomic.Pointer[toolPolicy]
	adapter  atomic.Pointer[adapterEndpoint]
	upstream *http.Transport
	inbox    *connListener
	server   *http.Server
	proxy    *httputil.ReverseProxy
}

func newServiceLink(kind linkKind, key string, t platformTarget, accessed func(string)) *serviceLink {
	l := &serviceLink{id: t.ID, key: key, kind: string(kind), address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)),
		paths: t.mcpPaths(), accessed: accessed, conns: map[net.Conn]bool{}}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	if kind == linkPlain {
		l.kind = t.Type
		return l
	}
	silent := log.New(io.Discard, "", 0)
	l.proxy = &httputil.ReverseProxy{FlushInterval: -1, ErrorLog: silent, ModifyResponse: l.filterResponse, ErrorHandler: proxyFailed,
		Rewrite: func(r *httputil.ProxyRequest) {
			// Out.Host stays what the App sent, as without the gateway.
			r.Out.URL.Scheme, r.Out.URL.Host = "http", l.address
		}}
	if kind == linkAdapter {
		l.proxy.Transport = roundTripper(func(r *http.Request) (*http.Response, error) { return l.adapter.Load().roundTrip(r) })
	} else {
		// A short idle time stays below the servers' own, so a call is not
		// sent on a connection the server is just closing.
		l.upstream = &http.Transport{DialContext: (&net.Dialer{Timeout: gatewayDialTimeout}).DialContext, DisableCompression: true,
			MaxIdleConnsPerHost: 8, IdleConnTimeout: 3 * time.Second}
		l.proxy.Transport = l.upstream
	}
	l.inbox = newConnListener(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	l.server = &http.Server{Handler: l, ErrorLog: silent, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 5 * time.Minute,
		ConnState: func(conn net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				l.release(conn)
			}
		}}
	go func() { _ = l.server.Serve(l.inbox) }()
	return l
}

// update applies what may change without ending connections.
func (l *serviceLink) update(t platformTarget) {
	l.policy.Store(t.Tools)
	if l.kind == string(linkAdapter) {
		if old := l.adapter.Load(); old == nil || !old.serves(t) {
			l.adapter.Store(&adapterEndpoint{target: t})
		}
	}
}

func (l *serviceLink) hold(conn net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		_ = conn.Close()
		return false
	}
	l.conns[conn] = true
	return true
}

func (l *serviceLink) release(conn net.Conn) {
	_ = conn.Close()
	l.mu.Lock()
	delete(l.conns, conn)
	l.mu.Unlock()
}

func (l *serviceLink) close() {
	l.cancel()
	l.mu.Lock()
	l.closed = true
	conns := slices.Collect(maps.Keys(l.conns))
	l.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
	if l.server != nil {
		_ = l.server.Close()
	}
	if l.upstream != nil {
		l.upstream.CloseIdleConnections()
	}
}

// report tells the platform about a real read. It never blocks the transfer:
// accessed waits for connectorPlatform.mu.
func (l *serviceLink) report() {
	if l.accessed == nil || !l.reporting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer l.reporting.Store(false)
		if l.ctx.Err() == nil {
			l.accessed(l.id)
		}
	}()
}

func (l *serviceLink) serve(conn net.Conn) {
	if !l.hold(conn) {
		return
	}
	if l.inbox == nil {
		l.forward(conn)
		l.release(conn)
	} else if !l.inbox.deliver(conn) {
		l.release(conn)
	}
}

const (
	gatewayDialTimeout = 10 * time.Second
	// How long a service may stay silent after the App closed its direction.
	// frpc closes completely, which looks the same as a half close from here.
	halfClosedIdle = 10 * time.Minute
)

// forward copies bytes both ways. The first ones are looked at to recognise a
// real read; after that io.Copy moves the data (splice on Linux).
func (l *serviceLink) forward(client net.Conn) {
	service, err := (&net.Dialer{Timeout: gatewayDialTimeout}).DialContext(l.ctx, "tcp", l.address)
	if err != nil || !l.hold(service) {
		return
	}
	defer l.release(service)
	seen := &trafficEvidence{kind: l.kind}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		pump(service, client, seen.sent, nil)
		_ = service.SetReadDeadline(time.Now().Add(halfClosedIdle))
	}()
	pump(client, service, seen.received, l.report)
	<-finished
}

// pump copies until the source ends and passes the end on. An error ends both
// directions. watch returns true when it has seen enough.
func pump(destination, source net.Conn, watch func([]byte) bool, proven func()) {
	fail := func() {
		_ = source.Close()
		_ = destination.Close()
	}
	buffer := make([]byte, 32*1024)
	for watching := true; watching; {
		n, err := source.Read(buffer)
		if n > 0 {
			enough := watch(buffer[:n])
			if _, err := destination.Write(buffer[:n]); err != nil {
				fail()
				return
			}
			if enough {
				watching = false
				if proven != nil {
					proven()
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				fail()
				return
			}
			closeWrite(destination)
			return
		}
	}
	buffer = nil
	for {
		n, err := io.Copy(destination, source)
		if n > 0 && errors.Is(err, os.ErrDeadlineExceeded) {
			// Half closed but still sending.
			_ = source.SetReadDeadline(time.Now().Add(halfClosedIdle))
			continue
		}
		if err != nil {
			fail()
			return
		}
		closeWrite(destination)
		return
	}
}

func closeWrite(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	} else {
		_ = conn.Close()
	}
}

// trafficEvidence decides when a forwarded connection proves that the App got
// data from the service. An open port, a TLS handshake that fails or a refused
// sign-in must not count as far as the protocol shows it.
type trafficEvidence struct {
	kind      string
	mu        sync.Mutex
	started   bool
	tls       bool
	asked     bool // the App sent something since the service last did
	rounds    int
	delivered int
	proven    bool
}

func (e *trafficEvidence) sent(chunk []byte) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.started {
		e.started = true
		e.tls = len(chunk) > 1 && chunk[0] == 0x16 && chunk[1] == 3
	}
	e.asked = true
	return e.proven
}

// An SFTP sign-in is encrypted. Key exchange and refused attempts stay below
// this size; a folder listing or file goes beyond it.
const sftpEvidence = 4096

func (e *trafficEvidence) received(chunk []byte) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.delivered += len(chunk)
	if e.asked {
		e.asked = false
		e.rounds++
	}
	if e.rounds == 0 {
		return false
	}
	switch {
	case e.tls:
		// The first answer is the server's half of the handshake; the App only
		// goes on after it has accepted the certificate.
		e.proven = e.rounds > 1
	case e.kind == "smb":
		e.proven = smbSignedIn(chunk)
	case e.kind == "sftp":
		e.proven = e.delivered >= sftpEvidence
	case e.kind == "other_tcp":
		e.proven = true
	default:
		e.proven = len(chunk) >= 12 && string(chunk[:7]) == "HTTP/1." && (chunk[9] == '2' || string(chunk[9:12]) == "304")
	}
	return e.proven
}

// smbSignedIn recognises a successful SMB2 session setup, or encrypted SMB3
// which only follows one.
func smbSignedIn(chunk []byte) bool {
	if len(chunk) < 18 {
		return false
	}
	switch string(chunk[4:8]) {
	case "\xfdSMB":
		return true
	case "\xfeSMB":
		return string(chunk[12:16]) == "\x00\x00\x00\x00" && chunk[16] == 1 && chunk[17] == 0
	}
	return false
}

// toolPolicy lists the MCP tools the App may call.
type toolPolicy struct {
	Allowed []string `json:"allowed"`
	// Known are the tools the user has already decided about, so a tool that
	// appears later can be shown as new.
	Known []string `json:"known,omitempty"`
}

// allows: no policy means everything, as before policies existed.
func (p *toolPolicy) allows(name string) bool { return p == nil || slices.Contains(p.Allowed, name) }

func (t platformTarget) toolsView() any {
	if t.Tools == nil {
		return nil
	}
	return obj{"allowed": append([]string{}, t.Tools.Allowed...)}
}

const (
	mcpRequestLimit  = 8 << 20
	mcpResponseLimit = 32 << 20
)

// mcpExchange carries what the request was to its response.
type mcpExchange struct {
	toolCall bool
	proven   atomic.Bool
}

type mcpExchangeKey struct{}

// ServeHTTP lets only inspected MCP messages through.
func (l *serviceLink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	if !slices.ContainsFunc(l.paths, func(p string) bool { return path == p || path == strings.TrimSuffix(p, "/")+"/" }) {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Upgrade") != "" {
		rpcReject(w, http.StatusBadRequest, -32600, "Protocol upgrades are not supported.", "invalid_request")
		return
	}
	exchange := &mcpExchange{}
	switch r.Method {
	case http.MethodPost:
		body, done := l.inspectPost(w, r, exchange)
		if done {
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Type", "application/json")
	case http.MethodGet, http.MethodDelete:
		if r.ContentLength != 0 {
			rpcReject(w, http.StatusBadRequest, -32600, "Unexpected request body.", "invalid_request")
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	r.TransferEncoding, r.Trailer = nil, nil
	for _, name := range []string{"Accept-Encoding", "Content-Encoding", "Content-Length", "Trailer", "Expect"} {
		r.Header.Del(name)
	}
	ctx, cancel := context.WithCancel(context.WithValue(r.Context(), mcpExchangeKey{}, exchange))
	defer cancel()
	defer context.AfterFunc(l.ctx, cancel)()
	l.proxy.ServeHTTP(w, r.WithContext(ctx))
	if exchange.proven.Load() {
		l.report()
	}
}

// inspectPost returns the re-encoded messages to forward, or answers itself.
func (l *serviceLink) inspectPost(w http.ResponseWriter, r *http.Request, exchange *mcpExchange) ([]byte, bool) {
	kinds := r.Header.Values("Content-Type")
	media, params, err := mime.ParseMediaType(strings.Join(kinds, ","))
	charset := params["charset"]
	if len(kinds) != 1 || err != nil || media != "application/json" || charset != "" && !strings.EqualFold(charset, "utf-8") || !plainEncoding(r.Header) {
		rpcReject(w, http.StatusUnsupportedMediaType, -32600, "Send plain application/json.", "invalid_request")
		return nil, true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpRequestLimit))
	if err != nil {
		rpcReject(w, http.StatusRequestEntityTooLarge, -32600, "The request is too large or incomplete.", "invalid_request")
		return nil, true
	}
	messages, batch, err := rpcMessages(raw)
	if err != nil {
		rpcReject(w, http.StatusBadRequest, -32700, "The request is not valid, unambiguous JSON.", "invalid_request")
		return nil, true
	}
	policy := l.policy.Load()
	denied := false
	replies := [][]byte{}
	forward := make([][]byte, len(messages))
	for i, message := range messages {
		out, refused, err := message.request(policy)
		if err != nil {
			rpcReject(w, http.StatusBadRequest, -32600, "The request is not a valid MCP message.", "invalid_request")
			return nil, true
		}
		forward[i] = out
		denied = denied || refused
		exchange.toolCall = exchange.toolCall || message.method == "tools/call"
	}
	if denied {
		// A batch with a refused call is refused as a whole, so the App never
		// has to match a partly forwarded one.
		for _, message := range messages {
			id := message.value("id")
			if id == nil || message.method == "" {
				continue
			}
			text, code := "Not run: another call in this batch is not allowed.", "batch_refused"
			if message.refused {
				text, code = "This tool is not allowed by the OpenPlayX Connector.", "tool_not_allowed"
			}
			replies = append(replies, rpcError(id, -32602, text, code))
		}
		if len(replies) == 0 {
			rpcReject(w, http.StatusBadRequest, -32602, "This tool is not allowed by the OpenPlayX Connector.", "tool_not_allowed")
			return nil, true
		}
		writeRPC(w, http.StatusOK, joinMessages(replies, batch))
		return nil, true
	}
	// Newer clients repeat the method and tool name in headers, which a server
	// or proxy may act on: they must say what was inspected.
	for name, value := range map[string]string{"Mcp-Method": messages[0].method, "Mcp-Name": messages[0].tool} {
		if len(r.Header.Values(name)) == 0 || name == "Mcp-Name" && messages[0].method != "tools/call" {
			continue
		}
		if batch {
			rpcReject(w, http.StatusBadRequest, -32600, "Method headers need a single message.", "invalid_request")
			return nil, true
		}
		r.Header.Set(name, headerText(value))
	}
	return joinMessages(forward, batch), false
}

func headerText(value string) string {
	if strings.TrimSpace(value) == value && strings.IndexFunc(value, func(c rune) bool { return c < 0x20 || c > 0x7e }) < 0 {
		return value
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(value)) + "?="
}

func plainEncoding(header http.Header) bool {
	for _, value := range header.Values("Content-Encoding") {
		if value != "" && !strings.EqualFold(value, "identity") {
			return false
		}
	}
	return true
}

var errNotInspectable = errors.New("response_not_inspectable")

// filterResponse removes tools that are not allowed. A successful response
// that cannot be inspected is refused; an error keeps its status and headers.
func (l *serviceLink) filterResponse(response *http.Response) error {
	exchange, _ := response.Request.Context().Value(mcpExchangeKey{}).(*mcpExchange)
	if exchange == nil || response.StatusCode < 200 {
		return errNotInspectable
	}
	success := response.StatusCode < 300
	media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	plain := plainEncoding(response.Header)
	response.Header.Del("Content-Length")
	response.ContentLength, response.Trailer = -1, nil
	if success && plain && media == "text/event-stream" {
		response.Body = &filteredStream{link: l, exchange: exchange, body: response.Body, events: newEventReader(response.Body)}
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, mcpResponseLimit+1))
	_ = response.Body.Close()
	var filtered []byte
	if len(raw) > 0 && (err != nil || !plain || media != "application/json" || len(raw) > mcpResponseLimit) {
		err = errNotInspectable
	} else if err == nil && len(raw) > 0 {
		var proven bool
		filtered, proven, err = l.filterMessages(raw, exchange)
		exchange.proven.Store(proven && success)
	}
	if err != nil {
		// A notification or the end of a session has no answer to lose.
		silent := response.StatusCode == http.StatusAccepted || response.Request.Method == http.MethodDelete
		if success && !silent {
			return errNotInspectable
		}
		filtered = nil
		response.Header.Del("Content-Type")
		response.Header.Del("Content-Encoding")
	}
	if len(filtered) > 0 {
		response.ContentLength = int64(len(filtered))
		response.Header.Set("Content-Length", strconv.Itoa(len(filtered)))
	}
	response.Body = io.NopCloser(bytes.NewReader(filtered))
	return nil
}

func (l *serviceLink) filterMessages(raw []byte, exchange *mcpExchange) ([]byte, bool, error) {
	messages, batch, err := rpcMessages(raw)
	if err != nil {
		return nil, false, err
	}
	policy := l.policy.Load()
	proven := false
	out := make([][]byte, len(messages))
	for i, message := range messages {
		answered, failed := false, false
		if out[i], answered, failed, err = message.response(policy); err != nil {
			return nil, false, err
		}
		if l.kind == string(linkAdapter) {
			// The adapter answers everything else itself, without the software.
			answered = answered && exchange.toolCall && !failed
		}
		proven = proven || answered
	}
	return joinMessages(out, batch), proven, nil
}

// filteredStream filters one server-sent event per Read.
type filteredStream struct {
	link     *serviceLink
	exchange *mcpExchange
	body     io.ReadCloser
	events   *eventReader
	pending  []byte
	proven   bool
}

func (s *filteredStream) Read(buffer []byte) (int, error) {
	for len(s.pending) == 0 {
		if s.proven {
			// The event with the result has been written to the App.
			s.proven = false
			s.link.report()
		}
		event, err := s.events.next()
		if err != nil {
			return 0, err
		}
		if len(event.data) > 0 {
			filtered, proven, err := s.link.filterMessages(event.data, s.exchange)
			if err != nil {
				return 0, errNotInspectable
			}
			event.data, s.proven = filtered, proven
		}
		s.pending = event.encode()
	}
	n := copy(buffer, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *filteredStream) Close() error { return s.body.Close() }

type serverEvent struct {
	fields  []string // id, event, retry and comments as received
	data    []byte
	hasData bool
}

func (e serverEvent) encode() []byte {
	var out bytes.Buffer
	for _, field := range e.fields {
		out.WriteString(field + "\n")
	}
	if e.hasData {
		for _, line := range bytes.Split(e.data, []byte("\n")) {
			out.WriteString("data: ")
			out.Write(line)
			out.WriteByte('\n')
		}
	}
	out.WriteByte('\n')
	return out.Bytes()
}

// eventReader parses text/event-stream, with any of its three line endings.
type eventReader struct {
	reader *bufio.Reader
	skipLF bool
	first  bool
}

func newEventReader(r io.Reader) *eventReader {
	return &eventReader{reader: bufio.NewReader(r), first: true}
}

func (r *eventReader) line(limit int) (string, error) {
	var line []byte
	for {
		c, err := r.reader.ReadByte()
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				return string(line), nil
			}
			return "", err
		}
		if r.skipLF {
			r.skipLF = false
			if c == '\n' {
				continue
			}
		}
		if c == '\n' || c == '\r' {
			// Do not wait for the LF after a CR: the next event may be far off.
			r.skipLF = c == '\r'
			return string(line), nil
		}
		if len(line) >= limit {
			return "", errNotInspectable
		}
		line = append(line, c)
	}
}

func (r *eventReader) next() (serverEvent, error) {
	event := serverEvent{}
	size := 0
	for {
		line, err := r.line(mcpResponseLimit - size)
		if err == io.EOF && event.hasData {
			return event, nil // the server left out the last blank line
		}
		if err != nil {
			return serverEvent{}, err
		}
		if r.first {
			r.first = false
			line = strings.TrimPrefix(line, "\ufeff")
		}
		size += len(line) + 1
		if line == "" {
			if event.hasData || len(event.fields) > 0 {
				return event, nil
			}
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		switch name {
		case "data":
			if event.hasData {
				event.data = append(event.data, '\n')
			}
			event.hasData = true
			event.data = append(event.data, strings.TrimPrefix(value, " ")...)
		case "", "id", "event", "retry":
			event.fields = append(event.fields, line)
		}
	}
}

// rpcMessage is a JSON-RPC message whose keys are unambiguous. Values keep
// their inspected bytes, so numbers and the order of keys do not change.
type rpcMessage struct {
	fields  []jsonField
	method  string
	tool    string
	refused bool
}

type jsonField struct {
	key   string
	value json.RawMessage
}

func (m *rpcMessage) value(key string) json.RawMessage { return fieldValue(m.fields, key) }

func fieldValue(fields []jsonField, key string) json.RawMessage {
	for _, field := range fields {
		if field.key == key {
			return field.value
		}
	}
	return nil
}

func rpcMessages(raw []byte) ([]*rpcMessage, bool, error) {
	if err := strictJSON(raw); err != nil {
		return nil, false, err
	}
	items := []json.RawMessage{raw}
	batch := bytes.TrimLeft(raw, " \t\r\n")[0] == '['
	if batch {
		items = nil
		if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 || len(items) > 1000 {
			return nil, true, errors.New("invalid batch")
		}
	}
	messages := make([]*rpcMessage, len(items))
	for i, item := range items {
		fields, err := objectFields(item, "jsonrpc", "id", "method", "params", "result", "error")
		if err != nil {
			return nil, batch, err
		}
		messages[i] = &rpcMessage{fields: fields}
	}
	return messages, batch, nil
}

// request checks a message from the App and returns it re-encoded.
func (m *rpcMessage) request(policy *toolPolicy) ([]byte, bool, error) {
	invalid := errors.New("invalid message")
	reply := m.value("result") != nil || m.value("error") != nil
	raw := m.value("method")
	if raw == nil {
		if !reply {
			return nil, false, invalid
		}
		return encodeFields(m.fields), false, nil
	}
	method, ok := jsonText(raw)
	if !ok || reply || method == "" || strings.IndexFunc(method, func(c rune) bool { return c <= 0x20 || c > 0x7e }) >= 0 {
		return nil, false, invalid
	}
	m.method = method
	if method != "tools/call" {
		// "Tools/Call" and the like: a lenient server might still run them.
		if method != "tools/list" && strings.Contains(strings.ToLower(method), "tools/") {
			return nil, false, invalid
		}
		return encodeFields(m.fields), false, nil
	}
	params, err := objectFields(m.value("params"), "name", "arguments")
	if err != nil {
		return nil, false, invalid
	}
	name, ok := jsonText(fieldValue(params, "name"))
	if !ok {
		return nil, false, invalid
	}
	m.tool = name
	m.refused = !policy.allows(name)
	for i := range params {
		if params[i].key == "name" {
			params[i].value = marshalJSON(name)
		}
	}
	for i := range m.fields {
		if m.fields[i].key == "params" {
			m.fields[i].value = encodeFields(params)
		}
	}
	return encodeFields(m.fields), m.refused, nil
}

// response filters a message from the service. The list is recognised by its
// shape: on a resumed stream its request is not known. answered reports a
// result, failed one with isError.
func (m *rpcMessage) response(policy *toolPolicy) (out []byte, answered, failed bool, err error) {
	result := m.value("result")
	if result == nil {
		if m.value("method") == nil && m.value("error") == nil {
			return nil, false, false, errNotInspectable
		}
		return encodeFields(m.fields), false, false, nil
	}
	fields, err := objectFields(result, "tools", "isError")
	if err != nil {
		return nil, false, false, err
	}
	failed = string(fieldValue(fields, "isError")) == "true"
	if raw := fieldValue(fields, "tools"); raw != nil && policy != nil {
		var tools []json.RawMessage
		if json.Unmarshal(raw, &tools) != nil {
			return nil, false, false, errNotInspectable
		}
		kept := [][]byte{}
		for _, tool := range tools {
			parts, err := objectFields(tool, "name")
			if err != nil {
				continue
			}
			if name, ok := jsonText(fieldValue(parts, "name")); ok && policy.allows(name) {
				kept = append(kept, encodeFields(parts))
			}
		}
		for i := range fields {
			if fields[i].key == "tools" {
				fields[i].value = joinMessages(kept, true)
			}
		}
		for i := range m.fields {
			if m.fields[i].key == "result" {
				m.fields[i].value = encodeFields(fields)
			}
		}
	}
	return encodeFields(m.fields), true, failed, nil
}

func jsonText(raw json.RawMessage) (string, bool) {
	var value string
	if raw == nil || bytes.TrimSpace(raw)[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

// strictJSON accepts one complete JSON value without repeated keys: parsers
// disagree about which of two equal keys counts.
func strictJSON(raw []byte) error {
	ambiguous := errors.New("ambiguous JSON")
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return ambiguous
	}
	type level struct {
		keys    map[string]bool // nil in an array
		wantKey bool
	}
	stack := []*level{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return ambiguous
		}
		if len(stack) > 0 && stack[len(stack)-1].wantKey {
			if key, ok := token.(string); ok {
				top := stack[len(stack)-1]
				if top.keys[key] {
					return ambiguous
				}
				top.keys[key], top.wantKey = true, false
				continue
			}
		}
		switch token {
		case json.Delim('{'):
			stack = append(stack, &level{keys: map[string]bool{}, wantKey: true})
		case json.Delim('['):
			stack = append(stack, &level{})
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 128 {
			return ambiguous
		}
		if opened := token == json.Delim('{') || token == json.Delim('['); !opened && len(stack) > 0 {
			top := stack[len(stack)-1]
			top.wantKey = top.keys != nil
		}
	}
}

// objectFields splits an object that passed strictJSON. A key that differs
// from a known one only in case is refused: some decoders treat it as equal.
func objectFields(raw json.RawMessage, known ...string) ([]jsonField, error) {
	invalid := errors.New("not an object")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	fields := []jsonField{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		var value json.RawMessage
		if err != nil || !ok || decoder.Decode(&value) != nil {
			return nil, invalid
		}
		for _, name := range known {
			if key != name && strings.EqualFold(key, name) {
				return nil, errors.New("ambiguous key")
			}
		}
		fields = append(fields, jsonField{key, value})
	}
	return fields, nil
}

// encodeFields writes compact JSON, so it also fits on one event-stream line.
func encodeFields(fields []jsonField) []byte {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, field := range fields {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(marshalJSON(field.key))
		out.WriteByte(':')
		_ = json.Compact(&out, field.value)
	}
	out.WriteByte('}')
	return out.Bytes()
}

func joinMessages(messages [][]byte, batch bool) []byte {
	joined := bytes.Join(messages, []byte(","))
	if !batch {
		return joined
	}
	return append(append([]byte("["), joined...), ']')
}

func marshalJSON(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

func rpcError(id json.RawMessage, code int, text, reason string) []byte {
	if id == nil {
		id = json.RawMessage("null")
	}
	return marshalJSON(struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   any             `json:"error"`
	}{"2.0", id, obj{"code": code, "message": text, "data": obj{"reason": reason}}})
}

func writeRPC(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func rpcReject(w http.ResponseWriter, status, code int, text, reason string) {
	writeRPC(w, status, rpcError(nil, code, text, reason))
}

func proxyFailed(w http.ResponseWriter, _ *http.Request, err error) {
	if errors.Is(err, errNotInspectable) {
		rpcReject(w, http.StatusBadGateway, -32000, "The Connector could not check the server's answer.", "response_not_inspectable")
		return
	}
	rpcReject(w, http.StatusBadGateway, -32000, "The Connector could not reach the service.", "connect_failed")
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// adapterEndpoint calls adapterHandler as if it were a server, so its answers
// go through the same filter.
type adapterEndpoint struct {
	target  platformTarget
	once    sync.Once
	handler http.Handler
}

// serves reports whether the handler still fits. It is kept as long as the
// connection is the same: its limit of parallel calls is per handler.
func (a *adapterEndpoint) serves(t platformTarget) bool {
	identity := func(t platformTarget) platformTarget {
		return platformTarget{Software: t.Software, Host: t.Host, Port: t.Port, Username: t.Username, Password: t.Password,
			AdapterToken: t.AdapterToken, SourceDescriptor: t.SourceDescriptor}
	}
	return reflect.DeepEqual(identity(a.target), identity(t))
}

func (a *adapterEndpoint) roundTrip(r *http.Request) (*http.Response, error) {
	a.once.Do(func() { a.handler = adapterHandler(a.target) })
	in := r.Clone(r.Context())
	in.URL = &url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	in.RequestURI, in.RemoteAddr = in.URL.RequestURI(), "127.0.0.1:0"
	if in.Body == nil {
		in.Body = http.NoBody
	}
	reader, writer := io.Pipe()
	w := &pipeResponse{header: http.Header{}, body: writer, ready: make(chan struct{})}
	go func() {
		defer func() {
			if recover() != nil {
				_ = writer.CloseWithError(io.ErrUnexpectedEOF)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		a.handler.ServeHTTP(w, in)
		w.WriteHeader(http.StatusOK)
		_ = writer.Close()
	}()
	select {
	case <-w.ready:
	case <-r.Context().Done():
		_ = reader.Close()
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: w.status, Status: strconv.Itoa(w.status) + " " + http.StatusText(w.status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.sent, Body: reader, ContentLength: -1, Request: r}, nil
}

type pipeResponse struct {
	header, sent http.Header
	status       int
	body         *io.PipeWriter
	ready        chan struct{}
	once         sync.Once
}

func (w *pipeResponse) Header() http.Header { return w.header }

func (w *pipeResponse) WriteHeader(status int) {
	if status < 200 {
		return
	}
	w.once.Do(func() {
		w.status, w.sent = status, w.header.Clone()
		close(w.ready)
	})
}

func (w *pipeResponse) Write(data []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(data)
}

func (w *pipeResponse) Flush() {}
