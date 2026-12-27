package main

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>
<D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getlastmodified/></D:prop></D:propfind>`

type webdavFiles struct {
	client   *http.Client
	origin   url.URL
	username string
	password string
	mu       sync.Mutex
	// How to sign in: "" until the server asks, then "basic" or "digest".
	scheme string
	digest digestChallenge
	count  int
}

func openWebDAV(ctx context.Context, t platformTarget) (fileSession, error) {
	application, _ := t.SourceDescriptor["application"].(map[string]any)
	scheme := "http"
	if stringValue(application["scheme"]) == "https" {
		scheme = "https"
	}
	server := stringValue(application["tlsServerName"])
	if server == "" {
		server = t.Host
	}
	transport := &http.Transport{
		MaxResponseHeaderBytes: 64 << 10,
		MaxConnsPerHost:        2,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialFiles(ctx, t)
		},
		// Dialed here to tell a TLS problem from any other.
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := dialFiles(ctx, t)
			if err != nil {
				return nil, err
			}
			secure := tls.Client(conn, &tls.Config{ServerName: server, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
			if err := secure.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, fileFault(ctx, err, "tls_failed")
			}
			return secure, nil
		},
	}
	base := stringValue(application["basePath"])
	decoded, err := url.PathUnescape(base)
	if err != nil {
		decoded = base
	}
	f := &webdavFiles{
		client:   &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		origin:   url.URL{Scheme: scheme, Host: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), Path: strings.TrimRight(decoded, "/"), RawPath: strings.TrimRight(base, "/")},
		username: t.Username, password: t.Password,
	}
	_, err = f.properties(ctx, "/", "0", true)
	if f.account() && f.scheme == "" && ctx.Err() == nil && (err == nil || err == fileError("access_denied") || err == fileError("not_found")) {
		// The server also serves visitors and did not ask. Sign in anyway, or a
		// wrong password would go unnoticed.
		f.scheme = "basic"
		_, err = f.properties(ctx, "/", "0", true)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (f *webdavFiles) account() bool { return f.username != "" || f.password != "" }

func (f *webdavFiles) Close() error {
	f.client.CloseIdleConnections()
	return nil
}

func (f *webdavFiles) List(ctx context.Context, value string) ([]fileEntry, error) {
	folder, err := cleanFilePath(value)
	if err != nil {
		return nil, err
	}
	found, err := f.properties(ctx, folder, "1", true)
	if err != nil {
		return nil, err
	}
	entries, err := found.children()
	if err != nil {
		return nil, err
	}
	return finishList(entries), nil
}

func (f *webdavFiles) Stat(ctx context.Context, value string) (fileEntry, error) {
	name, err := cleanFilePath(value)
	if err != nil {
		return fileEntry{}, err
	}
	found, err := f.properties(ctx, name, "0", name == "/")
	if err != nil {
		return fileEntry{}, err
	}
	item, ok := found.self()
	if !ok {
		return fileEntry{}, fileError("protocol_error")
	}
	if item.status == http.StatusNotFound || item.status == http.StatusGone {
		return fileEntry{}, fileError("not_found")
	}
	if !item.entry.Dir && item.entry.Bytes < 0 {
		// The size is optional in WebDAV, but callers compare it.
		response, err := f.send(ctx, http.MethodHead, found.address, "")
		if err != nil {
			return fileEntry{}, err
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || response.ContentLength < 0 {
			return fileEntry{}, fileError("protocol_error")
		}
		item.entry.Bytes = response.ContentLength
	}
	item.entry.Name = path.Base(name)
	return tidyEntry(item.entry), nil
}

// address escapes a clean path below the base path.
func (f *webdavFiles) address(name string, folder bool) *url.URL {
	result := f.origin
	escaped := ""
	if name != "/" {
		for _, part := range strings.Split(name[1:], "/") {
			escaped += "/" + url.PathEscape(part)
		}
		result.Path += name
	}
	result.RawPath += escaped
	if folder {
		result.Path += "/"
		result.RawPath += "/"
	}
	return &result
}

// properties asks for one item (depth 0) or a folder with its items (depth 1).
func (f *webdavFiles) properties(ctx context.Context, name, depth string, folder bool) (*multistatus, error) {
	address := f.address(name, folder)
	for range 4 {
		response, err := f.send(ctx, "PROPFIND", address, depth)
		if err != nil {
			return nil, err
		}
		next, result, err := f.read(ctx, response, address)
		_ = response.Body.Close()
		if err != nil {
			return nil, fileFault(ctx, err, "protocol_error")
		}
		if next == nil {
			return result, nil
		}
		address = next
	}
	return nil, fileError("protocol_error")
}

func (f *webdavFiles) read(ctx context.Context, response *http.Response, address *url.URL) (*url.URL, *multistatus, error) {
	switch response.StatusCode {
	case http.StatusMultiStatus:
		result, err := parseMultistatus(io.LimitReader(response.Body, fileByteLimit))
		if err != nil {
			return nil, nil, err
		}
		result.address = address
		return nil, result, nil
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		next, err := response.Location()
		if err != nil {
			return nil, nil, err
		}
		if next.Path == address.Path+"/" {
			// Only the slash of a folder is missing. Servers behind a proxy get
			// their own address wrong here, so keep ours.
			folder := *address
			folder.Path += "/"
			if folder.RawPath != "" {
				folder.RawPath += "/"
			}
			return &folder, nil, nil
		}
		// The account belongs to this server only.
		if next.Scheme != address.Scheme || !strings.EqualFold(next.Hostname(), address.Hostname()) || urlPort(next) != urlPort(address) {
			return nil, nil, fileError("protocol_error")
		}
		next.User, next.Fragment, next.RawFragment = nil, "", ""
		return next, nil, nil
	case http.StatusUnauthorized:
		return nil, nil, fileError("auth_failed")
	case http.StatusForbidden:
		return nil, nil, fileError("access_denied")
	case http.StatusNotFound, http.StatusGone:
		return nil, nil, fileError("not_found")
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return nil, nil, fileError("timeout")
	}
	return nil, nil, fileError("protocol_error")
}

func urlPort(address *url.URL) string {
	if port := address.Port(); port != "" {
		return port
	}
	if address.Scheme == "https" {
		return "443"
	}
	return "80"
}

// send makes a request and signs in when the server asks for it.
func (f *webdavFiles) send(ctx context.Context, method string, address *url.URL, depth string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		var body io.Reader
		if method == "PROPFIND" {
			body = strings.NewReader(propfindBody)
		}
		request, err := http.NewRequestWithContext(ctx, method, address.String(), body)
		if err != nil {
			return nil, fileError("protocol_error")
		}
		// Also keeps the length of a HEAD reply that of the file itself.
		request.Header.Set("Accept-Encoding", "identity")
		request.Header.Set("User-Agent", "OpenPlayX-Connector/"+version)
		// Not sent: lets the transport try again when the server has closed the
		// idle connection, as it does by itself for GET.
		request.Header["Idempotency-Key"] = []string{}
		if depth != "" {
			request.Header.Set("Depth", depth)
			request.Header.Set("Content-Type", "application/xml; charset=utf-8")
		}
		f.authorize(request)
		response, err := f.client.Do(request)
		if err != nil {
			var op *net.OpError
			if errors.As(err, &op) {
				return nil, fileFault(ctx, err, "connect_failed")
			}
			return nil, fileFault(ctx, err, "protocol_error")
		}
		if response.StatusCode != http.StatusUnauthorized || attempt > 0 || !f.account() || !f.challenged(response.Header.Values("WWW-Authenticate")) {
			return response, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		_ = response.Body.Close()
	}
}

// challenged picks how to sign in and reports whether a new try makes sense.
func (f *webdavFiles) challenged(headers []string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	basic, digest := parseChallenges(headers)
	if digest.nonce != "" {
		// Digest again after digest: the nonce may simply be too old.
		f.scheme, f.digest, f.count = "digest", digest, 0
		return true
	}
	if !basic || f.scheme == "basic" {
		return false
	}
	f.scheme = "basic"
	return true
}

func (f *webdavFiles) authorize(request *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.scheme {
	case "basic":
		request.SetBasicAuth(f.username, f.password)
	case "digest":
		f.count++
		nonce := make([]byte, 12)
		_, _ = rand.Read(nonce)
		request.Header.Set("Authorization", f.digest.answer(f.username, f.password, request.Method, request.URL.RequestURI(), hex.EncodeToString(nonce), f.count))
	}
}

// digestChallenge is RFC 7616 without auth-int and user name hashing.
type digestChallenge struct {
	realm, nonce, opaque, algorithm string
	qop                             bool
}

func (c digestChallenge) hash() func() hash.Hash {
	switch strings.ToUpper(strings.TrimSuffix(strings.ToLower(c.algorithm), "-sess")) {
	case "", "MD5":
		return md5.New
	case "SHA-256":
		return sha256.New
	}
	return nil
}

func (c digestChallenge) answer(username, password, method, uri, client string, count int) string {
	sum := func(parts ...string) string {
		h := c.hash()()
		_, _ = io.WriteString(h, strings.Join(parts, ":"))
		return hex.EncodeToString(h.Sum(nil))
	}
	secret := sum(username, c.realm, password)
	if strings.HasSuffix(strings.ToLower(c.algorithm), "-sess") {
		secret = sum(secret, c.nonce, client)
	}
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	result := fmt.Sprintf(`Digest username="%s", realm="%s", nonce="%s", uri="%s"`, quote.Replace(username), quote.Replace(c.realm), quote.Replace(c.nonce), uri)
	number := fmt.Sprintf("%08x", count)
	if c.qop {
		result += fmt.Sprintf(`, qop=auth, nc=%s, cnonce="%s", response="%s"`, number, client, sum(secret, c.nonce, number, client, "auth", sum(method, uri)))
	} else {
		result += fmt.Sprintf(`, cnonce="%s", response="%s"`, client, sum(secret, c.nonce, sum(method, uri)))
	}
	if c.algorithm != "" {
		result += ", algorithm=" + c.algorithm
	}
	if c.opaque != "" {
		result += fmt.Sprintf(`, opaque="%s"`, quote.Replace(c.opaque))
	}
	return result
}

// parseChallenges reads WWW-Authenticate headers, which may hold several
// schemes each: Basic realm="a", Digest realm="b", nonce="c".
func parseChallenges(headers []string) (basic bool, best digestChallenge) {
	var current *digestChallenge
	finish := func() {
		// SHA-256 is preferred over MD5 when both are offered.
		if current != nil && current.nonce != "" && current.hash() != nil && (best.nonce == "" || strings.HasPrefix(strings.ToUpper(current.algorithm), "SHA")) {
			best = *current
		}
		current = nil
	}
	for _, header := range headers {
		rest := header
		for {
			rest = strings.TrimLeft(rest, " \t,")
			end := strings.IndexAny(rest, " \t,=")
			if rest == "" {
				break
			}
			if end < 0 {
				end = len(rest)
			}
			word := strings.ToLower(rest[:end])
			rest = strings.TrimLeft(rest[end:], " \t")
			if !strings.HasPrefix(rest, "=") {
				finish()
				basic = basic || word == "basic"
				if word == "digest" {
					current = &digestChallenge{}
				}
				continue
			}
			value := ""
			value, rest = challengeValue(strings.TrimLeft(rest[1:], " \t"))
			if current == nil {
				continue
			}
			switch word {
			case "realm":
				current.realm = value
			case "nonce":
				current.nonce = value
			case "opaque":
				current.opaque = value
			case "algorithm":
				current.algorithm = value
			case "qop":
				for _, option := range strings.Split(value, ",") {
					current.qop = current.qop || strings.EqualFold(strings.TrimSpace(option), "auth")
				}
			}
		}
		finish()
	}
	return basic, best
}

func challengeValue(text string) (string, string) {
	if !strings.HasPrefix(text, `"`) {
		end := strings.IndexAny(text, ", \t")
		if end < 0 {
			end = len(text)
		}
		return text[:end], text[end:]
	}
	value := strings.Builder{}
	for i := 1; i < len(text); i++ {
		switch {
		case text[i] == '"':
			return value.String(), text[i+1:]
		case text[i] == '\\' && i+1 < len(text):
			i++
		}
		value.WriteByte(text[i])
	}
	return value.String(), ""
}

