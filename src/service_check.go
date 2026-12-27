package main

// The local check of a service: can this machine reach it, is it the software
// the user selected, and does the saved account sign in. It proves nothing
// about remote access.
import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	checkLimit       = 10 * time.Second
	checkDialTimeout = 4 * time.Second
	checkParallel    = 4
)

type checkStep struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	Code       string `json:"code"`
	Detail     string `json:"detail"`
	DurationMS int64  `json:"durationMs"`
}

// checkResult is never changed once it is on the board.
type checkResult struct {
	State      string      `json:"state"`
	At         time.Time   `json:"at"`
	DurationMS int64       `json:"durationMs"`
	Steps      []checkStep `json:"steps"`

	hostKey string
	tools   []mcpToolInfo
}

// checkFailure is a code for the UI plus a short technical detail. Raw errors
// never leave this file: they may quote what a server sent.
type checkFailure struct{ code, detail string }

func (e *checkFailure) Error() string { return e.code }

type checkEntry struct {
	fingerprint string
	result      *checkResult
	due         time.Time
	// The last real sign-in. It outlives an outage of the service, so that a
	// rejected account is not tried again when the service comes back.
	auth   *checkStep
	authAt time.Time
}

type checkRun struct {
	done        chan struct{}
	fingerprint string
	signsIn     bool
	result      *checkResult
	err         error
}

// checkBoard keeps the last local check of every service in memory. Its lock
// may be taken while holding connectorPlatform.mu, never the other way round.
type checkBoard struct {
	mu      sync.Mutex
	entries map[string]*checkEntry
	running map[string]*checkRun

	tick, settle, interval, authInterval time.Duration

	openFiles    func(context.Context, platformTarget) (fileSession, error)
	adapterCheck func(context.Context, platformTarget) error
}

func newCheckBoard() *checkBoard {
	return &checkBoard{entries: map[string]*checkEntry{}, running: map[string]*checkRun{},
		// Sign-ins leave traces in the server's activity log: repeat them less
		// often than the connection test.
		tick: 2 * time.Second, settle: time.Second, interval: 5 * time.Minute, authInterval: 30 * time.Minute,
		openFiles: openFiles, adapterCheck: adapterCheck}
}

// view returns the last finished check, or nil.
func (b *checkBoard) view(id string) any {
	b.mu.Lock()
	defer b.mu.Unlock()
	if entry := b.entries[id]; entry != nil && entry.result != nil {
		return entry.result
	}
	return nil
}

func (b *checkBoard) forget(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entries, id)
}

// checkFingerprint identifies everything a check depends on.
func (t platformTarget) checkFingerprint() string {
	return platformHash([]any{t.Type, t.Host, t.Port, t.Username, t.Domain, t.Password, t.SourceDescriptor, t.Software, t.HostKey})
}

// endpoint returns how to talk to a web service: scheme, path prefix, TLS name.
func (t platformTarget) endpoint() (scheme, path, serverName string) {
	if t.Type == "smb" || t.Type == "sftp" || t.Type == "other_tcp" {
		return t.Type, "", ""
	}
	application, _ := t.SourceDescriptor["application"].(map[string]any)
	scheme = "http"
	if value := stringValue(application["scheme"]); value != "" {
		scheme = value
	}
	return scheme, strings.TrimRight(stringValue(application["basePath"]), "/"), stringValue(application["tlsServerName"])
}

/* ---- One check ---- */

// check runs both steps. A non-nil previous is an earlier sign-in to report
// instead of a new one. signIn false means the password is not available.
func (b *checkBoard) check(ctx context.Context, t platformTarget, previous *checkStep, signIn bool) *checkResult {
	ctx, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	started := time.Now()
	result := &checkResult{State: "passed"}
	reach := checkStep{ID: "reach", State: "passed"}
	detail, err := reachService(ctx, t)
	reach.finish(detail, err, started)
	auth := checkStep{ID: "auth", State: "skipped"}
	switch {
	case err != nil:
		auth.Code = "not_reached"
	case !signIn:
		auth.State, auth.Code = "failed", "password_missing"
	// An MCP server without a token still has to prove that it is one.
	case !t.hasAccount() && (t.Type != "mcp" || t.adapter()):
		auth.Code = "no_account"
		if t.adapter() {
			auth.State, auth.Code = "failed", "password_missing"
		}
	case previous != nil:
		auth = *previous
	default:
		begin := time.Now()
		auth.State = "passed"
		detail, err := b.signIn(ctx, t, result)
		auth.finish(detail, err, begin)
		if auth.Code == "auth_failed" && t.Password == "" {
			auth.Code = "password_missing"
		}
		var key *hostKeyError
		if errors.As(err, &key) {
			result.hostKey, auth.Detail = key.Fingerprint, key.Fingerprint
		}
	}
	result.Steps = []checkStep{reach, auth}
	if reach.State == "failed" || auth.State == "failed" {
		result.State = "failed"
	}
	result.At, result.DurationMS = time.Now(), time.Since(started).Milliseconds()
	return result
}

