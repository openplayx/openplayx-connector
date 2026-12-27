package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func toolRoute(t *testing.T, p *connectorPlatform, path string, data obj) (obj, error) {
	t.Helper()
	result, err := platformRoutes["POST /api/platform/"+path].handle(p, httptest.NewRequest("POST", "/", nil), data)
	reply, _ := result.(obj)
	return reply, err
}

func toolServer(t *testing.T, names func() string) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path != "/api/mcp":
			w.WriteHeader(404)
		case r.Header.Get("Authorization") != "Bearer fake":
			w.WriteHeader(401)
		case r.Method == "DELETE" || strings.Contains(body, "notifications/"):
			w.WriteHeader(202)
		case strings.Contains(body, "initialize"):
			w.Header().Set("Mcp-Session-Id", "s")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
		case strings.Contains(body, "cursor"):
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":3,"result":{"tools":[{"name":"wipe","annotations":{"readOnlyHint":false,"destructiveHint":true}}]}}`)
		default:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[`+names()+`],"nextCursor":"2"}}`)
		}
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

func TestToolRoutes(t *testing.T) {
	offered := `{"name":"search_videos","description":"Find","annotations":{"readOnlyHint":true}},{"name":"get_status"}`
	target := gatewayTarget("mcp", toolServer(t, func() string { return offered }))
	target.Password = "fake"
	p, _ := accountPlatform(t)
	p.state.Targets = []platformTarget{target}
	list := func() (map[string]obj, obj) {
		t.Helper()
		reply, err := toolRoute(t, p, "tools", obj{"id": "a"})
		if err != nil || reply["enforced"] != true || reply["reason"] != nil {
			t.Fatal(reply, err)
		}
		tools := map[string]obj{}
		for _, tool := range reply["tools"].([]obj) {
			tools[tool["name"].(string)] = tool
		}
		return tools, reply
	}
	save := func(allowed any) string {
		if _, err := toolRoute(t, p, "tools/save", obj{"id": "a", "allowed": allowed}); err != nil {
			return err.Error()
		}
		return ""
	}
	tools, _ := list()
	search, status, wipe := tools["search_videos"], tools["get_status"], tools["wipe"]
	if len(tools) != 3 || search["suggested"] != true || search["description"] != "Find" || search["allowed"] != true || search["known"] != true ||
		status["readOnly"] != false || status["suggested"] != false || wipe["destructive"] != true {
		t.Fatal(tools)
	}
	if code := save([]any{"search_videos", "gone", "gone"}); code != "" {
		t.Fatal(code)
	}
	offered += `,{"name":"search_new","annotations":{"readOnlyHint":true}}`
	tools, reply := list()
	if tools["search_videos"]["allowed"] != true || tools["wipe"]["allowed"] != false || tools["wipe"]["known"] != true ||
		tools["search_new"]["allowed"] != false || tools["search_new"]["known"] != false || !slices.Equal(reply["notOffered"].([]string), []string{"gone"}) {
		t.Fatal(reply)
	}
	if view := p.view()["services"].([]obj)[0]["tools"]; !descriptorsEqual(view, obj{"allowed": []string{"gone", "search_videos"}}) {
		t.Fatal(view)
	}
	for _, bad := range []any{"x", []any{1}, []any{""}, []any{"a\nb"}, []any{strings.Repeat("a", maxToolName+1)}} {
		if code := save(bad); code != "invalid_tools" {
			t.Error(bad, code)
		}
	}
	if code := save(slices.Repeat([]any{"a"}, maxPolicyTools+1)); code != "too_many_tools" {
		t.Error(code)
	}
	if _, err := toolRoute(t, p, "tools/save", obj{"id": "a"}); err == nil || p.state.Targets[0].Tools == nil {
		t.Error("a missing list must not clear the policy")
	}
	if code := save([]any{}); code != "" || !descriptorsEqual(p.state.Targets[0].toolsView(), obj{"allowed": []string{}}) {
		t.Fatal(code, p.state.Targets[0].toolsView())
	}
	if code := save(nil); code != "" || p.state.Targets[0].toolsView() != nil {
		t.Fatal(code)
	}
}

func TestToolsBehindTLSAreNotEnforced(t *testing.T) {
	target := gatewayTarget("mcp", "192.168.1.2:443")
	target.SourceDescriptor = obj{"application": obj{"scheme": "https", "tlsServerName": "mcp.example"}}
	target.Tools = &toolPolicy{Allowed: []string{}}
	reply := target.toolList([]mcpToolInfo{{Name: "wipe"}})
	if reply["enforced"] != false || reply["reason"] != "tls_passthrough" || reply["tools"].([]obj)[0]["allowed"] != true || target.linkKind() != linkPlain {
		t.Fatal(reply)
	}
	p, _ := accountPlatform(t)
	p.state.Targets = []platformTarget{target}
	if _, err := toolRoute(t, p, "tools/save", obj{"id": "a", "allowed": []any{}}); err == nil || err.Error() != "tools_not_enforceable" {
		t.Fatal(err)
	}
}

func TestListToolsErrors(t *testing.T) {
	server := toolServer(t, func() string { return "" })
	for want, target := range map[string]platformTarget{
		"connect_failed": gatewayTarget("mcp", "127.0.0.1:1"), "auth_failed": gatewayTarget("mcp", server), "unsupported_service": gatewayTarget("smb", server),
	} {
		if _, err := listTools(context.Background(), target); err == nil || err.Error() != want {
			t.Errorf("%s: %v", want, err)
		}
	}
	expired, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	if _, err := listTools(expired, gatewayTarget("mcp", server)); err == nil || err.Error() != "timeout" {
		t.Error(err)
	}
}

func TestSuggestedTools(t *testing.T) {
	for name, want := range map[string]bool{"search": true, "getStatus": true, "list-files": true, "find_and_delete": false, "start_download": false, "ping": false, "target": false} {
		if suggestedTool(mcpToolInfo{Name: name, ReadOnly: true}) != want {
			t.Error(name)
		}
	}
	if suggestedTool(mcpToolInfo{Name: "search"}) {
		t.Error("not declared read-only")
	}
}
