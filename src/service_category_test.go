package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func mcpServer(t *testing.T, meta string, tools ...string) (string, int) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(401)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "tools/list") {
			list := []obj{}
			for _, name := range tools {
				list = append(list, obj{"name": name})
			}
			json.NewEncoder(w).Encode(obj{"jsonrpc": "2.0", "id": 2, "result": obj{"tools": list}})
			return
		}
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","serverInfo":{"name":"x"}`+meta+`}}`)
	}))
	t.Cleanup(server.Close)
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())
	return u.Hostname(), port
}

func TestDetectCategories(t *testing.T) {
	for _, c := range []struct {
		name, meta, want string
		tools            []string
	}{
		{"declared wins", `,"_meta":{"openplayx.com/categories":["download","search","bogus"]}`, "search,download", []string{"get_status"}},
		{"download tools", "", "download", []string{"get_status", "start_download", "list_downloads", "cancel_download"}},
		{"add torrent", "", "download", []string{"add_torrent"}},
		{"search tools", "", "search", []string{"search", "get_details"}},
		{"both", "", "search,download", []string{"search_videos", "start_download"}},
		{"neither", "", "other", []string{"turn_on_light"}},
	} {
		host, port := mcpServer(t, c.meta, c.tools...)
		target := platformTarget{Type: "mcp", Host: host, Port: port, Password: "secret-token"}
		if got := strings.Join(detectCategories(context.Background(), target), ","); got != c.want {
			t.Errorf("%s: %q want %q", c.name, got, c.want)
		}
		target.Password = "wrong"
		if got := detectCategories(context.Background(), target); got != nil {
			t.Errorf("%s: unauthorized server classified as %v", c.name, got)
		}
	}
}

func TestCategoriesByType(t *testing.T) {
	for kind, want := range map[string]string{"smb": "watch", "jellyfin": "watch", "other_tcp": "other", "mcp": ""} {
		if got := strings.Join((platformTarget{Type: kind}).categories(), ","); got != want {
			t.Errorf("%s: %q", kind, got)
		}
	}
	if got := (platformTarget{Type: "smb", Categories: []string{"download"}}).categories(); len(got) != 1 || got[0] != "download" {
		t.Error("user choice ignored")
	}
}

func TestWatchPath(t *testing.T) {
	if got, err := cleanWatchPath(` \\movie\Downloads\ `); err != nil || got != "movie/Downloads" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"../x", "a/./b", "a//b", "a\nb"} {
		if _, err := cleanWatchPath(bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestServiceMetadataOnlySentToAnAPIThatListsIt(t *testing.T) {
	watch := platformTarget{ID: "w", ServiceID: "service_w", Type: "smb"}
	download := platformTarget{ID: "d", ServiceID: "service_d", Type: "mcp", Detected: []string{"download"}, WatchTargetID: "w", WatchPath: "movie/Downloads"}
	p := &connectorPlatform{state: platformState{Targets: []platformTarget{watch, download}}}
	remote := map[string]obj{"service_w": {"type": "smb", "status": "enabled"}}
	body := obj{}
	if p.addServiceMetadata(body, download, obj{"serviceId": "service_d"}, remote) || len(body) != 0 {
		t.Fatal("sent new fields to an old API", body)
	}
	if !p.addServiceMetadata(body, download, obj{"categories": nil, "downloadLocation": nil}, remote) || !descriptorsEqual(body["downloadLocation"], obj{"serviceId": "service_w", "path": "movie/Downloads"}) {
		t.Fatal(body)
	}
	if p.addServiceMetadata(obj{}, download, obj{"categories": []any{"download"}, "downloadLocation": map[string]any{"serviceId": "service_w", "path": "movie/Downloads"}}, remote) {
		t.Fatal("unchanged metadata patched again")
	}
	// A share the API no longer has must not block the other services.
	body = obj{}
	p.addServiceMetadata(body, download, obj{"categories": nil}, map[string]obj{})
	if body["downloadLocation"] != nil {
		t.Fatal(body)
	}
}

func TestWatchTargetSurvivesUnbinding(t *testing.T) {
	out := unboundPlatformTargets([]platformTarget{{ID: "w", Type: "smb"}, {ID: "d", Type: "mcp", WatchTargetID: "w"}})
	if out[1].WatchTargetID != out[0].ID || out[0].ID == "w" {
		t.Fatal(out)
	}
}

func TestServiceMetadataSyncAndOldPage(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	if err := p.begin(ctx, "NAS"); err != nil {
		t.Fatal(err)
	}
	if err := p.add("NAS", "smb", "192.168.1.10", 445); err != nil {
		t.Fatal(err)
	}
	if err := p.setMetadata("NAS", &serviceMetadata{Categories: []string{"download", "watch"}}); err != nil {
		t.Fatal(err)
	}
	_ = p.sync(ctx)
	_ = p.sync(ctx)
	if len(api.patches) != 0 {
		t.Fatal("old API was sent an update", api.patches)
	}
	api.service["categories"] = nil
	_ = p.sync(ctx)
	_ = p.sync(ctx)
	if len(api.patches) != 1 || !descriptorsEqual(api.service["categories"], []string{"download", "watch"}) {
		t.Fatal(api.patches)
	}
	if m, err := metadataFromRequest(obj{"name": "x"}); m != nil || err != nil {
		t.Fatal("a page without the fields must keep the saved ones")
	}
	if _, err := metadataFromRequest(obj{"categories": []any{"games"}}); err == nil {
		t.Fatal("accepted unknown category")
	}
}