// multistatus is the reply to PROPFIND.
type multistatus struct {
	address *url.URL
	items   []webdavItem
}

type webdavItem struct {
	path   []string
	status int
	// Bytes is -1 when the server did not tell the size.
	entry fileEntry
}

type webdavResponse struct {
	Href     string `xml:"DAV: href"`
	Status   string `xml:"DAV: status"`
	Propstat []struct {
		Status string `xml:"DAV: status"`
		Prop   struct {
			Type *struct {
				Collection *struct{} `xml:"DAV: collection"`
			} `xml:"DAV: resourcetype"`
			Length   string `xml:"DAV: getcontentlength"`
			Modified string `xml:"DAV: getlastmodified"`
		} `xml:"DAV: prop"`
	} `xml:"DAV: propstat"`
}

func parseMultistatus(reader io.Reader) (*multistatus, error) {
	decoder := xml.NewDecoder(reader)
	result := &multistatus{}
	root := false
	for {
		token, err := decoder.Token()
		if err == io.EOF && root {
			return result, nil
		}
		if err != nil {
			return nil, fileFault(context.Background(), err, "protocol_error")
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		if !root {
			if start.Name.Space != "DAV:" || start.Name.Local != "multistatus" {
				return nil, fileError("protocol_error")
			}
			root = true
			continue
		}
		if start.Name.Space != "DAV:" || start.Name.Local != "response" {
			if err := decoder.Skip(); err != nil {
				return nil, fileFault(context.Background(), err, "protocol_error")
			}
			continue
		}
		var response webdavResponse
		if err := decoder.DecodeElement(&response, &start); err != nil {
			return nil, fileFault(context.Background(), err, "protocol_error")
		}
		result.items = append(result.items, response.item())
		if len(result.items) > fileReadLimit {
			return result, nil
		}
	}
}

func (r webdavResponse) item() webdavItem {
	href := strings.TrimSpace(r.Href)
	item := webdavItem{path: hrefPath(href), status: httpStatus(r.Status), entry: fileEntry{Bytes: -1}}
	typed := false
	for _, part := range r.Propstat {
		if status := httpStatus(part.Status); status != 0 && status != http.StatusOK {
			continue
		}
		if part.Prop.Type != nil {
			typed = true
			item.entry.Dir = item.entry.Dir || part.Prop.Type.Collection != nil
		}
		if size, err := strconv.ParseInt(strings.TrimSpace(part.Prop.Length), 10, 64); err == nil && size >= 0 {
			item.entry.Bytes = size
		}
		if modified, err := http.ParseTime(strings.TrimSpace(part.Prop.Modified)); err == nil {
			item.entry.Modified = modified
		}
	}
	if !typed {
		item.entry.Dir = strings.HasSuffix(href, "/")
	}
	if len(item.path) > 0 {
		item.entry.Name = item.path[len(item.path)-1]
	}
	return item
}

// httpStatus reads "HTTP/1.1 200 OK"; 0 is unknown.
func httpStatus(line string) int {
	parts := strings.Fields(line)
	if len(parts) < 2 {
		return 0
	}
	status, _ := strconv.Atoi(parts[1])
	return status
}

// hrefPath splits the path of an href in decoded parts. Servers send full
// addresses, paths and bare names, and some forget to encode them, which
// url.Parse would reject.
func hrefPath(href string) []string {
	if i := strings.Index(href, "://"); i >= 0 && !strings.ContainsAny(href[:i], "/%?") {
		href = href[i+3:]
		if slash := strings.IndexByte(href, '/'); slash >= 0 {
			href = href[slash:]
		} else {
			href = "/"
		}
	}
	if end := strings.IndexAny(href, "?#"); end >= 0 {
		href = href[:end]
	}
	result := []string{}
	for _, part := range strings.Split(href, "/") {
		if decoded, err := url.PathUnescape(part); err == nil {
			part = decoded
		}
		if part == ".." && len(result) > 0 {
			result = result[:len(result)-1]
		}
		if part != "" && part != "." && part != ".." {
			result = append(result, part)
		}
	}
	return result
}

func isChild(parent, item []string) bool {
	return len(item) == len(parent)+1 && slices.Equal(parent, item[:len(parent)])
}

func (m *multistatus) self() (webdavItem, bool) {
	requested := hrefPath(m.address.EscapedPath())
	for _, item := range m.items {
		if slices.Equal(item.path, requested) {
			return item, true
		}
	}
	// A proxy or another spelling of the name: with depth 0 there is one item.
	if len(m.items) == 1 {
		return m.items[0], true
	}
	return webdavItem{}, false
}

func (m *multistatus) children() ([]fileEntry, error) {
	folder := hrefPath(m.address.EscapedPath())
	known := false
	for _, item := range m.items {
		known = known || slices.Equal(item.path, folder) || isChild(folder, item.path)
	}
	if !known && len(m.items) > 0 {
		// Behind a proxy the server names another base path. The folder itself
		// is then the shortest path, or the whole reply is of bare names.
		folder = slices.MinFunc(m.items, func(a, b webdavItem) int { return len(a.path) - len(b.path) }).path
		same := 0
		for _, item := range m.items {
			if len(item.path) == len(folder) {
				same++
			}
		}
		if same > 1 && len(folder) > 0 {
			folder = folder[:len(folder)-1]
		}
	}
	entries := []fileEntry{}
	for _, item := range m.items {
		if slices.Equal(item.path, folder) {
			if item.status == http.StatusNotFound || !item.entry.Dir {
				return nil, fileError("not_found")
			}
			continue
		}
		if isChild(folder, item.path) && (item.status == 0 || item.status == http.StatusOK) {
			entries = append(entries, item.entry)
		}
	}
	return entries, nil
}
