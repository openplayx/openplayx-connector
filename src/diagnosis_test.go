package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	frpclient "github.com/fatedier/frp/client"
	frpserver "github.com/fatedier/frp/server"
)

const (
	testNodeHost = "203.0.113.77"
	testNodeID   = "node-secret-id"
)

// diagnosisPlatform is bound, synced and connected; one shared service works.
func diagnosisPlatform(t *testing.T) (*connectorPlatform, *fakeMedia, string) {
	t.Helper()
	media, server := newMedia(t, "Jellyfin Server")
	p := checkPlatform(t)
	id := addMedia(t, p, server, "right")
	shared := true
	p.state.MachineToken, p.state.ConnectorID, p.state.SpaceID, p.state.NodeID = "machine-token-secret", "connector-secret-id", "space-secret-id", testNodeID
	p.state.SpaceKey = &spaceKey{ID: "key-secret-id", Bytes: []byte("space-key-secret")}
	target := &p.state.Targets[0]
	target.Shared, target.Synced, target.ServiceID, target.SealedSecret = &shared, true, "service-secret-id", obj{"c": "sealed-secret"}
	p.profile = obj{"nodes": []any{obj{"nodeId": testNodeID, "host": testNodeHost, "port": json.Number("443")}},
		"services": []any{obj{"serviceId": "service-secret-id", "connectorId": "connector-secret-id"}}}
	p.lastSync = time.Now()
	p.probe = func(context.Context, string, int) (time.Duration, error) { return 12 * time.Millisecond, nil }
	p.runtime.state = map[string]string{"sing-box": "active", "frpc": "active"}
	b := p.diagnosis()
	t.Cleanup(func() { diagnosisBoards.Delete(p) })
	b.relayLimit, b.syncLimit = 150*time.Millisecond, 150*time.Millisecond
	b.phase = func(_ *frpclient.Service, name string) string {
		if name == "connector-secret-id.service-secret-id" {
			return "running"
		}
		return ""
	}
	return p, media, id
}

func diagnosisSummary(state obj) string {
	out := []string{}
	for _, step := range state["steps"].([]diagnosisStep) {
		text := step.ID + ":" + step.State
		if step.Code != "" {
			text += "(" + step.Code + ")"
		}
		out = append(out, text)
	}
	return strings.Join(out, " ") + " [" + strings.Join(state["fix"].([]string), " ") + "]"
}

func finishDiagnosis(t *testing.T, p *connectorPlatform, id string) obj {
	t.Helper()
	if _, err := p.diagnose(id); err != nil {
		t.Fatal(err)
	}
	var state obj
	waitFor(t, "diagnosis result", func() bool { state = p.diagnosisState(); return state["state"] == "done" })
	return state
}

