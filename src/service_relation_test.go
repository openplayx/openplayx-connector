package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDownloads is an MCP server with the tools of mcp-qbittorrent (strict
// arguments) or, with filter set, of mcp-yt-dlp.
type fakeDownloads struct {
	mu     sync.Mutex
	result any
	filter bool
	writes bool // list_downloads is not declared read-only
	broken bool
	called []string
	args   []obj
}

func (f *fakeDownloads) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer fake-token" {
		w.WriteHeader(401)
		return
	}
	if r.URL.Path != "/mcp" {
		w.WriteHeader(404)
		return
	}
	var message struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string `json:"name"`
			Arguments obj    `json:"arguments"`
		} `json:"params"`
	}
	json.NewDecoder(r.Body).Decode(&message)
	var result any
	switch message.Method {
	case "initialize":
		result = obj{"protocolVersion": "2025-06-18", "serverInfo": obj{"name": "fake"}}
	case "tools/list":
		properties := obj{}
		if f.filter {
			properties = obj{"state": obj{}, "limit": obj{}}
		}
		result = obj{"tools": []any{
			obj{"name": "start_download", "annotations": obj{"readOnlyHint": false}},
			obj{"name": "list_downloads", "annotations": obj{"readOnlyHint": !f.writes}, "inputSchema": obj{"properties": properties}},
		}}
	case "tools/call":
		f.mu.Lock()
		f.called, f.args = append(f.called, message.Params.Name), append(f.args, message.Params.Arguments)
		f.mu.Unlock()
		result = obj{"structuredContent": f.result, "isError": f.broken}
	default:
		w.WriteHeader(202)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(obj{"jsonrpc": "2.0", "id": message.ID, "result": result})
}

type relationFiles struct {
	files map[string]int64 // -1 is a folder
	fail  map[string]error
	asked *[]string
}

func (f relationFiles) List(context.Context, string) ([]fileEntry, error) { panic("not needed") }
func (f relationFiles) Close() error                                      { return nil }
func (f relationFiles) Stat(_ context.Context, name string) (fileEntry, error) {
	*f.asked = append(*f.asked, name)
	if err := f.fail[name]; err != nil {
		return fileEntry{}, err
	}
	size, ok := f.files[name]
	if !ok {
		return fileEntry{}, fileError("not_found")
	}
	return fileEntry{Name: name, Dir: size < 0, Bytes: max(size, 0)}, nil
}

func torrent(state string, files ...any) obj { return obj{"state": state, "files": files} }
func torrentFile(name string, size int) obj  { return obj{"relative_path": name, "size": size} }

// relationPlatform has a download service "d" that maps to "w" and a search service "s".
func relationPlatform(t *testing.T, downloads *fakeDownloads, files relationFiles) (*connectorPlatform, *[]string) {
	t.Helper()
	server := httptest.NewServer(downloads)
	t.Cleanup(server.Close)
	download := serverTarget(t, "mcp", server)
	download.ID, download.Name, download.Password, download.Categories = "d", "Downloads", "fake-token", []string{"download"}
	download.WatchTargetID, download.WatchPath = "w", "movie/Downloads"
	p := checkPlatform(t)
	p.state.Targets = []platformTarget{download,
		{ID: "w", Name: "NAS", Type: "smb", Host: "127.0.0.1", Port: 445},
		{ID: "s", Name: "Search", Type: "mcp", Host: "127.0.0.1", Port: 9, Categories: []string{"search"}}}
	asked := &[]string{}
	files.asked = asked
	p.checks.openFiles = func(context.Context, platformTarget) (fileSession, error) { return files, nil }
	return p, asked
}

