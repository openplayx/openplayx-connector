package main

// Counts for the tray menu and the overview page. What works locally and what
// a Space device really read are two numbers, never one.
import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
)

func init() {
	platformQuery("GET /api/platform/desktop", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		return p.desktopServices(), nil
	})
	platformQuery("GET /api/platform/startup", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		return p.startupView()
	})
	platformAction("POST /api/platform/startup", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		enabled, ok := data["enabled"].(bool)
		if !ok {
			return nil, errors.New("invalid_request")
		}
		if !p.startupSupported() {
			return nil, errors.New("startup_unsupported")
		}
		if err := setDesktopStartup(enabled); err != nil {
			return nil, errors.New("startup_failed") // the cause names local paths
		}
		return p.startupView()
	})
}

// desktopServices counts enabled services: a disabled one is neither expected
// to work here nor reachable from outside.
func (p *connectorPlatform) desktopServices() obj {
	p.mu.Lock()
	defer p.mu.Unlock()
	available, total, verified, shared := 0, 0, 0, 0
	services := []obj{}
	for _, t := range p.state.Targets {
		if t.Deleted {
			continue
		}
		check := checkState(p.checks.view(t.ID))
		view := obj{"id": t.ID, "name": t.Name, "type": t.Type, "software": t.Software, "disabled": t.Disabled, "shared": t.shared(), "check": nil, "remote": nil}
		if check != "" {
			view["check"] = check
		}
		if t.Remote != nil {
			view["remote"] = t.Remote.At
		}
		services = append(services, view)
		if t.Disabled {
			continue
		}
		total++
		if check == "passed" {
			available++
		}
		if t.shared() {
			shared++
			if t.Remote != nil {
				verified++
			}
		}
	}
	return obj{"bound": p.state.MachineToken != "", "localAvailable": available, "localTotal": total, "remoteVerified": verified, "sharedTotal": shared, "services": services}
}

// checkState reads the state of a check as the page receives it.
func checkState(check any) string {
	var view struct {
		State string `json:"state"`
	}
	raw, err := json.Marshal(check)
	if err != nil || json.Unmarshal(raw, &view) != nil {
		return ""
	}
	return view.State
}

// desktopCounts are the menu lines "available here" and "used remotely". They
// are empty without services or when the state is not known.
func desktopCounts(status obj) (local, remote string) {
	count := func(key string) int {
		number, _ := status[key].(float64) // decoded from the control reply
		return int(number)
	}
	if total := count("localTotal"); total > 0 {
		local = fmt.Sprintf(desktopText("Available locally: %d/%d", "本地可用：%d/%d"), count("localAvailable"), total)
	}
	if total := count("sharedTotal"); total > 0 {
		remote = fmt.Sprintf(desktopText("Verified remotely: %d/%d", "远程已验证：%d/%d"), count("remoteVerified"), total)
	}
	return local, remote
}

func desktopQuitQuestion() string {
	return desktopText("Quit Connector? Shared services cannot be reached remotely until it runs again.", "退出 Connector？重新启动之前，已共享的服务无法从外部访问。")
}

// desktopStore is the state directory of the desktop instance running in this
// process. Only that instance is started by the login entry; a server or
// container installation has its own service manager.
var desktopStore atomic.Pointer[Store]

func (p *connectorPlatform) startupSupported() bool {
	return desktopStore.Load() == p.store && desktopStartupSupported()
}

func (p *connectorPlatform) startupView() (any, error) {
	if !p.startupSupported() {
		return obj{"supported": false, "enabled": false}, nil
	}
	enabled, err := desktopStartupEnabled()
	if err != nil {
		return nil, errors.New("startup_failed")
	}
	return obj{"supported": true, "enabled": enabled}, nil
}