func TestDiagnosisStages(t *testing.T) {
	const ok, open = "local:passed auth:passed ", " [open_app]"
	const good = "relay:passed space:passed "
	share := func(p *connectorPlatform, value bool) { p.state.Targets[0].Shared = &value }
	phase := func(value string) func(*connectorPlatform) {
		return func(p *connectorPlatform) {
			p.diagnosis().phase = func(*frpclient.Service, string) string { return value }
		}
	}
	probe := func(err error) func(*connectorPlatform) {
		return func(p *connectorPlatform) {
			p.probe = func(context.Context, string, int) (time.Duration, error) { return 0, err }
		}
	}
	fault := func(value string) func(*connectorPlatform) {
		return func(p *connectorPlatform) { p.fault = value }
	}
	for name, test := range map[string]struct {
		change func(p *connectorPlatform)
		want   string
	}{
		"not verified": {func(*connectorPlatform) {}, ok + good + "app:pending(waiting_app)" + open},
		"verified": {func(p *connectorPlatform) { p.state.Targets[0].Remote = &remoteAccess{At: time.Now()} },
			ok + good + "app:passed []"},
		"wrong password": {func(p *connectorPlatform) { p.state.Targets[0].Password = "wrong" },
			"local:passed auth:failed(auth_failed) " + good + "app:skipped(earlier_failed) [enter_password]"},
		"service down": {func(p *connectorPlatform) { p.state.Targets[0].Port = 1 },
			"local:failed(connect_failed) auth:skipped(not_reached) " + good + "app:skipped(earlier_failed) [check_device_on edit_service]"},
		"no account": {func(p *connectorPlatform) {
			p.state.Targets[0].Username, p.state.Targets[0].Password, p.state.SpaceKey = "", "", nil
		}, "local:passed auth:skipped(no_account) " + good + "app:pending(waiting_app)" + open},
		"not bound": {func(p *connectorPlatform) { p.state.MachineToken, p.profile = "", nil },
			ok + "relay:skipped(not_bound) space:failed(not_bound) app:skipped(not_bound) [bind_space]"},
		"disabled": {func(p *connectorPlatform) { p.state.Targets[0].Disabled = true },
			ok + "relay:passed space:failed(disabled) app:skipped(disabled) [enable_service]"},
		"not shared": {func(p *connectorPlatform) { share(p, false) },
			ok + "relay:passed space:failed(not_shared) app:skipped(not_shared) [share_service]"},
		"rejected": {func(p *connectorPlatform) {
			p.fault, p.runtime.state = "unauthorized", map[string]string{"sing-box": "inactive", "frpc": "inactive"}
		}, ok + "relay:skipped(connector_rejected) space:failed(connector_rejected) app:skipped(earlier_failed) [rebind_space]"},
		"platform down": {fault("platform_unavailable"),
			ok + "relay:passed space:failed(platform_unavailable) app:skipped(earlier_failed) [check_internet retry_sync]"},
		"never configured": {func(p *connectorPlatform) { p.profile, p.fault = nil, "platform_unavailable" },
			ok + "relay:skipped(config_missing) space:failed(platform_unavailable) app:skipped(earlier_failed) [check_internet retry_sync]"},
		"first sync": {func(p *connectorPlatform) { p.profile, p.lastSync = nil, time.Time{} },
			ok + "relay:pending(sync_pending) space:pending(sync_pending) app:pending(waiting_app) [retry_sync]"},
		"sync error": {fault("open /home/private/platform.json: denied"),
			ok + "relay:passed space:failed(sync_failed) app:skipped(earlier_failed) [retry_sync]"},
		"unmapped": {func(p *connectorPlatform) { p.profile["services"] = []any{} },
			ok + "relay:passed space:pending(sync_pending) app:pending(waiting_app) [retry_sync]"},
		"no key": {func(p *connectorPlatform) { p.state.SpaceKey = nil },
			ok + "relay:passed space:failed(space_key_missing) app:skipped(earlier_failed) [request_space_key]"},
		"no node": {func(p *connectorPlatform) { p.state.NodeID = "gone" },
			ok + "relay:failed(no_relay_node) space:passed app:skipped(earlier_failed) [retry_sync]"},
		"apply failed": {fault("connector_start_failed"),
			ok + "relay:failed(relay_start_failed) space:passed app:skipped(earlier_failed) [restart_connector]"},
		"stopped": {func(p *connectorPlatform) { p.runtime.state["frpc"] = "inactive" },
			ok + "relay:failed(relay_not_running) space:passed app:skipped(earlier_failed) [restart_connector]"},
		"relay timeout": {probe(context.DeadlineExceeded),
			ok + "relay:failed(relay_timeout) space:passed app:skipped(earlier_failed) [check_internet allow_relay]"},
		"relay refused": {probe(&net.OpError{Op: "dial", Err: errors.New("refused")}),
			ok + "relay:failed(relay_unreachable) space:passed app:skipped(earlier_failed) [check_internet allow_relay]"},
		"started but not connected": {phase("wait start"),
			ok + "relay:failed(relay_not_connected) space:passed app:skipped(earlier_failed) [check_internet allow_relay restart_connector]"},
		"mapping refused": {phase("start error"),
			ok + "relay:failed(relay_refused) space:passed app:skipped(earlier_failed) [retry_sync]"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _, id := diagnosisPlatform(t)
			test.change(p)
			if got := diagnosisSummary(finishDiagnosis(t, p, id)); got != test.want {
				t.Fatalf("got  %s\nwant %s", got, test.want)
			}
		})
	}
}

// Every code a page can get is documented by an action or listed as a skip.
func TestDiagnosisCodesHaveActions(t *testing.T) {
	for code := range checkCodes {
		if len(diagnosisFixes[code]) == 0 {
			t.Error(code)
		}
	}
}

func TestDiagnosisTunnelNameIsTheOneOfFRP(t *testing.T) {
	profile, node, targets := platformFixture()
	plan, _, _, err := platformPlan(profile, node, targets)
	if err != nil {
		t.Fatal(err)
	}
	_, proxies, err := frpClientConfig(plan.FRP)
	if err != nil {
		t.Fatal(err)
	}
	p := checkPlatform(t)
	p.profile, p.state.Targets, p.state.ConnectorID = profile, targets, stringValue(profile["connectorId"])
	if f := p.diagnosisFacts(targets[0].ID); f.ownTunnel != proxies[0].GetBaseConfig().Name {
		t.Fatal(f.ownTunnel, proxies[0].GetBaseConfig().Name)
	}
}

