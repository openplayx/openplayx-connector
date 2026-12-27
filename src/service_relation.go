package main

// Which services work together: a search service hands over to a download
// service, and a download service writes into a folder that a file service
// shares. The second relation is published to the App (addServiceMetadata);
// the first one is known only to this Connector.
import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
)

const (
	mappingLimit         = 20 * time.Second
	mappingDownloadLimit = 10 * time.Second
	mappingSamples       = 8
)

// mappingReport is the result of comparing finished downloads with the watch
// service. It is saved with the service and never changed afterwards.
type mappingReport struct {
	State string    `json:"state"`
	At    time.Time `json:"at"`
	Code  string    `json:"code"`
	// Side tells which service a connection code is about: download or watch.
	Side string `json:"side,omitempty"`
	// Sample is the name of the compared file, without its folder.
	Sample        string `json:"sample"`
	DownloadBytes int64  `json:"downloadBytes"`
	WatchBytes    int64  `json:"watchBytes"`
	// Subject identifies the addresses, accounts and folder that were compared.
	Subject string `json:"subject,omitempty"`
}

// mappingSubject holds no password: the report is shown in the manager page.
func mappingSubject(download, watch platformTarget) string {
	side := func(t platformTarget) []any {
		return []any{t.Type, t.Host, t.Port, t.Username, t.Domain, t.SourceDescriptor}
	}
	return platformHash([]any{side(download), side(watch), download.WatchPath})
}

// relates is also true while the purpose is not known: a server that is
// offline, or whose address just changed, is not identified yet.
func (t platformTarget) relates(category string) bool {
	known := t.categories()
	return t.Type == "mcp" && (len(known) == 0 || slices.Contains(known, category))
}

// tidyRelations drops relations whose other side was removed or is known to be
// for something else now. save calls it; caller holds p.mu.
func (p *connectorPlatform) tidyRelations() {
	known := map[string]platformTarget{}
	for _, t := range p.state.Targets {
		if !t.Deleted {
			known[t.ID] = t
		}
	}
	for i := range p.state.Targets {
		t := &p.state.Targets[i]
		if t.DownloadTargetID != "" {
			if download, ok := known[t.DownloadTargetID]; !ok || !t.relates("search") || !download.relates("download") {
				t.DownloadTargetID = ""
			}
		}
		watch, ok := known[t.WatchTargetID]
		if t.WatchTargetID != "" && (!ok || t.Type != "mcp" || !fileService(watch.Type)) {
			t.WatchTargetID, t.WatchPath = "", ""
			t.Synced = false // the App uses it as the download location
		}
		if t.Mapping != nil && (t.WatchTargetID == "" || t.Mapping.Subject != mappingSubject(*t, watch)) {
			t.Mapping = nil
		}
	}
}

func (p *connectorPlatform) relateSearch(id, downloadID string) error {
	search, ok := p.target(id)
	if !ok {
		return errors.New("service_not_found")
	}
	if downloadID != "" {
		if !search.relates("search") {
			return errors.New("invalid_search_service")
		}
		if download, ok := p.target(downloadID); !ok || id == downloadID || !download.relates("download") {
			return errors.New("invalid_download_service")
		}
	}
	return p.updateTarget(id, func(t *platformTarget) error {
		t.DownloadTargetID = downloadID
		return nil
	})
}

func (p *connectorPlatform) relateWatch(id string, data obj) error {
	target, ok := p.target(id)
	if !ok {
		return errors.New("service_not_found")
	}
	metadata, err := metadataFromRequest(obj{"watchTargetId": data["watchTargetId"], "watchPath": data["watchPath"]})
	if err != nil {
		return err
	}
	if metadata.WatchTargetID != "" && !target.relates("download") {
		return errors.New("invalid_download_service")
	}
	if err := p.checkMetadata(metadata); err != nil {
		return err
	}
	metadata.Categories = target.Categories
	return p.setMetadata(target.Name, metadata)
}

/* ---- Verification ---- */

// verifyMapping compares finished downloads with the watch service and saves
// the result, unless the mapping changed meanwhile.
func (p *connectorPlatform) verifyMapping(ctx context.Context, id string) (*mappingReport, error) {
	download, ok := p.target(id)
	if !ok {
		return nil, errors.New("service_not_found")
	}
	if download.WatchTargetID == "" {
		return nil, errors.New("mapping_missing")
	}
	watch, ok := p.target(download.WatchTargetID)
	if !ok || !fileService(watch.Type) {
		return nil, errors.New("invalid_watch_service")
	}
	report := compareDownloads(ctx, download, watch, p.checks.openFiles)
	report.At, report.Subject = time.Now(), mappingSubject(download, watch)

	p.mu.Lock()
	defer p.mu.Unlock()
	var target *platformTarget
	var current platformTarget
	for i := range p.state.Targets {
		switch t := &p.state.Targets[i]; {
		case t.Deleted:
		case t.ID == download.ID:
			target = t
		case t.ID == watch.ID:
			current = *t
		}
	}
	// The fingerprints include the passwords: a rejected one that was replaced
	// during the check must not be reported.
	if target == nil || target.WatchTargetID != watch.ID || target.WatchPath != download.WatchPath ||
		target.checkFingerprint() != download.checkFingerprint() || current.checkFingerprint() != watch.checkFingerprint() {
		return nil, errors.New("service_changed")
	}
	previous := target.Mapping
	target.Mapping = report
	if err := p.save(); err != nil {
		target.Mapping = previous
		return nil, err
	}
	return report, nil
}

