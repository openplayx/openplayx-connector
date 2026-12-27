package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What a service is for, so the App does not have to guess from names. Media
// servers and file shares are for watching. An MCP server declares its own
// purpose in the initialize result, or it is inferred from its tools. The
// user can override both.
var serviceCategoryNames = []string{"search", "download", "watch", "other"}

// mcpCategoriesKey is the initialize result _meta entry of OpenPlayX MCP servers.
const mcpCategoriesKey = "openplayx.com/categories"

func normalizeCategories(values []string) []string {
	out := []string{}
	for _, name := range serviceCategoryNames {
		if slices.Contains(values, name) {
			out = append(out, name)
		}
	}
	return out
}

func fileService(kind string) bool { return kind == "smb" || kind == "webdav" || kind == "sftp" }

// categories is empty for an MCP server that could not be identified yet.
func (t platformTarget) categories() []string {
	if len(t.Categories) > 0 {
		return t.Categories
	}
	if t.adapter() {
		return []string{"search"}
	}
	switch t.Type {
	case "mcp":
		return append([]string{}, t.Detected...)
	case "other_tcp":
		return []string{"other"}
	}
	return []string{"watch"}
}

type serviceMetadata struct {
	Categories    []string
	WatchTargetID string
	WatchPath     string
}

// metadataFromRequest returns nil when the page sent none of the fields, so
// an older page keeps the saved values.
func metadataFromRequest(data obj) (*serviceMetadata, error) {
	_, hasCategories := data["categories"]
	_, hasWatch := data["watchTargetId"]
	if !hasCategories && !hasWatch {
		return nil, nil
	}
	m := &serviceMetadata{WatchTargetID: stringValue(data["watchTargetId"])}
	if data["categories"] != nil {
		list, ok := data["categories"].([]any)
		if !ok {
			return nil, errors.New("invalid_service_categories")
		}
		for _, item := range list {
			name, _ := item.(string)
			if !slices.Contains(serviceCategoryNames, name) {
				return nil, errors.New("invalid_service_categories")
			}
			m.Categories = append(m.Categories, name)
		}
		m.Categories = normalizeCategories(m.Categories)
	}
	if m.WatchTargetID != "" {
		path, err := cleanWatchPath(stringValue(data["watchPath"]))
		if err != nil {
			return nil, err
		}
		m.WatchPath = path
	}
	return m, nil
}

func cleanWatchPath(value string) (string, error) {
	value = strings.Trim(strings.ReplaceAll(strings.TrimSpace(value), "\\", "/"), "/")
	if len(value) > 1024 || strings.ContainsAny(value, "\x00\r\n") {
		return "", errors.New("invalid_watch_path")
	}
	if value == "" {
		return "", nil
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("invalid_watch_path")
		}
	}
	return value, nil
}

// setMetadata stores the category override and download location of the named
// service. Caller has already saved the service itself.
func (p *connectorPlatform) setMetadata(name string, m *serviceMetadata) error {
	if m == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.state.Targets {
		target := &p.state.Targets[i]
		if target.Deleted || target.Name != name {
			continue
		}
		target.Categories = m.Categories
		if target.WatchTargetID != m.WatchTargetID || target.WatchPath != m.WatchPath {
			target.Mapping = nil
		}
		target.WatchTargetID, target.WatchPath = "", ""
		if target.Type == "mcp" && m.WatchTargetID != "" {
			target.WatchTargetID, target.WatchPath = m.WatchTargetID, m.WatchPath
		}
		target.Synced = false
		return p.save()
	}
	return errors.New("service_not_found")
}

// checkMetadata runs before the service is saved, so a bad request changes nothing.
func (p *connectorPlatform) checkMetadata(m *serviceMetadata) error {
	if m == nil || m.WatchTargetID == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range p.state.Targets {
		if t.ID == m.WatchTargetID && !t.Deleted && fileService(t.Type) {
			return nil
		}
	}
	return errors.New("invalid_watch_service")
}

// addServiceMetadata adds categories and downloadLocation to a service update
// and reports whether they differ from the API's. An API that does not list
// the fields would reject them, so nothing is added for it. Caller holds p.mu.
func (p *connectorPlatform) addServiceMetadata(body obj, target platformTarget, service obj, remote map[string]obj) bool {
	if _, supported := service["categories"]; !supported {
		return false
	}
	var categories any
	if list := target.categories(); len(list) > 0 {
		categories = list
	}
	var location any
	if target.Type == "mcp" && target.WatchTargetID != "" {
		for _, watch := range p.state.Targets {
			known := remote[watch.ServiceID]
			if watch.ID == target.WatchTargetID && !watch.Deleted && fileService(watch.Type) && known != nil && known["type"] == watch.Type && known["status"] != "deleting" && known["status"] != "deleted" {
				location = obj{"serviceId": watch.ServiceID, "path": target.WatchPath}
			}
		}
	}
	body["categories"], body["downloadLocation"] = categories, location
	return !descriptorsEqual(service["categories"], categories) || !descriptorsEqual(service["downloadLocation"], location)
}

