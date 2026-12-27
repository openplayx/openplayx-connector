package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxPolicyTools  = 512
	maxToolName     = 256
	toolListTimeout = 15 * time.Second
)

// offeredTools remembers a listing until the user saves a decision about it.
type offeredTools struct {
	address string
	names   []string
}

func (g *serviceGateway) rememberOffered(t platformTarget, tools []mcpToolInfo) {
	if g == nil {
		return
	}
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.offered[t.ID] = offeredTools{net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), names}
}

func (g *serviceGateway) offeredBy(t platformTarget) []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if last := g.offered[t.ID]; last.address == net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) {
		return last.names
	}
	return nil
}

func init() {
	platformQuery("POST /api/platform/tools", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		t, ok := p.target(stringValue(data["id"]))
		if !ok {
			return nil, errors.New("service_not_found")
		}
		tools, err := listTools(r.Context(), t)
		if err != nil {
			return nil, err
		}
		p.gateway.rememberOffered(t, tools)
		return t.toolList(tools), nil
	})
	platformAction("POST /api/platform/tools/save", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		value, ok := data["allowed"]
		if !ok {
			return nil, errors.New("invalid_request")
		}
		return nil, p.updateTarget(stringValue(data["id"]), func(t *platformTarget) error {
			if t.Type != "mcp" {
				return errors.New("unsupported_service")
			}
			if value == nil {
				t.Tools = nil
				return nil
			}
			if t.tlsApplication() {
				return errors.New("tools_not_enforceable")
			}
			allowed, err := toolNames(value)
			if err != nil {
				return err
			}
			known := append(slices.Clone(allowed), p.gateway.offeredBy(*t)...)
			if t.Tools != nil {
				known = append(append(known, t.Tools.Known...), t.Tools.Allowed...)
			}
			slices.Sort(known)
			known = slices.Compact(known)
			// A new value: copies of the target share the old one.
			t.Tools = &toolPolicy{Allowed: allowed, Known: known[:min(len(known), 2*maxPolicyTools)]}
			return nil
		})
	})
}

func toolNames(value any) ([]string, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, errors.New("invalid_tools")
	}
	if len(list) > maxPolicyTools {
		return nil, errors.New("too_many_tools")
	}
	names := []string{}
	for _, item := range list {
		name, ok := item.(string)
		if !ok || !validToolName(name) {
			return nil, errors.New("invalid_tools")
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func validToolName(name string) bool {
	return name != "" && len(name) <= maxToolName && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// toolList is the reply of POST /api/platform/tools. enforced tells whether
// this Connector can limit the tools at all, with or without a saved policy.
func (t platformTarget) toolList(tools []mcpToolInfo) obj {
	policy := t.Tools
	reply := obj{"enforced": true}
	if t.tlsApplication() {
		reply["enforced"], reply["reason"] = false, "tls_passthrough"
		policy = nil
	}
	views := []obj{}
	for _, tool := range tools {
		known := policy == nil || slices.Contains(policy.Known, tool.Name) || slices.Contains(policy.Allowed, tool.Name)
		views = append(views, obj{"name": tool.Name, "description": tool.Description, "readOnly": tool.ReadOnly, "destructive": tool.Destructive,
			"known": known, "allowed": policy.allows(tool.Name), "suggested": suggestedTool(tool)})
	}
	reply["tools"] = views
	// Allowed names the server does not offer now, so saving can keep them.
	missing := []string{}
	if policy != nil {
		for _, name := range policy.Allowed {
			if !slices.ContainsFunc(tools, func(tool mcpToolInfo) bool { return tool.Name == name }) {
				missing = append(missing, name)
			}
		}
	}
	reply["notOffered"] = missing
	return reply
}

var (
	toolWords     = regexp.MustCompile(`[A-Z]?[a-z]+|[A-Z]+`)
	readingWords  = []string{"search", "find", "lookup", "get", "list", "query", "read", "fetch", "show", "browse", "status", "info", "details", "describe", "check", "recommend", "resolve"}
	changingWords = []string{"add", "create", "start", "submit", "enqueue", "download", "delete", "remove", "set", "update", "write", "edit", "move", "rename", "cancel", "stop", "pause", "resume", "install", "run", "execute", "exec", "send", "post", "upload", "clear", "reset", "restart", "shutdown"}
)

// suggestedTool is the default the page offers before a policy exists: the
// server calls the tool read-only and its name says so too.
func suggestedTool(tool mcpToolInfo) bool {
	if !tool.ReadOnly || tool.Destructive {
		return false
	}
	reads := false
	for _, word := range toolWords.FindAllString(tool.Name, -1) {
		word = strings.ToLower(word)
		if slices.Contains(changingWords, word) {
			return false
		}
		reads = reads || slices.Contains(readingWords, word)
	}
	return reads
}

// listTools asks an MCP service, at its real address, for its tools.
func listTools(ctx context.Context, t platformTarget) ([]mcpToolInfo, error) {
	if t.Type != "mcp" {
		return nil, errors.New("unsupported_service")
	}
	if t.adapter() {
		return adapterTools(t), nil
	}
	ctx, cancel := context.WithTimeout(ctx, toolListTimeout)
	defer cancel()
	_, tools, err := checkMCP(ctx, t)
	if err != nil {
		return nil, errors.New(classifyCheck(err).code)
	}
	return slices.DeleteFunc(tools, func(tool mcpToolInfo) bool { return !validToolName(tool.Name) }), nil
}