func compareDownloads(ctx context.Context, download, watch platformTarget, open func(context.Context, platformTarget) (fileSession, error)) *mappingReport {
	ctx, cancel := context.WithTimeout(ctx, mappingLimit)
	defer cancel()
	failed := func(side string, err error) *mappingReport {
		return &mappingReport{State: "failed", Code: classifyCheck(err).code, Side: side}
	}
	asking, stop := context.WithTimeout(ctx, mappingDownloadLimit)
	files, err := finishedDownloads(asking, download)
	stop()
	switch {
	case errors.Is(err, errDownloadsUnsupported):
		return &mappingReport{State: "pending", Code: err.Error(), Side: "download"}
	case err != nil:
		report := failed("download", err)
		if report.Code == "auth_failed" && download.Password == "" {
			report.Code = "password_missing"
		}
		return report
	case len(files) == 0:
		return &mappingReport{State: "pending", Code: "no_sample"}
	}
	session, err := open(ctx, watch)
	if err != nil {
		return failed("watch", err)
	}
	defer session.Close()

	// A download may have been moved or deleted since, so one missing file
	// proves nothing while another one matches.
	folder := "/" + download.WatchPath
	var differs, denied, missing *mappingReport
	for _, file := range files {
		report := &mappingReport{State: "failed", Side: "watch", Sample: path.Base(file.path), DownloadBytes: file.bytes}
		entry, err := session.Stat(ctx, path.Join(folder, file.path))
		code := ""
		if err != nil {
			code = classifyCheck(err).code
		}
		switch {
		case code == "not_found" || err == nil && entry.Dir:
			report.Code = "file_not_found"
			missing = cmp.Or(missing, report)
		case code == "access_denied":
			report.Code = code
			denied = cmp.Or(denied, report)
		case err != nil:
			report.Code = code
			return report
		case entry.Bytes != file.bytes:
			report.Code, report.WatchBytes = "size_differs", entry.Bytes
			differs = cmp.Or(differs, report)
		default:
			report.State, report.Side, report.WatchBytes = "passed", "", entry.Bytes
			return report
		}
	}
	if differs == nil && denied == nil {
		// Tell a wrong folder from one that lacks the files.
		if entry, err := session.Stat(ctx, folder); err != nil && classifyCheck(err).code == "not_found" || err == nil && !entry.Dir {
			missing.Code = "not_found"
		}
	}
	return cmp.Or(differs, denied, missing)
}

type finishedFile struct {
	path  string
	bytes int64
}

// plainRelativePath accepts what a download service may name as a file below
// its folder. The value comes from a server: it must not lead out of the
// folder on any of the file services.
func plainRelativePath(value string) bool {
	if value == "" || len(value) > 2048 || strings.Contains(value, "\\") || len(value) > 1 && value[1] == ':' {
		return false
	}
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	for _, part := range strings.Split(value, "/") {
		if !fileName(part) {
			return false
		}
	}
	return true
}

var errDownloadsUnsupported = errors.New("verify_unsupported")

// finishedDownloads asks an OpenPlayX download server (mcp-qbittorrent,
// mcp-yt-dlp) for finished files. Only list_downloads is called, and only if
// the server declares it read-only.
func finishedDownloads(ctx context.Context, t platformTarget) ([]finishedFile, error) {
	if t.adapter() {
		return nil, errDownloadsUnsupported
	}
	result, err := listDownloads(ctx, t)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(result["structuredContent"])
	if result["structuredContent"] == nil {
		if content, _ := result["content"].([]any); len(content) > 0 {
			block, _ := content[0].(map[string]any)
			raw = []byte(stringValue(block["text"]))
		}
	}
	type file struct {
		Path  string `json:"relative_path"`
		Size  int64  `json:"size"`
		Bytes int64  `json:"bytes"`
	}
	type task struct {
		State string `json:"state"`
		Files []file `json:"files"`
	}
	var list struct {
		Items []task `json:"items"` // qBittorrent
		Jobs  []task `json:"jobs"`  // yt-dlp
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil, errors.New("protocol_error")
	}
	if list.Items == nil && list.Jobs == nil {
		return nil, errDownloadsUnsupported
	}
	largest, rest := []finishedFile{}, []finishedFile{}
	for _, task := range append(list.Items, list.Jobs...) {
		// Other states: still loading, being moved or checked, or files lost.
		if task.State != "completed" && task.State != "seeding" {
			continue
		}
		files := []finishedFile{}
		for _, f := range task.Files {
			if size := max(f.Size, f.Bytes); size > 0 && plainRelativePath(f.Path) {
				files = append(files, finishedFile{f.Path, size})
			}
		}
		if len(files) > 0 {
			sortFiles(files)
			largest, rest = append(largest, files[0]), append(rest, files[1:]...)
		}
	}
	// One file of each download first: a deleted one takes all its files along.
	sortFiles(largest)
	sortFiles(rest)
	files := append(largest, rest...)
	return files[:min(len(files), mappingSamples)], nil
}