var (
	searchTool   = regexp.MustCompile(`(?i)(^|_)(search|find|lookup)(_|$)`)
	downloadTool = regexp.MustCompile(`(?i)(^|_)(add|create|start|submit|enqueue)_(download|torrent|magnet|transfer|job)|^download(_|$)`)
)

func inferCategories(tools []string) []string {
	found := []string{}
	for _, name := range tools {
		if downloadTool.MatchString(name) {
			found = append(found, "download")
		} else if searchTool.MatchString(name) {
			found = append(found, "search")
		}
	}
	if len(found) == 0 && len(tools) > 0 {
		found = append(found, "other")
	}
	return normalizeCategories(found)
}

// detectCategories asks an MCP server what it is for. nil means unknown. The
// bearer token goes only to the address the user configured: redirects are
// not followed and HTTPS certificates are verified.
func detectCategories(ctx context.Context, target platformTarget) []string {
	application := obj{}
	if value, ok := target.SourceDescriptor["application"].(map[string]any); ok {
		application = value
	}
	scheme := "http"
	transport := &http.Transport{DisableKeepAlives: true}
	if stringValue(application["scheme"]) == "https" {
		scheme = "https"
		transport.TLSClientConfig = &tls.Config{ServerName: stringValue(application["tlsServerName"]), MinVersion: tls.VersionTLS12}
	}
	client := &http.Client{Timeout: 4 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	paths := mcpProbePaths
	if path := stringValue(application["basePath"]); path != "" && path != "/" {
		paths = []string{path}
	}
	base := scheme + "://" + net.JoinHostPort(target.Host, strconv.Itoa(target.Port))
	for _, path := range paths {
		call := func(body, session, protocol string) (obj, string) {
			req, err := http.NewRequestWithContext(ctx, "POST", base+path, bytes.NewReader([]byte(body)))
			if err != nil {
				return nil, ""
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if target.Password != "" {
				req.Header.Set("Authorization", "Bearer "+target.Password)
			}
			if session != "" {
				req.Header.Set("Mcp-Session-Id", session)
			}
			if protocol != "" {
				req.Header.Set("MCP-Protocol-Version", protocol)
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, ""
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
			if resp.StatusCode != 200 {
				return nil, ""
			}
			if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				raw = sseData(raw)
			}
			var reply struct {
				Result obj `json:"result"`
			}
			if json.Unmarshal(raw, &reply) != nil {
				return nil, ""
			}
			return reply.Result, resp.Header.Get("Mcp-Session-Id")
		}
		hello, session := call(mcpInitialize, "", "")
		protocol := stringValue(hello["protocolVersion"])
		if protocol == "" {
			continue
		}
		meta, _ := hello["_meta"].(map[string]any)
		if declared, ok := meta[mcpCategoriesKey].([]any); ok {
			names := []string{}
			for _, item := range declared {
				names = append(names, stringValue(item))
			}
			if names = normalizeCategories(names); len(names) > 0 {
				return names
			}
		}
		call(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, session, protocol)
		listed, _ := call(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`, session, protocol)
		tools, _ := listed["tools"].([]any)
		names := []string{}
		for _, item := range tools {
			if tool, ok := item.(map[string]any); ok {
				names = append(names, stringValue(tool["name"]))
			}
		}
		return inferCategories(names)
	}
	return nil
}

// refreshCategories checks the MCP services without holding the state lock.
// A service that does not answer keeps what was detected before.
func (p *connectorPlatform) refreshCategories(ctx context.Context) {
	p.mu.Lock()
	pending := []platformTarget{}
	for _, t := range p.state.Targets {
		if t.Type == "mcp" && !t.adapter() && !t.Deleted && !t.Disabled {
			pending = append(pending, t)
		}
	}
	p.mu.Unlock()
	for _, checked := range pending {
		found := detectCategories(ctx, checked)
		if len(found) == 0 {
			continue
		}
		p.mu.Lock()
		for i := range p.state.Targets {
			t := &p.state.Targets[i]
			if t.ID == checked.ID && t.Type == "mcp" && t.Host == checked.Host && t.Port == checked.Port && !slices.Equal(t.Detected, found) {
				t.Detected = found
				_ = p.save()
			}
		}
		p.mu.Unlock()
	}
}

func (p *connectorPlatform) recheckCategories() {
	select {
	case p.recheck <- struct{}{}:
	default:
	}
}

// watchCategories follows MCP servers that are added, upgraded or were offline.
func (p *connectorPlatform) watchCategories(ctx context.Context) {
	for {
		p.refreshCategories(ctx)
		select {
		case <-ctx.Done():
			return
		case <-p.recheck:
		case <-time.After(10 * time.Minute):
		}
	}
}