func (s *checkStep) finish(detail string, err error, started time.Time) {
	s.Detail, s.DurationMS = detail, time.Since(started).Milliseconds()
	if err != nil {
		failure := classifyCheck(err)
		s.State, s.Code, s.Detail = "failed", failure.code, failure.detail
	}
}

var checkCodes = map[string]bool{"connect_failed": true, "timeout": true, "auth_failed": true, "access_denied": true, "not_found": true,
	"tls_failed": true, "protocol_error": true, "wrong_service": true, "service_unavailable": true, "host_key_unknown": true,
	"host_key_changed": true, "unsupported_service": true, "password_missing": true}

func classifyCheck(err error) *checkFailure {
	var failure *checkFailure
	if errors.As(err, &failure) {
		return failure
	}
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		if checkCodes[cause.Error()] {
			return &checkFailure{code: cause.Error()}
		}
	}
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
		return &checkFailure{code: "timeout"}
	}
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var authority x509.UnknownAuthorityError
	var name x509.HostnameError
	if errors.As(err, &certificate) || errors.As(err, &record) || errors.As(err, &alert) || errors.As(err, &authority) || errors.As(err, &name) {
		return &checkFailure{code: "tls_failed"}
	}
	var operation *net.OpError
	if errors.As(err, &operation) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &checkFailure{code: "connect_failed"}
	}
	return &checkFailure{code: "protocol_error"}
}

func checkTLS(serverName, host string) *tls.Config {
	if serverName == "" {
		serverName = host
	}
	return &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
}

// reachService connects, and identifies media servers without signing in.
func reachService(ctx context.Context, t platformTarget) (string, error) {
	scheme, _, serverName := t.endpoint()
	dialer := net.Dialer{Timeout: checkDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(t.Host, strconv.Itoa(t.Port)))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if scheme == "https" {
		handshake, cancel := context.WithTimeout(ctx, checkDialTimeout)
		defer cancel()
		if err := tls.Client(conn, checkTLS(serverName, t.Host)).HandshakeContext(handshake); err != nil {
			if handshake.Err() != nil {
				return "", &checkFailure{code: "timeout"}
			}
			return "", &checkFailure{code: "tls_failed"}
		}
	}
	conn.Close()
	switch t.Type {
	case "jellyfin", "emby":
		return identifyEmby(ctx, t)
	case "plex":
		return identifyPlex(ctx, t)
	}
	return "", nil
}

func (b *checkBoard) signIn(ctx context.Context, t platformTarget, result *checkResult) (string, error) {
	switch {
	case t.adapter():
		_, err := bounded(ctx, func() (string, error) { return "", b.adapterCheck(ctx, t) })
		if err == nil {
			result.tools = adapterTools(t)
		}
		return "", err
	case t.Type == "mcp":
		detail, tools, err := checkMCP(ctx, t)
		result.tools = tools
		return detail, err
	case t.Type == "jellyfin" || t.Type == "emby":
		return "", signInEmby(ctx, t)
	case t.Type == "plex":
		_, err := checkHTTP(ctx, t, "GET", "/library/sections", http.Header{"X-Plex-Token": {t.Password}}, nil)
		return "", err
	case fileService(t.Type):
		return bounded(ctx, func() (string, error) { return "", b.checkFiles(ctx, t) })
	}
	return "", errors.New("unsupported_service")
}