func sortFiles(files []finishedFile) {
	slices.SortStableFunc(files, func(a, b finishedFile) int { return cmp.Compare(b.bytes, a.bytes) })
}

// listDownloads returns the result of the list_downloads tool.
func listDownloads(ctx context.Context, t platformTarget) (obj, error) {
	paths := mcpProbePaths
	if _, base, _ := t.endpoint(); base != "" {
		paths = []string{base}
	}
	var failed error
	for _, base := range paths {
		result, err := listDownloadsAt(ctx, t, base)
		var absent *notMCP
		if !errors.As(err, &absent) {
			return result, err
		}
		failed = &checkFailure{code: "wrong_service"}
	}
	return nil, failed
}

// notMCP: the path is not an MCP endpoint, another one may be.
type notMCP struct{}

func (*notMCP) Error() string { return "wrong_service" }

func listDownloadsAt(ctx context.Context, t platformTarget, base string) (obj, error) {
	client := checkClient(t)
	session, protocol := "", ""
	send := func(ctx context.Context, method, body string, id int64) (obj, error) {
		req, err := http.NewRequestWithContext(ctx, method, t.baseURL()+base, strings.NewReader(body))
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
	hello, err := send(ctx, "POST", mcpInitialize, 1)
	if err == nil && stringValue(hello["protocolVersion"]) == "" {
		err = errors.New("protocol_error")
	}
	if err != nil {
		if code := classifyCheck(err).code; code == "not_found" || code == "protocol_error" {
			return nil, &notMCP{}
		}
		return nil, err
	}
	protocol = stringValue(hello["protocolVersion"])
	if session != "" {
		defer func() {
			// End the session even when the time is used up.
			ending, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, _ = send(ending, "DELETE", "", 0)
		}()
	}
	if _, err := send(ctx, "POST", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 0); err != nil {
		return nil, err
	}
	arguments, cursor, id := obj(nil), "", int64(2)
	for ; arguments == nil && id < 12; id++ {
		params := obj{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		body, _ := json.Marshal(obj{"jsonrpc": "2.0", "id": id, "method": "tools/list", "params": params})
		listed, err := send(ctx, "POST", string(body), id)
		if err != nil {
			return nil, err
		}
		items, _ := listed["tools"].([]any)
		for _, item := range items {
			tool, _ := item.(map[string]any)
			hints, _ := tool["annotations"].(map[string]any)
			if readOnly, _ := hints["readOnlyHint"].(bool); tool["name"] != "list_downloads" || !readOnly {
				continue
			}
			// yt-dlp can filter; qBittorrent rejects unknown arguments.
			arguments = obj{}
			schema, _ := tool["inputSchema"].(map[string]any)
			properties, _ := schema["properties"].(map[string]any)
			if properties["state"] != nil && properties["limit"] != nil {
				arguments = obj{"state": "completed", "limit": 100}
			}
		}
		if cursor = stringValue(listed["nextCursor"]); cursor == "" {
			break
		}
	}
	if arguments == nil {
		return nil, errDownloadsUnsupported
	}
	body, _ := json.Marshal(obj{"jsonrpc": "2.0", "id": 20, "method": "tools/call", "params": obj{"name": "list_downloads", "arguments": arguments}})
	result, err := send(ctx, "POST", string(body), 20)
	if err != nil {
		return nil, err
	}
	if isError, _ := result["isError"].(bool); isError {
		// The MCP server works, the software behind it does not answer.
		return nil, &checkFailure{code: "service_unavailable"}
	}
	return result, nil
}

/* ---- Routes ---- */

func init() {
	platformAction("POST /api/platform/relations/search", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		downloadID, ok := data["downloadId"].(string)
		if !ok {
			return nil, errors.New("invalid_request")
		}
		return nil, p.relateSearch(stringValue(data["id"]), downloadID)
	})
	platformAction("POST /api/platform/relations/mapping", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		if _, ok := data["watchTargetId"].(string); !ok {
			return nil, errors.New("invalid_request")
		}
		return nil, p.relateWatch(stringValue(data["id"]), data)
	})
	platformQuery("POST /api/platform/relations/verify", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		// The request context ends with the read timeout of the manager.
		report, err := p.verifyMapping(context.WithoutCancel(r.Context()), stringValue(data["id"]))
		if err != nil {
			return nil, err
		}
		return obj{"mapping": report}, nil
	})
}