// frpc started without a Relay must not look connected.
func TestDiagnosisTunnelPhaseOfRealClient(t *testing.T) {
	number, remote := freePort(t), freePort(t)
	common, proxies, err := frpClientConfig([]byte(fmt.Sprintf(`{"serverAddr":"127.0.0.1","serverPort":%d,"user":"c","loginFailExit":false,
		"auth":{"method":"token","token":"t"},"proxies":[{"name":"s","type":"tcp","localIP":"127.0.0.1","localPort":1,"remotePort":%d}]}`, number, remote)))
	if err != nil {
		t.Fatal(err)
	}
	initializeFRPLogging("error")
	client, err := frpclient.NewService(frpclient.ServiceOptions{Common: common, ProxyCfgs: proxies})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = client.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	time.Sleep(100 * time.Millisecond)
	if phase := tunnelPhase(client, "c.s"); phase != "" {
		t.Fatal(phase)
	}
	config, err := frpServerConfig([]byte(fmt.Sprintf(`{"bindAddr":"127.0.0.1","proxyBindAddr":"127.0.0.1","bindPort":%d,"auth":{"method":"token","token":"t"}}`, number)))
	if err != nil {
		t.Fatal(err)
	}
	relay, err := frpserver.NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	relayCtx, stop := context.WithCancel(context.Background())
	go relay.Run(relayCtx)
	defer func() { relay.Close(); stop() }()
	for deadline := time.Now().Add(20 * time.Second); tunnelPhase(client, "c.s") != "running"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("phase ", tunnelPhase(client, "c.s"))
		}
	}
}

func TestDiagnosisFollowsTheApp(t *testing.T) {
	p, _, id := diagnosisPlatform(t)
	finishDiagnosis(t, p, id)
	p.remoteAccessed(id)
	state := p.diagnosisState()
	app := state["steps"].([]diagnosisStep)[4]
	if app.State != "passed" || app.At == nil {
		t.Fatal(app)
	}
	raw, _ := json.Marshal(state)
	if !strings.Contains(string(raw), `"fix":[]`) || !strings.Contains(string(raw), `"at":"20`) {
		t.Fatal(string(raw))
	}
	// Evidence that was withdrawn no longer counts.
	p.mu.Lock()
	p.state.Targets[0].Remote = nil
	p.mu.Unlock()
	if app = p.diagnosisState()["steps"].([]diagnosisStep)[4]; app.State != "pending" {
		t.Fatal(app)
	}
	// A result about the previous account is forgotten, and so is a removed service.
	changePassword(t, p, id, "wrong")
	if state = p.diagnosisState(); state["state"] != "idle" {
		t.Fatal(state)
	}
	finishDiagnosis(t, p, id)
	p.mu.Lock()
	p.state.Targets[0].Deleted = true
	p.mu.Unlock()
	if state = p.diagnosisState(); state["state"] != "idle" {
		t.Fatal(state)
	}
	if _, err := p.diagnose(id); err == nil || err.Error() != "service_not_found" {
		t.Fatal(err)
	}
}

func TestDiagnosisWaitsForTheSyncOfANewShare(t *testing.T) {
	p, _, id := diagnosisPlatform(t)
	p.diagnosis().syncLimit = 3 * time.Second
	p.state.Targets[0].Synced = false
	if _, err := p.diagnose(id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	p.mu.Lock()
	p.state.Targets[0].Synced = true
	p.mu.Unlock()
	if got := diagnosisSummary(finishDiagnosis(t, p, id)); !strings.Contains(got, "space:passed") {
		t.Fatal(got)
	}
}

func TestDiagnosisSignsInOnce(t *testing.T) {
	p, media, id := diagnosisPlatform(t)
	media.block = make(chan struct{})
	checked := make(chan struct{})
	go func() { _, _ = p.checkSaved(context.Background(), id, true); close(checked) }()
	waitFor(t, "sign-in", func() bool { return media.logins.Load() == 1 })
	var wait sync.WaitGroup
	for range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if state, err := p.diagnose(id); err != nil || state["state"] != "running" {
				t.Error(state, err)
			}
		}()
	}
	wait.Wait()
	first := p.diagnosisState()["startedAt"]
	if state, _ := p.diagnose(id); state["startedAt"] != first {
		t.Fatal("a second request started a new run")
	}
	close(media.block)
	<-checked
	finishDiagnosis(t, p, id)
	if media.logins.Load() != 1 {
		t.Fatal("signed in again", media.logins.Load())
	}
	// A recent sign-in is reused; a rejected one is repeated on request.
	finishDiagnosis(t, p, id)
	if media.logins.Load() != 1 {
		t.Fatal(media.logins.Load())
	}
	changePassword(t, p, id, "wrong")
	finishDiagnosis(t, p, id)
	finishDiagnosis(t, p, id)
	if media.logins.Load() != 3 {
		t.Fatal(media.logins.Load())
	}
}