func TestMappingVerification(t *testing.T) {
	const folder = "/movie/Downloads"
	finished := obj{"items": []any{torrent("seeding", torrentFile("Movie/a.nfo", 10), torrentFile("Movie/a.mkv", 5000)), torrent("completed", torrentFile("b.mkv", 9000))}}
	cases := map[string]struct {
		result                    any
		filter                    bool
		files                     map[string]int64
		fail                      map[string]error
		state, code, side, sample string
		watch                     int64
	}{
		"same file":         {result: finished, files: map[string]int64{folder + "/b.mkv": 9000}, state: "passed", sample: "b.mkv", watch: 9000},
		"one was deleted":   {result: finished, files: map[string]int64{folder + "/Movie/a.mkv": 5000}, state: "passed", sample: "a.mkv", watch: 5000},
		"one was changed":   {result: finished, files: map[string]int64{folder + "/b.mkv": 1, folder + "/Movie/a.mkv": 5000}, state: "passed", sample: "a.mkv", watch: 5000},
		"yt-dlp":            {filter: true, result: obj{"jobs": []any{obj{"state": "completed", "files": []any{obj{"path": "v.mp4", "relative_path": "v.mp4", "bytes": 70}}}}}, files: map[string]int64{folder + "/v.mp4": 70}, state: "passed", sample: "v.mp4", watch: 70},
		"not there":         {result: finished, files: map[string]int64{folder: -1}, state: "failed", code: "file_not_found", side: "watch", sample: "b.mkv"},
		"no such folder":    {result: finished, state: "failed", code: "not_found", side: "watch", sample: "b.mkv"},
		"folder of a name":  {result: finished, files: map[string]int64{folder: -1, folder + "/b.mkv": -1}, state: "failed", code: "file_not_found", side: "watch", sample: "b.mkv"},
		"other size":        {result: finished, files: map[string]int64{folder: -1, folder + "/b.mkv": 8999}, state: "failed", code: "size_differs", side: "watch", sample: "b.mkv", watch: 8999},
		"denied":            {result: finished, files: map[string]int64{folder: -1}, fail: map[string]error{folder + "/b.mkv": fileError("access_denied")}, state: "failed", code: "access_denied", side: "watch", sample: "b.mkv"},
		"connection lost":   {result: finished, fail: map[string]error{folder + "/b.mkv": fileError("timeout")}, state: "failed", code: "timeout", side: "watch", sample: "b.mkv"},
		"nothing yet":       {result: obj{"items": []any{}}, state: "pending", code: "no_sample"},
		"unfinished":        {result: obj{"items": []any{torrent("downloading", torrentFile("b.mkv", 9000)), torrent("error", torrentFile("c.mkv", 1))}}, files: map[string]int64{folder + "/b.mkv": 9000}, state: "pending", code: "no_sample"},
		"paths lead out":    {result: obj{"items": []any{torrent("seeding", torrentFile("../x.mkv", 1), torrentFile("/x.mkv", 1), torrentFile("a/../../x.mkv", 1), torrentFile(`..\x.mkv`, 1), torrentFile("C:/x.mkv", 1), torrentFile("a//x.mkv", 1), torrentFile("x\n.mkv", 1), torrentFile("empty.mkv", 0))}}, state: "pending", code: "no_sample"},
		"unknown structure": {result: obj{"torrents": []any{}}, state: "pending", code: "verify_unsupported", side: "download"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			downloads := &fakeDownloads{result: c.result, filter: c.filter}
			p, asked := relationPlatform(t, downloads, relationFiles{files: c.files, fail: c.fail})
			report, err := p.verifyMapping(t.Context(), "d")
			if err != nil {
				t.Fatal(err)
			}
			if report.State != c.state || report.Code != c.code || report.Side != c.side || report.Sample != c.sample || report.WatchBytes != c.watch || report.At.IsZero() {
				t.Fatalf("%+v", report)
			}
			if !slices.Equal(downloads.called, []string{"list_downloads"}) || len(downloads.args[0]) > 0 != c.filter {
				t.Fatal(downloads.called, downloads.args)
			}
			for _, name := range *asked {
				if name != folder && !strings.HasPrefix(name, folder+"/") {
					t.Fatal("left the folder", name)
				}
			}
			if saved, _ := p.target("d"); saved.Mapping != report {
				t.Fatal("not saved")
			}
		})
	}
}

