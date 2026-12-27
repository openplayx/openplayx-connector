package main

import (
	"errors"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

// platformRoute is one manager operation below /api/platform. Features
// register their own routes from an init function in their file.
type platformRoute struct {
	handle func(p *connectorPlatform, r *http.Request, data obj) (any, error)
	// concurrent operations change no configuration (checks, browsing), so a
	// slow one does not hold up the rest of the page.
	concurrent bool
}

var platformRoutes = map[string]platformRoute{}

// platformAction registers a serialized operation. A nil reply answers with
// the whole platform view.
func platformAction(pattern string, handle func(p *connectorPlatform, r *http.Request, data obj) (any, error)) {
	platformRoutes[pattern] = platformRoute{handle: handle}
}

func platformQuery(pattern string, handle func(p *connectorPlatform, r *http.Request, data obj) (any, error)) {
	platformRoutes[pattern] = platformRoute{handle: handle, concurrent: true}
}

// errorCode matches errors the pages have their own text for (codes.<code>).
var errorCode = regexp.MustCompile(`^[a-z][a-z0-9_]{2,47}$`)

func platformError(err error) error {
	code := err.Error()
	if !errorCode.MatchString(code) {
		code = "platformFailed"
	}
	return cfgErr(code, "平台操作未完成："+err.Error(), 400)
}

func (m *ManagerServer) platformRoute(w http.ResponseWriter, r *http.Request, p *connectorPlatform, route platformRoute, data obj) error {
	result, err := route.handle(p, r, data)
	if err != nil {
		var configError *ConfigError
		if errors.As(err, &configError) {
			return err
		}
		return platformError(err)
	}
	if result == nil {
		result = p.view()
	}
	m.reply(w, 200, result, nil)
	return nil
}

func init() {
	platformAction("POST /api/platform/services/share", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		shared, ok := data["shared"].(bool)
		if !ok {
			return nil, errors.New("invalid_request")
		}
		return nil, p.share(stringValue(data["id"]), shared)
	})
}

// target returns a copy of a saved service.
func (p *connectorPlatform) target(id string) (platformTarget, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range p.state.Targets {
		if t.ID == id && !t.Deleted {
			return t, true
		}
	}
	return platformTarget{}, false
}

// updateTarget changes one saved service and applies it to the running
// transport. A change the App sees also needs target.Synced = false.
func (p *connectorPlatform) updateTarget(id string, change func(*platformTarget) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, target := range p.state.Targets {
		if target.ID != id || target.Deleted {
			continue
		}
		if err := change(&target); err != nil {
			return err
		}
		previous := p.state.Targets[i]
		p.state.Targets[i] = target
		if err := p.save(); err != nil {
			p.state.Targets[i] = previous
			return err
		}
		return p.reapply()
	}
	return errors.New("service_not_found")
}

// reapply updates the running mappings. Caller holds p.mu.
func (p *connectorPlatform) reapply() error {
	if p.profile == nil {
		return nil
	}
	if err := p.applyProfile(p.profile); err != nil {
		// Never keep a withdrawn mapping when the update fails.
		_ = p.runtime.Stop()
		p.baseHash, p.planHash, p.fault = "", "", "service_update_failed"
	}
	return nil
}

// share publishes a service to the Space or withdraws it. The mapping stops
// at once; the registration is removed by the next sync.
func (p *connectorPlatform) share(id string, shared bool) error {
	return p.updateTarget(id, func(t *platformTarget) error {
		t.Shared = &shared
		t.Synced = false
		if !shared {
			t.Remote = nil
		}
		return nil
	})
}

// setOptions stores the fields the service form sends beside the address and
// account. A new service is shared only when the request says so.
func (p *connectorPlatform) setOptions(name string, data obj, created bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.state.Targets {
		t := &p.state.Targets[i]
		if t.Deleted || t.Name != name {
			continue
		}
		if created {
			shared, _ := data["shared"].(bool)
			t.Shared = &shared
		}
		if software, ok := data["software"].(string); ok {
			t.Software = cleanSoftware(software)
		}
		if fingerprint, ok := data["hostKey"].(string); ok && t.Type == "sftp" && len(fingerprint) <= 128 {
			t.HostKey = fingerprint
		}
		if t.adapter() && t.AdapterToken == "" {
			t.AdapterToken = tokenURLSafe(32)
		}
		return p.save()
	}
	return errors.New("service_not_found")
}

func cleanSoftware(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) > 32 || strings.Trim(value, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return ""
	}
	return value
}

// adapter reports software this Connector translates to MCP itself.
func (t platformTarget) adapter() bool {
	return t.Type == "mcp" && (t.Software == "jackett" || t.Software == "prowlarr")
}

// publishedSecret is the credential the App needs. An adapter's API key never
// leaves this machine.
func (t platformTarget) publishedSecret() string {
	if t.adapter() {
		return t.AdapterToken
	}
	return t.Password
}

// connectionChanged drops what was proven about the previous address or account.
func (t *platformTarget) connectionChanged() { t.Mapping, t.Remote = nil, nil }

// forgetMappings drops the checks that used the given service. Caller holds p.mu.
func (p *connectorPlatform) forgetMappings(id string) {
	p.checks.forget(id)
	for i := range p.state.Targets {
		if p.state.Targets[i].WatchTargetID == id {
			p.state.Targets[i].Mapping = nil
		}
	}
}

// remoteAccess is evidence of a real remote read, seen by the gateway.
type remoteAccess struct {
	At time.Time `json:"at"`
}

// remoteAccessed is called by the gateway when data of a service was returned
// through the Relay. It is saved at most once a minute per service.
func (p *connectorPlatform) remoteAccessed(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.state.Targets {
		t := &p.state.Targets[i]
		if t.ID != id || t.Deleted || t.Disabled || !t.shared() {
			continue
		}
		if t.Remote == nil || time.Since(t.Remote.At) > time.Minute {
			t.Remote = &remoteAccess{At: time.Now()}
			_ = p.save()
		}
		return
	}
}

// managerAssets serves the pages' modules and styles in web/manager.
func managerAssets() {
	entries, err := webAssets.ReadDir("web/manager")
	if err != nil {
		panic(err)
	}
	types := map[string]string{".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8"}
	for _, entry := range entries {
		if kind := types[path.Ext(entry.Name())]; kind != "" {
			staticFiles["/manager/"+entry.Name()] = [2]string{"web/manager/" + entry.Name(), kind}
		}
	}
}

func init() { managerAssets() }
