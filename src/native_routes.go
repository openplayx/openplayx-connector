package main

// Installed services in the manager page, and their entries in the service
// list of the Space.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

/* ---- Service list ---- */

func (p *connectorPlatform) managedChanged() {
	select {
	case p.managed <- struct{}{}:
	default:
	}
}

func (p *connectorPlatform) watchManaged(ctx context.Context) {
	for {
		if err := p.reconcileManaged(); err != nil {
			fmt.Fprintln(os.Stderr, "installed services:", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-p.managed:
		case <-time.After(time.Minute):
		}
	}
}

// installed returns copies of the services that belong into the list.
func (n *nativeManager) installed() []nativeService {
	result := []nativeService{}
	for _, id := range nativeOrder {
		if s, ok := n.service(id); ok && s.Installed && !s.Removed {
			result = append(result, s)
		}
	}
	return result
}

// reconcileManaged gives every installed service one entry in the service
// list. A new entry stays local until the user shares it.
func (p *connectorPlatform) reconcileManaged() error {
	services := p.native.installed()
	p.mu.Lock()
	defer p.mu.Unlock()
	previous := slices.Clone(p.state.Targets)
	targets, added := []platformTarget{}, false
	for _, t := range p.state.Targets {
		if t.Managed != "" && !t.Deleted && !slices.ContainsFunc(services, func(s nativeService) bool { return s.ID == t.Managed }) {
			p.checks.forget(t.ID)
			if t.ServiceID == "" && t.Registration == nil {
				continue
			}
			t.Deleted, t.Synced = true, false
		}
		targets = append(targets, t)
	}
	for _, s := range services {
		index := slices.IndexFunc(targets, func(t platformTarget) bool { return t.Managed == s.ID && !t.Deleted })
		if index < 0 {
			if len(targets) >= 32 {
				return errors.New("service_limit")
			}
			local := false
			targets = append(targets, platformTarget{ID: tokenURLSafe(16), Name: freeName(targets, nativeSoftwareByID[s.ID].name), Managed: s.ID, Shared: &local})
			index, added = len(targets)-1, true
		}
		t := &targets[index]
		before := *t
		want := nativeSoftwareByID[s.ID].target(s)
		if t.Port != want.Port || t.Password != want.Password || t.Username != want.Username {
			t.connectionChanged()
			p.checks.forget(t.ID)
		}
		t.Type, t.Host, t.Port, t.Username, t.Password, t.SourceDescriptor = want.Type, "127.0.0.1", want.Port, want.Username, want.Password, want.SourceDescriptor
		t.Software, t.Disabled = s.ID, s.Stopped
		if t.adapter() && t.AdapterToken == "" {
			t.AdapterToken = tokenURLSafe(32)
		}
		if platformHash(before) != platformHash(*t) {
			t.Synced = false
		}
	}
	if added {
		relateManaged(targets)
	}
	if platformHash(previous) == platformHash(targets) {
		return nil
	}
	p.state.Targets = targets
	if err := p.save(); err != nil {
		p.state.Targets = previous
		return err
	}
	if added {
		p.recheckCategories()
	}
	return p.reapply()
}

func freeName(targets []platformTarget, base string) string {
	for name, i := base, 2; ; i++ {
		if !slices.ContainsFunc(targets, func(t platformTarget) bool { return !t.Deleted && t.Name == name }) {
			return name
		}
		name = fmt.Sprint(base, " ", i)
	}
}

// relateManaged lets searches hand over to the installed download service.
func relateManaged(targets []platformTarget) {
	find := func(id string) *platformTarget {
		for i := range targets {
			if targets[i].Managed == id && !targets[i].Deleted {
				return &targets[i]
			}
		}
		return nil
	}
	if search, download := find("prowlarr"), find("qbittorrent"); search != nil && download != nil && search.DownloadTargetID == "" {
		search.DownloadTargetID = download.ID
	}
}

/* ---- View ---- */

var nativeKinds = map[string]string{"jellyfin": "media", "qbittorrent": "download", "prowlarr": "search", "yt-dlp": "download"}

func (n *nativeManager) view() obj {
	media := n.mediaFolder()
	n.mu.Lock()
	defer n.mu.Unlock()
	services := []obj{}
	for _, id := range nativeOrder {
		software, u, release := nativeSoftwareByID[id], n.units[id], n.releases[id]
		problem, missing := n.nativeProblem(id)
		view := obj{"id": id, "name": software.name, "kind": nativeKinds[id], "page": software.page, "problem": problem, "missing": missing,
			"latest": release.Version, "size": packagesSize(release.Platforms[n.platform]), "folder": folderFor(id, media), "installed": false, "kept": false}
		if s := n.state.Services[id]; s != nil {
			view["kept"] = s.Removed
			if s.Removed && s.Folder != "" {
				view["folder"] = s.Folder
			}
			if s.Installed && !s.Removed {
				view["installed"], view["version"], view["phase"], view["code"], view["notice"] = true, s.Version, u.phase, u.code, u.notice
				view["folder"], view["port"], view["lan"], view["stopped"], view["update"] = s.Folder, s.Ports["web"], s.LAN, s.Stopped, n.updateAvailable(*s)
				if u.phase == "running" {
					view["since"] = u.since
				}
				if u.phase == "updating" {
					view["loaded"], view["total"] = u.loaded, u.total
				}
			}
		}
		services = append(services, view)
	}
	result := obj{"mediaFolder": media, "container": inContainer(), "platform": n.platform, "bundle": nativeBundle, "services": services}
	if job := n.state.Job; job != nil {
		items := []obj{}
		for _, item := range job.Items {
			view := obj{"id": item.ID, "state": item.State, "code": item.Code, "detail": item.Detail}
			if item.State == "installing" {
				u := n.units[item.ID]
				view["step"], view["loaded"], view["total"] = u.step, u.loaded, u.total
			}
			items = append(items, view)
		}
		result["job"] = obj{"bundle": job.Bundle, "active": !job.finished(), "items": items}
	}
	return result
}

// logText returns the recent output of a service without its credentials.
func (n *nativeManager) logText(id string) (string, error) {
	s, ok := n.service(id)
	if !ok {
		return "", errors.New("service_not_found")
	}
	files, _ := filepath.Glob(filepath.Join(n.serviceDir(id), "logs", "*.log"))
	out := strings.Builder{}
	for _, name := range files {
		file, err := os.Open(name)
		if err != nil {
			continue
		}
		if info, err := file.Stat(); err == nil && info.Size() > 48<<10 {
			_, _ = file.Seek(-48<<10, io.SeekEnd)
		}
		raw, _ := io.ReadAll(io.LimitReader(file, 48<<10))
		file.Close()
		if len(files) > 1 {
			fmt.Fprintf(&out, "=== %s ===\n", filepath.Base(name))
		}
		out.WriteString(strings.ToValidUTF8(string(raw), "?"))
	}
	text := out.String()
	for _, secret := range []string{s.Password, s.Token} {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text, nil
}

// unfinished counts the downloads that removing or stopping would interrupt.
func (p *connectorPlatform) unfinished(ctx context.Context, id string) (int, error) {
	p.mu.Lock()
	index := slices.IndexFunc(p.state.Targets, func(t platformTarget) bool { return t.Managed == id && !t.Deleted })
	target := platformTarget{}
	if index >= 0 {
		target = p.state.Targets[index]
	}
	p.mu.Unlock()
	if index < 0 || nativeKinds[id] != "download" || target.Disabled {
		return 0, nil
	}
	result, err := listDownloads(ctx, target)
	if err != nil {
		return 0, err
	}
	raw, _ := json.Marshal(result["structuredContent"])
	var list struct {
		Items []struct{ State string } `json:"items"`
		Jobs  []struct{ State string } `json:"jobs"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return 0, errors.New("protocol_error")
	}
	count := 0
	for _, task := range append(list.Items, list.Jobs...) {
		if slices.Contains([]string{"queued", "downloading", "stalled", "paused", "checking", "running"}, task.State) {
			count++
		}
	}
	return count, nil
}

/* ---- Routes ---- */

func managedAction(name string, run func(p *connectorPlatform, id string, data obj) error) {
	// These only start something, so they need not wait for other operations.
	platformQuery("POST /api/platform/managed/"+name, func(p *connectorPlatform, _ *http.Request, data obj) (any, error) {
		if err := run(p, stringValue(data["id"]), data); err != nil {
			return nil, err
		}
		return p.native.view(), nil
	})
}

func init() {
	platformQuery("GET /api/platform/managed", func(p *connectorPlatform, _ *http.Request, _ obj) (any, error) { return p.native.view(), nil })
	managedAction("install", func(p *connectorPlatform, _ string, data obj) error {
		request := nativeRequest{folder: stringValue(data["folder"]), locale: stringValue(data["locale"])}
		request.bundle, _ = data["bundle"].(bool)
		items, _ := data["items"].([]any)
		for _, item := range items {
			request.items = append(request.items, stringValue(item))
		}
		p.mu.Lock()
		count := len(p.state.Targets)
		p.mu.Unlock()
		if count+len(request.items) > 32 {
			return errors.New("service_limit")
		}
		return p.native.install(request)
	})
	managedAction("cancel", func(p *connectorPlatform, _ string, _ obj) error { return p.native.cancelInstall() })
	managedAction("retry", func(p *connectorPlatform, id string, _ obj) error { return p.native.retryInstall(id) })
	managedAction("skip", func(p *connectorPlatform, id string, _ obj) error { return p.native.skipInstall(id) })
	managedAction("start", func(p *connectorPlatform, id string, _ obj) error { return p.native.start(id) })
	managedAction("restart", func(p *connectorPlatform, id string, _ obj) error { return p.native.start(id) })
	managedAction("stop", func(p *connectorPlatform, id string, _ obj) error { return p.native.stop(id) })
	managedAction("update", func(p *connectorPlatform, id string, _ obj) error { return p.native.update(id) })
	managedAction("lan", func(p *connectorPlatform, id string, data obj) error {
		lan, ok := data["lan"].(bool)
		if !ok {
			return errors.New("invalid_request")
		}
		return p.native.setLAN(id, lan)
	})
	managedAction("uninstall", func(p *connectorPlatform, id string, data obj) error {
		if confirmed, _ := data["confirm"].(bool); !confirmed {
			return errors.New("invalid_request")
		}
		deleteData, _ := data["deleteData"].(bool)
		return p.native.uninstall(id, deleteData)
	})
	platformQuery("POST /api/platform/managed/activity", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		count, err := p.unfinished(ctx, stringValue(data["id"]))
		return obj{"unfinished": count, "known": err == nil}, nil
	})
	platformQuery("POST /api/platform/managed/logs", func(p *connectorPlatform, _ *http.Request, data obj) (any, error) {
		text, err := p.native.logText(stringValue(data["id"]))
		return obj{"text": text}, err
	})
	platformQuery("POST /api/platform/managed/credentials", func(p *connectorPlatform, _ *http.Request, data obj) (any, error) {
		s, ok := p.native.service(stringValue(data["id"]))
		if !ok || !s.Installed {
			return nil, errors.New("service_not_found")
		}
		result := obj{"token": s.Token}
		if nativeSoftwareByID[s.ID].page {
			result["username"], result["password"] = s.Username, s.Password
		}
		if s.ID == "jellyfin" {
			delete(result, "token") // the password of the account for Apps
		}
		return result, nil
	})
}