func TestDiagnosisOfAnotherServiceReplaces(t *testing.T) {
	p, _, id := diagnosisPlatform(t)
	if err := p.add("Other", "other_tcp", "127.0.0.1", 1); err != nil {
		t.Fatal(err)
	}
	other := p.state.Targets[1].ID
	entered := make(chan struct{})
	var ended atomic.Bool
	p.diagnosis().relayLimit = 10 * time.Second
	var calls atomic.Int32
	p.probe = func(ctx context.Context, _ string, _ int) (time.Duration, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			ended.Store(true)
			return 0, ctx.Err()
		}
		return time.Millisecond, nil
	}
	if _, err := p.diagnose(id); err != nil {
		t.Fatal(err)
	}
	<-entered
	state := finishDiagnosis(t, p, other)
	waitFor(t, "cancelled probe", ended.Load)
	if state["serviceId"] != other || p.diagnosisState()["serviceId"] != other {
		t.Fatal(state)
	}
}

// A sync holds the lock while it waits for the platform.
func TestDiagnosisDoesNotDependOnTheLock(t *testing.T) {
	p, media, id := diagnosisPlatform(t)
	media.block = make(chan struct{})
	b := p.diagnosis()
	b.limit = 400 * time.Millisecond
	if _, err := p.diagnose(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "sign-in", func() bool { return media.logins.Load() == 1 })
	p.mu.Lock()
	close(media.block)
	var state obj
	waitFor(t, "result", func() bool { state = p.diagnosisState(); return state["state"] == "done" })
	report := p.diagnosisReport(context.Background())
	p.mu.Unlock()
	if got := diagnosisSummary(state); !strings.HasPrefix(got, "local:pending(connector_busy) auth:skipped(not_reached) relay:passed space:passed") {
		t.Fatal(got)
	}
	if !strings.Contains(report, "connector_busy") {
		t.Fatal(report)
	}
}

func TestDiagnosisReportIsClean(t *testing.T) {
	p, _, id := diagnosisPlatform(t)
	target := &p.state.Targets[0]
	target.Name, target.Domain, target.Software = "Family Films", "private-domain", "private-software"
	target.Remote = &remoteAccess{At: time.Now()}
	p.state.ConnectorName, p.state.UserID = "Cellar NAS", "user-secret-id"
	p.fault = "open /home/private/platform.json: denied"
	target.HostKey = "SHA256:fingerprint"
	secrets := []string{id, target.Name, target.Host, target.Username + " ", "right", "machine-token", "secret", "private", "Cellar", "/home", testNodeHost, "SHA256", "127.0.0.1", "10.11.0"}
	check := func(want ...string) {
		t.Helper()
		report := p.diagnosisReport(context.Background())
		for _, secret := range secrets {
			if strings.Contains(report, secret) {
				t.Errorf("report contains %q:\n%s", secret, report)
			}
		}
		for _, text := range want {
			if !strings.Contains(report, text) {
				t.Errorf("report lacks %q:\n%s", text, report)
			}
		}
	}
	check("diagnosis: idle")
	finishDiagnosis(t, p, id)
	check("diagnosis: done", "jellyfin", "sync_failed", "(12 ms)", "last read", "software:      other")
	// Whatever a stage says, only known values are printed.
	b := p.diagnosis()
	b.mu.Lock()
	b.run.steps[0].Code, b.run.steps[0].Detail = "secret code", "private detail"
	b.mu.Unlock()
	check("local  passed", "other")
}

func TestDiagnosisRoutes(t *testing.T) {
	p, _, id := diagnosisPlatform(t)
	call := func(pattern string, data obj) (string, error) {
		route := platformRoutes[pattern]
		if route.handle == nil || !route.concurrent {
			t.Fatal(pattern)
		}
		result, err := route.handle(p, httptest.NewRequest("GET", "/", nil), data)
		raw, _ := json.Marshal(result)
		return string(raw), err
	}
	if got, err := call("GET /api/platform/diagnose", nil); err != nil || got != `{"finishedAt":null,"fix":[],"serviceId":"","startedAt":null,"state":"idle","steps":[]}` {
		t.Fatal(got, err)
	}
	if got, err := call("POST /api/platform/diagnose", obj{"id": id}); err != nil || !strings.Contains(got, `{"id":"auth","state":"waiting","code":"","detail":"","durationMs":0,"at":null}`) {
		t.Fatal(got, err)
	}
	finishDiagnosis(t, p, id)
	if got, err := call("GET /api/platform/diagnose/report", nil); err != nil || !strings.HasPrefix(got, `{"text":"OpenPlayX Connector diagnosis`) {
		t.Fatal(got, err)
	}
}