func TestMappingVerificationConnectionFaults(t *testing.T) {
	finished := obj{"items": []any{torrent("seeding", torrentFile("b.mkv", 9000))}}
	run := func(downloads *fakeDownloads, change func(*connectorPlatform)) *mappingReport {
		t.Helper()
		p, _ := relationPlatform(t, downloads, relationFiles{})
		change(p)
		report, err := p.verifyMapping(t.Context(), "d")
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	want := func(report *mappingReport, state, code, side string) {
		t.Helper()
		if report.State != state || report.Code != code || report.Side != side {
			t.Fatalf("%+v, want %s %s %s", report, state, code, side)
		}
	}
	want(run(&fakeDownloads{result: finished}, func(p *connectorPlatform) { p.state.Targets[0].Password = "wrong" }), "failed", "auth_failed", "download")
	want(run(&fakeDownloads{result: finished}, func(p *connectorPlatform) { p.state.Targets[0].Password = "" }), "failed", "password_missing", "download")
	want(run(&fakeDownloads{result: finished, broken: true}, func(p *connectorPlatform) {}), "failed", "service_unavailable", "download")
	unsafe := &fakeDownloads{result: finished, writes: true}
	want(run(unsafe, func(p *connectorPlatform) {}), "pending", "verify_unsupported", "download")
	if len(unsafe.called) != 0 {
		t.Fatal("called a tool that is not read-only")
	}
	want(run(&fakeDownloads{result: finished}, func(p *connectorPlatform) { p.state.Targets[0].Software = "prowlarr" }), "pending", "verify_unsupported", "download")
	want(run(&fakeDownloads{result: finished}, func(p *connectorPlatform) {
		p.checks.openFiles = func(context.Context, platformTarget) (fileSession, error) {
			return nil, &hostKeyError{"host_key_changed", "SHA256:x"}
		}
	}), "failed", "host_key_changed", "watch")
}

func TestMappingResultDroppedWhenTheServiceChanges(t *testing.T) {
	for name, change := range map[string]func(p *connectorPlatform){
		"folder":   func(p *connectorPlatform) { p.state.Targets[0].WatchPath = "other" },
		"password": func(p *connectorPlatform) { p.state.Targets[1].Password = "new" },
		"removed":  func(p *connectorPlatform) { p.state.Targets[1].Deleted = true },
	} {
		p, _ := relationPlatform(t, &fakeDownloads{result: obj{"items": []any{torrent("seeding", torrentFile("b.mkv", 9))}}}, relationFiles{})
		p.checks.openFiles = func(context.Context, platformTarget) (fileSession, error) {
			// Hangs if the state were locked during I/O.
			p.mu.Lock()
			defer p.mu.Unlock()
			change(p)
			return nil, errors.New("connect_failed")
		}
		if _, err := p.verifyMapping(t.Context(), "d"); err == nil || err.Error() != "service_changed" || p.state.Targets[0].Mapping != nil {
			t.Fatal(name, err, p.state.Targets[0].Mapping)
		}
	}
}

func TestRelationRoutes(t *testing.T) {
	p, _ := relationPlatform(t, &fakeDownloads{}, relationFiles{})
	call := func(route string, data obj) string {
		t.Helper()
		_, err := platformRoutes["POST /api/platform/relations/"+route].handle(p, httptest.NewRequest("POST", "/", nil), data)
		if err != nil {
			return err.Error()
		}
		return ""
	}
	want := func(got, code string) {
		t.Helper()
		if got != code {
			t.Fatalf("got %q, want %q", got, code)
		}
	}
	want(call("search", obj{"id": "s"}), "invalid_request")
	want(call("search", obj{"id": "x", "downloadId": "d"}), "service_not_found")
	want(call("search", obj{"id": "d", "downloadId": "d"}), "invalid_search_service")
	want(call("search", obj{"id": "s", "downloadId": "w"}), "invalid_download_service")
	want(call("search", obj{"id": "s", "downloadId": "s"}), "invalid_download_service")
	want(call("search", obj{"id": "s", "downloadId": "d"}), "")
	if s, _ := p.target("s"); s.DownloadTargetID != "d" {
		t.Fatal(s)
	}
	want(call("search", obj{"id": "s", "downloadId": ""}), "")
	if s, _ := p.target("s"); s.DownloadTargetID != "" {
		t.Fatal(s)
	}

	report := &mappingReport{State: "passed", Subject: mappingSubject(p.state.Targets[0], p.state.Targets[1])}
	p.state.Targets[0].Mapping, p.state.Targets[0].Synced = report, true
	want(call("mapping", obj{"id": "d", "watchTargetId": "s", "watchPath": ""}), "invalid_watch_service")
	want(call("mapping", obj{"id": "d", "watchTargetId": "w", "watchPath": "a/../b"}), "invalid_watch_path")
	want(call("mapping", obj{"id": "s", "watchTargetId": "w", "watchPath": "a"}), "invalid_download_service")
	if d, _ := p.target("d"); d.Mapping != report || d.WatchPath != "movie/Downloads" || !d.Synced {
		t.Fatal("a rejected request changed the service")
	}
	want(call("mapping", obj{"id": "d", "watchTargetId": "w", "watchPath": "/movie/New/"}), "")
	d, _ := p.target("d")
	if d.Mapping != nil || d.WatchPath != "movie/New" || d.Synced || !slices.Equal(d.Categories, []string{"download"}) {
		t.Fatalf("%+v", d)
	}
	want(call("mapping", obj{"id": "d", "watchTargetId": ""}), "")
	want(call("verify", obj{"id": "d"}), "mapping_missing")
}

// relatedPlatform has s -> d -> w with a passed check, all in sync.
func relatedPlatform(t *testing.T) *connectorPlatform {
	p, _ := relationPlatform(t, &fakeDownloads{}, relationFiles{})
	targets := p.state.Targets
	targets[0].Mapping = &mappingReport{State: "passed", At: time.Now(), Subject: mappingSubject(targets[0], targets[1])}
	targets[2].DownloadTargetID = "d"
	for i := range targets {
		targets[i].Synced = true
	}
	return p
}

func TestSaveTidiesRelations(t *testing.T) {
	for name, c := range map[string]struct {
		change                   func(d, w, s *platformTarget)
		search, watched, checked bool
	}{
		"nothing":               {func(d, w, s *platformTarget) {}, true, true, true},
		"unidentified":          {func(d, w, s *platformTarget) { d.Categories, s.Categories = nil, nil }, true, true, true},
		"detected":              {func(d, w, s *platformTarget) { d.Categories, d.Detected = nil, []string{"search", "download"} }, true, true, true},
		"password":              {func(d, w, s *platformTarget) { w.Password = "new" }, true, true, true},
		"download removed":      {func(d, w, s *platformTarget) { d.Deleted = true }, false, true, true},
		"no download any more":  {func(d, w, s *platformTarget) { d.Categories = []string{"other"} }, false, true, true},
		"no search any more":    {func(d, w, s *platformTarget) { s.Categories = []string{"other"} }, false, true, true},
		"share removed":         {func(d, w, s *platformTarget) { w.Deleted = true }, true, false, false},
		"share is a player now": {func(d, w, s *platformTarget) { w.Type = "plex" }, true, false, false},
		"share moved":           {func(d, w, s *platformTarget) { w.SourceDescriptor = obj{"schemaVersion": 1} }, true, true, false},
	} {
		p := relatedPlatform(t)
		c.change(&p.state.Targets[0], &p.state.Targets[1], &p.state.Targets[2])
		if err := p.save(); err != nil {
			t.Fatal(err)
		}
		d, s := p.state.Targets[0], p.state.Targets[2]
		if s.DownloadTargetID != "" != c.search || d.WatchTargetID != "" != c.watched || d.WatchPath != "" != c.watched || d.Mapping != nil != c.checked {
			t.Errorf("%s: %q %q %v", name, s.DownloadTargetID, d.WatchTargetID, d.Mapping)
		}
		// Only the download location is known to the App.
		if d.Synced != c.watched || !s.Synced {
			t.Errorf("%s: synced %v %v", name, d.Synced, s.Synced)
		}
	}
}

func TestOfflineServerKeepsRelations(t *testing.T) {
	p := relatedPlatform(t)
	for _, i := range []int{0, 2} {
		p.state.Targets[i].Categories, p.state.Targets[i].Port = nil, freePort(t)
	}
	// The new ports belong to the compared address.
	p.state.Targets[0].Mapping.Subject = mappingSubject(p.state.Targets[0], p.state.Targets[1])
	p.refreshCategories(t.Context())
	if err := p.change("d", "Renamed", "mcp", "127.0.0.1", freePort(t), false, false); err != nil {
		t.Fatal(err)
	}
	if d := p.state.Targets[0]; p.state.Targets[2].DownloadTargetID != "d" || d.WatchTargetID != "w" || d.WatchPath != "movie/Downloads" {
		t.Fatalf("%+v", p.state.Targets)
	}
}

func TestRelationsSurviveEnvironmentSwitchAndRestart(t *testing.T) {
	p := relatedPlatform(t)
	p.state.Targets[1].SourceDescriptor = obj{"schemaVersion": 1, "kind": "smb", "application": obj{"scheme": "smb"}}
	p.state.Targets[0].Mapping.Subject = mappingSubject(p.state.Targets[0], p.state.Targets[1])
	complete := func(step string, p *connectorPlatform) {
		t.Helper()
		if len(p.state.Targets) != 3 {
			t.Fatal(step, p.state.Targets)
		}
		d, w, s := p.state.Targets[0], p.state.Targets[1], p.state.Targets[2]
		if d.WatchTargetID != w.ID || d.WatchPath != "movie/Downloads" || s.DownloadTargetID != d.ID || d.Mapping == nil || d.Mapping.State != "passed" {
			t.Fatalf("%s: %+v", step, p.state.Targets)
		}
	}
	switchTo := func(environment string) {
		t.Helper()
		if err := p.switchEnvironment(environment); err != nil {
			t.Fatal(err)
		}
	}
	switchTo(platformTest)
	if p.state.Targets[0].ID == "d" {
		t.Fatal("identities were not replaced")
	}
	complete("first switch", p)
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	complete("saved", p)
	switchTo(platformProduction)
	complete("back", p)
	if p.state.Targets[0].ID != "d" {
		t.Fatal(p.state.Targets[0].ID)
	}
	switchTo(platformTest)
	complete("existing state", p)
	again, err := newConnectorPlatform(p.store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	if err := again.save(); err != nil {
		t.Fatal(err)
	}
	complete("restart", again)
	if err := again.unbind(t.Context()); err != nil {
		t.Fatal(err)
	}
	complete("unbound", again)
}