// bounded keeps the time limit even if a protocol library ignores ctx.
func bounded(ctx context.Context, run func() (string, error)) (string, error) {
	type reply struct {
		detail string
		err    error
	}
	done := make(chan reply, 1)
	go func() {
		detail, err := run()
		done <- reply{detail, err}
	}()
	select {
	case r := <-done:
		return r.detail, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (b *checkBoard) checkFiles(ctx context.Context, t platformTarget) error {
	session, err := b.openFiles(ctx, t)
	if err != nil {
		return err
	}
	defer session.Close()
	_, err = session.List(ctx, "/")
	// SMB and SFTP have signed in by now. Many accounts may not list the
	// shares or the root folder, but can use the folders they were given.
	if err != nil && t.Type != "webdav" && classifyCheck(err).code == "access_denied" {
		return nil
	}
	return err
}

/* ---- Web services ---- */

func checkClient(t platformTarget) *http.Client {
	_, _, serverName := t.endpoint()
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: checkTLS(serverName, t.Host)},
		// Credentials go only to the configured address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (t platformTarget) baseURL() string {
	scheme, _, _ := t.endpoint()
	return scheme + "://" + net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
}

func statusFailure(status int) error {
	code := "protocol_error"
	switch status {
	case 401:
		code = "auth_failed"
	case 403:
		code = "access_denied"
	case 404:
		code = "not_found"
	case 502, 503, 504:
		code = "service_unavailable"
	}
	return &checkFailure{code, "HTTP " + strconv.Itoa(status)}
}

// checkHTTP requests a path below the service's base path.
func checkHTTP(ctx context.Context, t platformTarget, method, path string, header http.Header, body []byte) ([]byte, error) {
	_, prefix, _ := t.endpoint()
	req, err := http.NewRequestWithContext(ctx, method, t.baseURL()+prefix+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("protocol_error")
	}
	req.Header.Set("Accept", "application/json")
	for name, values := range header {
		req.Header[name] = values
	}
	resp, err := checkClient(t).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, statusFailure(resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
}

// identity requests an endpoint that needs no account. Any answer but the
// expected one means that something else is listening there.
func identity(ctx context.Context, t platformTarget, path string) ([]byte, error) {
	raw, err := checkHTTP(ctx, t, "GET", path, nil, nil)
	var failure *checkFailure
	if errors.As(err, &failure) && failure.code != "service_unavailable" {
		return nil, &checkFailure{"wrong_service", failure.detail}
	}
	return raw, err
}

func identifyEmby(ctx context.Context, t platformTarget) (string, error) {
	raw, err := identity(ctx, t, "/System/Info/Public")
	if err != nil {
		return "", err
	}
	var info struct{ Version, Id, ProductName string }
	if json.Unmarshal(raw, &info) != nil || info.Id == "" || info.Version == "" {
		return "", &checkFailure{code: "wrong_service"}
	}
	kind, name := "emby", "Emby"
	if strings.Contains(strings.ToLower(info.ProductName), "jellyfin") {
		kind, name = "jellyfin", "Jellyfin"
	}
	detail := name + " " + cleanLine(info.Version)
	if kind != t.Type {
		return "", &checkFailure{"wrong_service", detail}
	}
	return detail, nil
}

func identifyPlex(ctx context.Context, t platformTarget) (string, error) {
	raw, err := identity(ctx, t, "/identity")
	if err != nil {
		return "", err
	}
	if !bytes.Contains(raw, []byte("machineIdentifier")) {
		return "", &checkFailure{code: "wrong_service"}
	}
	var info struct {
		MediaContainer struct {
			Version string `json:"version"`
		}
	}
	_ = json.Unmarshal(raw, &info) // older servers answer in XML
	return strings.TrimSpace("Plex " + cleanLine(info.MediaContainer.Version)), nil
}

// signInEmby signs in as the App does and ends that session again.
func signInEmby(ctx context.Context, t platformTarget) error {
	// A constant device: the server lists one, not one per check.
	client := `MediaBrowser Client="OpenPlayX Connector", Device="Connector", DeviceId="openplayx-connector-check", Version="1"`
	header := func(value string) http.Header {
		return http.Header{"Content-Type": {"application/json"}, "Authorization": {value}, "X-Emby-Authorization": {value}}
	}
	body, _ := json.Marshal(obj{"Username": t.Username, "Pw": t.Password})
	raw, err := checkHTTP(ctx, t, "POST", "/Users/AuthenticateByName", header(client), body)
	if err != nil {
		return err
	}
	var session struct{ AccessToken string }
	if json.Unmarshal(raw, &session) != nil || session.AccessToken == "" || strings.ContainsAny(session.AccessToken, "\"\r\n") {
		return errors.New("protocol_error")
	}
	// Sign out even when the time for the check is used up.
	ending, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	signedIn := header(client + `, Token="` + session.AccessToken + `"`)
	signedIn.Set("X-Emby-Token", session.AccessToken)
	_, _ = checkHTTP(ending, t, "POST", "/Sessions/Logout", signedIn, nil)
	return nil
}

/* ---- MCP ---- */

// checkMCP initializes a session and lists the tools.
func checkMCP(ctx context.Context, t platformTarget) (string, []mcpToolInfo, error) {
	paths := mcpProbePaths
	if _, path, _ := t.endpoint(); path != "" {
		paths = []string{path}
	}
	client := checkClient(t)
	var failed error
	for _, path := range paths {
		session, protocol := "", ""
		send := func(method, body string, id int64) (obj, error) {
			req, err := http.NewRequestWithContext(ctx, method, t.baseURL()+path, strings.NewReader(body))
			if err != nil {
				return nil, errors.New("protocol_error")
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			for name, value := range map[string]string{"Mcp-Session-Id": session, "MCP-Protocol-Version": protocol} {
				if value != "" {
					req.Header.Set(name, value)
				}
			}
			if t.Password != "" {
				req.Header.Set("Authorization", "Bearer "+t.Password)
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode > 299 {
				return nil, statusFailure(resp.StatusCode)
			}
			if id == 0 {
				return nil, nil
			}
			if value := resp.Header.Get("Mcp-Session-Id"); value != "" {
				session = value
			}
			return mcpReply(resp, id)
		}
		hello, err := send("POST", mcpInitialize, 1)
		if err == nil && stringValue(hello["protocolVersion"]) == "" {
			err = errors.New("protocol_error")
		}
		if err != nil {
			failure := classifyCheck(err)
			if failure.code == "not_found" || failure.code == "protocol_error" {
				// Not an MCP endpoint; the server may use the other usual path.
				failed = &checkFailure{"wrong_service", failure.detail}
				continue
			}
			return "", nil, err
		}
		protocol = stringValue(hello["protocolVersion"])
		tools, err := listCheckedTools(send)
		if session != "" {
			_, _ = send("DELETE", "", 0)
		}
		if err != nil {
			return "", nil, err
		}
		server, _ := hello["serverInfo"].(map[string]any)
		return cleanLine(stringValue(server["name"]) + " " + stringValue(server["version"])), tools, nil
	}
	return "", nil, failed
}

func listCheckedTools(send func(method, body string, id int64) (obj, error)) ([]mcpToolInfo, error) {
	if _, err := send("POST", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 0); err != nil {
		return nil, err
	}
	tools, cursor := []mcpToolInfo{}, ""
	for page := int64(2); page < 12; page++ {
		params := obj{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		body, _ := json.Marshal(obj{"jsonrpc": "2.0", "id": page, "method": "tools/list", "params": params})
		listed, err := send("POST", string(body), page)
		if err != nil {
			return nil, err
		}
		items, ok := listed["tools"].([]any)
		if !ok {
			return nil, errors.New("protocol_error")
		}
		for _, item := range items {
			tool, _ := item.(map[string]any)
			name := stringValue(tool["name"])
			if name == "" {
				continue
			}
			hints, _ := tool["annotations"].(map[string]any)
			readOnly, _ := hints["readOnlyHint"].(bool)
			destructive, _ := hints["destructiveHint"].(bool)
			tools = append(tools, mcpToolInfo{Name: name, Description: stringValue(tool["description"]), ReadOnly: readOnly, Destructive: destructive})
		}
		if cursor = stringValue(listed["nextCursor"]); cursor == "" {
			break
		}
	}
	return tools, nil
}

// mcpReply reads the answer to one request. In an event stream it may follow
// other messages, and the stream may stay open after it.
func mcpReply(resp *http.Response, id int64) (obj, error) {
	parse := func(raw []byte) (obj, error, bool) {
		var reply struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  obj             `json:"result"`
		}
		if json.Unmarshal(raw, &reply) != nil || reply.JSONRPC != "2.0" || string(reply.ID) != strconv.FormatInt(id, 10) {
			return nil, nil, false
		}
		if reply.Result == nil {
			return nil, errors.New("protocol_error"), true
		}
		return reply.Result, nil, true
	}
	body := io.LimitReader(resp.Body, 4*1024*1024)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		if result, err, ok := parse(raw); ok {
			return result, err
		}
		return nil, errors.New("protocol_error")
	}
	reader, data := bufio.NewReader(body), []byte{}
	for {
		line, err := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(append(data, strings.TrimPrefix(value, " ")...), '\n')
		}
		if line == "" || err != nil {
			if result, failure, ok := parse(data); ok {
				return result, failure
			}
			data = data[:0]
		}
		if err == io.EOF {
			return nil, errors.New("protocol_error")
		} else if err != nil {
			return nil, err
		}
	}
}

/* ---- Saved services ---- */

// signInDue decides whether an automatic check signs in. A rejected account
// is never tried again by itself: repeated attempts can lock it.
func (b *checkBoard) signInDue(entry *checkEntry) bool {
	if entry.auth == nil {
		return true
	}
	if entry.auth.State == "passed" || entry.auth.Code == "timeout" {
		return time.Since(entry.authAt) >= b.authInterval
	}
	switch entry.auth.Code {
	case "connect_failed", "tls_failed", "service_unavailable", "wrong_service":
		return true
	}
	return false
}

// checkSaved checks one service. A manual request always signs in; it joins a
// check that is already running and does so too.
func (p *connectorPlatform) checkSaved(ctx context.Context, id string, manual bool) (*checkResult, error) {
	b := p.checks
	for {
		target, ok := p.target(id)
		if !ok {
			return nil, errors.New("service_not_found")
		}
		fingerprint := target.checkFingerprint()
		b.mu.Lock()
		if other := b.running[id]; other != nil {
			b.mu.Unlock()
			if !manual {
				return nil, nil
			}
			select {
			case <-other.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if other.signsIn && other.fingerprint == fingerprint && other.err == nil {
				return other.result, nil
			}
			continue
		}
		var previous *checkStep
		if entry := b.entries[id]; entry != nil && entry.fingerprint == fingerprint && !manual && !b.signInDue(entry) {
			previous = entry.auth
		}
		run := &checkRun{done: make(chan struct{}), fingerprint: fingerprint, signsIn: previous == nil}
		b.running[id] = run
		b.mu.Unlock()

		result := b.check(ctx, target, previous, true)
		run.result, run.err = result, p.publishCheck(ctx, id, fingerprint, result, previous == nil)
		b.mu.Lock()
		delete(b.running, id)
		b.mu.Unlock()
		close(run.done)
		return result, run.err
	}
}

// publishCheck puts a result on the board, unless it is about an address or
// account the service no longer has.
func (p *connectorPlatform) publishCheck(ctx context.Context, id, fingerprint string, result *checkResult, signedIn bool) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return errors.New("check_cancelled")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range p.state.Targets {
		if t.ID != id || t.Deleted {
			continue
		}
		if t.checkFingerprint() != fingerprint {
			return errors.New("service_changed")
		}
		b := p.checks
		b.mu.Lock()
		defer b.mu.Unlock()
		entry := b.entries[id]
		if entry == nil || entry.fingerprint != fingerprint {
			entry = &checkEntry{fingerprint: fingerprint}
			b.entries[id] = entry
		}
		entry.result, entry.due = result, time.Now().Add(b.nextInterval())
		if auth := result.Steps[1]; signedIn && auth.State != "skipped" {
			entry.auth, entry.authAt = &auth, time.Now()
		}
		return nil
	}
	return errors.New("service_not_found")
}

func (b *checkBoard) nextInterval() time.Duration {
	return b.interval + rand.N(b.interval/5+1) - b.interval/10
}

// plan returns the services to check now. It notices new and changed ones by
// their fingerprint, so nothing else has to announce them.
func (b *checkBoard) plan(targets []platformTarget, spread time.Duration) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	now, due, known := time.Now(), []string{}, map[string]bool{}
	for _, t := range targets {
		if t.Deleted {
			continue
		}
		known[t.ID] = true
		fingerprint := t.checkFingerprint()
		entry := b.entries[t.ID]
		if entry == nil || entry.fingerprint != fingerprint {
			// The form is saved in several parts: wait until it is complete.
			entry = &checkEntry{fingerprint: fingerprint, due: now.Add(b.settle + rand.N(spread+1))}
			b.entries[t.ID] = entry
		}
		if !t.Disabled && b.running[t.ID] == nil && !now.Before(entry.due) {
			entry.due = now.Add(b.nextInterval())
			due = append(due, t.ID)
		}
	}
	for id := range b.entries {
		if !known[id] {
			delete(b.entries, id)
		}
	}
	return due
}

// watchChecks checks the enabled services now and then.
func (p *connectorPlatform) watchChecks(ctx context.Context) {
	slots := make(chan struct{}, checkParallel)
	ticker := time.NewTicker(p.checks.tick)
	defer ticker.Stop()
	spread := 3 * p.checks.settle
	for {
		// A sync holds the lock while it talks to the platform. Look again at
		// the next tick rather than wait for it.
		if p.mu.TryLock() {
			due := p.checks.plan(p.state.Targets, spread)
			p.mu.Unlock()
			spread = 0
			for _, id := range due {
				go func() {
					select {
					case slots <- struct{}{}:
						defer func() { <-slots }()
						_, _ = p.checkSaved(ctx, id, false)
					case <-ctx.Done():
					}
				}()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

/* ---- Routes ---- */

// draftTarget builds the service a form describes. The second result is false
// when its account needs a password that has to be entered again.
func (p *connectorPlatform) draftTarget(data obj) (platformTarget, bool, error) {
	none := platformTarget{}
	number, ok := intValue(data["port"])
	if !ok {
		return none, false, errors.New("invalid_port")
	}
	account, err := accountFromRequest(data)
	if err != nil {
		return none, false, err
	}
	t := platformTarget{Type: stringValue(data["type"]), Host: strings.TrimSpace(stringValue(data["host"])), Port: int(number), Software: cleanSoftware(stringValue(data["software"]))}
	if err := validPlatformTarget("draft", t.Type, t.Host, t.Port); err != nil {
		return none, false, err
	}
	if t.SourceDescriptor, err = validateSourceDescriptor(descriptorFromRequest(data), t.Type); err != nil {
		return none, false, err
	}
	if fingerprint, ok := data["hostKey"].(string); ok && t.Type == "sftp" && len(fingerprint) <= 128 {
		t.HostKey = fingerprint
	}
	if account.Password != nil && *account.Password == "" {
		account.Password = nil
	}
	available := true
	if id := stringValue(data["id"]); id != "" {
		saved, ok := p.target(id)
		if !ok {
			return none, false, errors.New("service_not_found")
		}
		if _, sent := data["sourceDescriptor"]; !sent && saved.Type == t.Type {
			t.SourceDescriptor = cloneDescriptor(saved.SourceDescriptor)
		}
		if sameEndpoint(saved, t) {
			t.Password = saved.Password
			if _, sent := data["hostKey"]; !sent {
				t.HostKey = saved.HostKey
			}
		} else if account.Password == nil && saved.Password != "" && (account.Username != "" || tokenOnly(t.Type)) && t.Type != "other_tcp" {
			// Never send a saved password to an address it was not saved for.
			available = false
		}
	}
	account.apply(&t)
	return t, available, nil
}

func sameEndpoint(a, b platformTarget) bool {
	schemeA, _, nameA := a.endpoint()
	schemeB, _, nameB := b.endpoint()
	return a.Type == b.Type && a.Host == b.Host && a.Port == b.Port && schemeA == schemeB && nameA == nameB
}

func checkReply(result *checkResult) obj {
	reply := obj{"check": result}
	if result.hostKey != "" {
		reply["hostKey"] = result.hostKey
	}
	return reply
}

func init() {
	// Both keep going when the page is closed: the request context also ends
	// with the read timeout of the manager, which is as short as a check.
	platformQuery("POST /api/platform/check", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		result, err := p.checkSaved(context.WithoutCancel(r.Context()), stringValue(data["id"]), true)
		if err != nil {
			return nil, err
		}
		return checkReply(result), nil
	})
	platformQuery("POST /api/platform/check/draft", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		target, available, err := p.draftTarget(data)
		if err != nil {
			return nil, err
		}
		result := p.checks.check(context.WithoutCancel(r.Context()), target, nil, available)
		reply := checkReply(result)
		if result.tools != nil {
			tools := []obj{}
			for _, tool := range result.tools {
				tools = append(tools, obj{"name": tool.Name, "description": tool.Description, "readOnly": tool.ReadOnly, "destructive": tool.Destructive})
			}
			reply["tools"] = tools
		}
		return reply, nil
	})
}
