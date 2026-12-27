package main

// Diagnosis follows one service from this machine to the App in five stages.
// Each stage reports only what it saw itself: a local result never counts as
// remote access, and only a read by a Space device passes the last stage.
import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	frpclient "github.com/fatedier/frp/client"
	frpproxy "github.com/fatedier/frp/client/proxy"
)

type diagnosisStep struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	Code       string `json:"code"`
	Detail     string `json:"detail"`
	DurationMS int64  `json:"durationMs"`
	// When the App last read from the service; only in the app stage.
	At *time.Time `json:"at"`
}

type diagnosisRun struct {
	id, fingerprint string
	started         time.Time
	finished        *time.Time
	steps           []diagnosisStep
	cancel          context.CancelFunc
	// The last known facts, for a report while a sync holds the lock.
	facts diagnosisFacts
}

// diagnosisBoard keeps the latest diagnosis in memory. Its lock is never held
// together with connectorPlatform.mu.
type diagnosisBoard struct {
	mu  sync.Mutex
	run *diagnosisRun

	// Limits of a whole run, of the relay stage, and of waiting for a sync.
	limit, relayLimit, syncLimit time.Duration
	// A sign-in this recent is not repeated.
	signInFresh time.Duration
	phase       func(client *frpclient.Service, name string) string
}

var diagnosisBoards sync.Map // *connectorPlatform -> *diagnosisBoard

func (p *connectorPlatform) diagnosis() *diagnosisBoard {
	if board, ok := diagnosisBoards.Load(p); ok {
		return board.(*diagnosisBoard)
	}
	board, _ := diagnosisBoards.LoadOrStore(p, &diagnosisBoard{limit: 25 * time.Second, relayLimit: 6 * time.Second,
		syncLimit: 8 * time.Second, signInFresh: time.Minute, phase: tunnelPhase})
	return board.(*diagnosisBoard)
}

/* ---- What the platform knows ---- */

// diagnosisFacts is a copy of everything the stages look at, so that none of
// them waits for the network while holding a lock.
type diagnosisFacts struct {
	found       bool // the service exists
	target      platformTarget
	environment string
	bound       bool
	spaceKey    bool
	fault       string
	lastSync    time.Time
	profile     bool
	nodes       int
	nodeHost    string
	nodePort    int
	nodeListed  bool
	// mapped: the platform assigned this service a port on the Relay.
	mapped     bool
	tunnels    []string // frpc proxies of all published services
	ownTunnel  string
	components map[string]string
	client     *frpclient.Service
}

// Caller holds p.mu.
func (p *connectorPlatform) diagnosisFacts(id string) diagnosisFacts {
	f := diagnosisFacts{environment: p.environment, bound: p.state.MachineToken != "", spaceKey: p.state.SpaceKey != nil,
		fault: p.fault, lastSync: p.lastSync, profile: p.profile != nil}
	nodes := profileNodes(p.profile)
	f.nodes = len(nodes)
	for _, node := range nodes {
		if stringValue(node["nodeId"]) == p.state.NodeID {
			f.nodeHost, f.nodePort, f.nodeListed = nodeAddress(node)
		}
	}
	published := map[string]bool{}
	services, _ := p.profile["services"].([]any)
	for _, item := range services {
		if service, _ := item.(map[string]any); service["connectorId"] == p.state.ConnectorID {
			published[stringValue(service["serviceId"])] = true
		}
	}
	for _, t := range p.state.Targets {
		if t.Deleted {
			continue
		}
		mapped := t.ServiceID != "" && published[t.ServiceID] && !t.Disabled && t.shared()
		name := p.state.ConnectorID + "." + t.ServiceID // as frp names it
		if mapped {
			f.tunnels = append(f.tunnels, name)
		}
		if t.ID == id {
			f.found, f.target, f.mapped = true, t, mapped
			if mapped {
				f.ownTunnel = name
			}
		}
	}
	p.runtime.mu.Lock()
	defer p.runtime.mu.Unlock()
	f.components, f.client = p.runtime.componentsLocked(), p.runtime.frpc
	return f
}

// awaitFacts reads the facts unless a sync, which holds the lock while it
// talks to the platform, takes longer than ctx.
func (p *connectorPlatform) awaitFacts(ctx context.Context, id string) (diagnosisFacts, bool) {
	for {
		if p.mu.TryLock() {
			f := p.diagnosisFacts(id)
			p.mu.Unlock()
			return f, true
		}
		if !pause(ctx, 10*time.Millisecond) {
			return diagnosisFacts{}, false
		}
	}
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// fingerprint covers what makes an earlier result worthless.
func (f diagnosisFacts) fingerprint() string {
	return platformHash([]any{f.environment, f.bound, f.target.checkFingerprint(), f.target.Disabled, f.target.shared()})
}

/* ---- Runs ---- */

func (p *connectorPlatform) diagnose(id string) (obj, error) {
	p.mu.Lock()
	facts := p.diagnosisFacts(id)
	p.mu.Unlock()
	if !facts.found {
		return nil, errors.New("service_not_found")
	}
	b := p.diagnosis()
	b.mu.Lock()
	defer b.mu.Unlock()
	fingerprint := facts.fingerprint()
	if b.run != nil && b.run.finished == nil {
		if b.run.id == id && b.run.fingerprint == fingerprint {
			return b.viewLocked(), nil
		}
		b.run.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.limit)
	run := &diagnosisRun{id: id, fingerprint: fingerprint, started: time.Now(), cancel: cancel, facts: facts}
	for _, step := range []string{"local", "auth", "relay", "space", "app"} {
		run.steps = append(run.steps, diagnosisStep{ID: step, State: "waiting"})
	}
	for _, step := range []int{0, 2, 3} {
		run.steps[step].State = "running"
	}
	b.run = run
	go p.runDiagnosis(ctx, b, run, facts)
	return b.viewLocked(), nil
}

// runDiagnosis checks the local side and the remote side independently: a
// service that is down must not hide a broken tunnel.
func (p *connectorPlatform) runDiagnosis(ctx context.Context, b *diagnosisBoard, run *diagnosisRun, facts diagnosisFacts) {
	defer run.cancel()
	var wait sync.WaitGroup
	stage := func(check func() []diagnosisStep) {
		wait.Add(1)
		go func() {
			defer wait.Done()
			begin := time.Now()
			steps := check()
			if len(steps) == 1 {
				steps[0].DurationMS = time.Since(begin).Milliseconds()
			}
			b.record(run, steps...)
		}()
	}
	stage(func() []diagnosisStep { return p.diagnoseLocal(ctx, b, run) })
	stage(func() []diagnosisStep { return []diagnosisStep{p.diagnoseRelay(ctx, b, facts)} })
	stage(func() []diagnosisStep { return []diagnosisStep{p.diagnoseSpace(ctx, b, facts)} })
	wait.Wait()

	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if latest, ok := p.awaitFacts(short, run.id); ok {
		facts = latest
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.run != run {
		return
	}
	if !facts.found || facts.fingerprint() != run.fingerprint {
		b.run = nil
		return
	}
	now := time.Now()
	run.facts, run.finished = facts, &now
	run.steps[4] = appStep(facts, run.steps[:4])
}

func (b *diagnosisBoard) record(run *diagnosisRun, steps ...diagnosisStep) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, step := range steps {
		for i := range run.steps {
			if run.steps[i].ID == step.ID {
				run.steps[i] = step
			}
		}
	}
}

func (b *diagnosisBoard) drop(run *diagnosisRun) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.run == run {
		run.cancel()
		b.run = nil
	}
}

// diagnosisState answers with the current state. A result about a service
// that was changed or removed since is forgotten, and a read by the App since
// then completes the last stage.
func (p *connectorPlatform) diagnosisState() obj {
	b := p.diagnosis()
	b.mu.Lock()
	run := b.run
	b.mu.Unlock()
	if run != nil && p.mu.TryLock() {
		facts := p.diagnosisFacts(run.id)
		p.mu.Unlock()
		if !facts.found || facts.fingerprint() != run.fingerprint {
			b.drop(run)
		} else {
			b.mu.Lock()
			if run.finished != nil {
				run.facts = facts
				run.steps[4] = appStep(facts, run.steps[:4])
			}
			b.mu.Unlock()
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.viewLocked()
}

func (b *diagnosisBoard) viewLocked() obj {
	if b.run == nil {
		return obj{"state": "idle", "serviceId": "", "startedAt": nil, "finishedAt": nil, "steps": []diagnosisStep{}, "fix": []string{}}
	}
	state := "running"
	if b.run.finished != nil {
		state = "done"
	}
	return obj{"state": state, "serviceId": b.run.id, "startedAt": b.run.started, "finishedAt": b.run.finished,
		"steps": slices.Clone(b.run.steps), "fix": diagnosisFix(b.run.steps)}
}

/* ---- Stages ---- */

// diagnoseLocal reuses the check of the service page, and joins a running one.
func (p *connectorPlatform) diagnoseLocal(ctx context.Context, b *diagnosisBoard, run *diagnosisRun) []diagnosisStep {
	type reply struct {
		result *checkResult
		err    error
	}
	done := make(chan reply, 1)
	go func() {
		// Not cancelled with this run: the check keeps its own time limit, and
		// an interrupted sign-in would only have to be repeated.
		background := context.Background()
		var r reply
		if p.checks.signedInSince(run.id, time.Now().Add(-b.signInFresh)) {
			r.result, r.err = p.checkSaved(background, run.id, false)
		}
		if r.result == nil && r.err == nil {
			r.result, r.err = p.checkSaved(background, run.id, true)
		}
		done <- r
	}()
	select {
	case r := <-done:
		if r.err != nil {
			// The service was changed or removed meanwhile.
			b.drop(run)
			return nil
		}
		steps := []diagnosisStep{}
		for i, step := range r.result.Steps {
			steps = append(steps, diagnosisStep{ID: []string{"local", "auth"}[i], State: step.State, Code: step.Code, Detail: step.Detail, DurationMS: step.DurationMS})
		}
		return steps
	case <-ctx.Done():
		return []diagnosisStep{{ID: "local", State: "pending", Code: "connector_busy"}, {ID: "auth", State: "skipped", Code: "not_reached"}}
	}
}

// signedInSince reports a recent successful sign-in. checkSaved itself makes
// sure that it was with the account the service has now.
func (b *checkBoard) signedInSince(id string, since time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry := b.entries[id]
	return entry != nil && entry.auth != nil && entry.auth.State == "passed" && entry.authAt.After(since)
}

// Errors of a sync that are about the transport on this machine. All others
// are about the platform.
var relayFaults = []string{"selected_node_unavailable", "connector_start_failed", "service_update_failed", "client_unavailable",
	"invalid_platform_credentials", "invalid_service_mapping"}

// The platform no longer accepts this Connector.
var rejectedFaults = []string{"unauthorized", "forbidden", "connector_rebind_required"}

var platformFaults = []string{"platform_unavailable", "platform_invalid_response", "platform_request_failed", "invalid_service_identity",
	"service_catalog_incomplete", "invalid_service_catalog", "invalid_profile_revision", "profile_identity_mismatch", "unsupported_profile",
	"profile_revision_rollback", "invalid_connector_identity", "invalid_challenge", "invalid_request", "space_unavailable", "connector_limit",
	"service_limit", "port_pool_exhausted", "revision_conflict", "resource_inactive", "space_key_mismatch", "slow_down", "not_found"}

// knownFault hides anything but a known code: other errors may name files.
func knownFault(fault string) string {
	switch {
	case fault == "" || slices.Contains(relayFaults, fault) || slices.Contains(rejectedFaults, fault) || slices.Contains(platformFaults, fault):
		return fault
	case strings.HasPrefix(fault, "platform plan invalid"):
		return "invalid_plan"
	}
	return "other"
}

func relayFault(fault string) bool {
	return slices.Contains(relayFaults, fault) || knownFault(fault) == "invalid_plan"
}

func (p *connectorPlatform) diagnoseRelay(ctx context.Context, b *diagnosisBoard, f diagnosisFacts) diagnosisStep {
	step := func(state, code, detail string) diagnosisStep {
		return diagnosisStep{ID: "relay", State: state, Code: code, Detail: detail}
	}
	if !f.bound {
		return step("skipped", "not_bound", "")
	}
	ctx, cancel := context.WithTimeout(ctx, b.relayLimit)
	defer cancel()
	probed, latency := false, ""
	for {
		var last diagnosisStep
		switch {
		case slices.Contains(rejectedFaults, f.fault):
			// The transport was stopped for this reason; the Space stage fails.
			return step("skipped", "connector_rejected", "")
		case !f.profile && f.fault != "":
			return step("skipped", "config_missing", "")
		case !f.profile:
			last = step("pending", "sync_pending", "")
		case !f.nodeListed:
			last = step("failed", "no_relay_node", "")
		case relayFault(f.fault):
			last = step("failed", "relay_start_failed", knownFault(f.fault))
		case f.components["sing-box"] != "active" || f.components["frpc"] != "active":
			last = step("failed", "relay_not_running", "")
		default:
			if !probed {
				limited, stop := context.WithTimeout(ctx, b.relayLimit*2/3)
				rtt, err := p.probe(limited, f.nodeHost, f.nodePort)
				stop()
				if err != nil {
					var network net.Error
					if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
						return step("failed", "relay_timeout", "")
					}
					return step("failed", "relay_unreachable", "")
				}
				probed, latency = true, strconv.FormatInt(max(1, rtt.Milliseconds()), 10)+" ms"
			}
			// "active" only says that frpc was started. A running proxy shows
			// that it is signed in to the Relay.
			code := b.tunnel(f)
			if code == "" {
				return step("passed", "", latency)
			}
			last = step("failed", code, latency)
		}
		if !pause(ctx, 100*time.Millisecond) {
			return last
		}
		// Right after a change the transport may just be starting.
		if next, ok := p.awaitFacts(ctx, f.target.ID); ok && next.found {
			f = next
		}
	}
}

// tunnel returns why the published services do not reach the Relay. A service
// that is not published itself is judged by the others.
func (b *diagnosisBoard) tunnel(f diagnosisFacts) string {
	if f.ownTunnel != "" {
		switch b.phase(f.client, f.ownTunnel) {
		case frpproxy.ProxyPhaseRunning:
			return ""
		case frpproxy.ProxyPhaseStartErr:
			return "relay_refused"
		}
		return "relay_not_connected"
	}
	for _, name := range f.tunnels {
		if phase := b.phase(f.client, name); phase == frpproxy.ProxyPhaseRunning || phase == frpproxy.ProxyPhaseStartErr {
			return ""
		}
	}
	if len(f.tunnels) > 0 {
		return "relay_not_connected"
	}
	return ""
}

func tunnelPhase(client *frpclient.Service, name string) string {
	if client == nil {
		return ""
	}
	if status, ok := client.StatusExporter().GetProxyStatus(name); ok {
		return status.Phase
	}
	return ""
}

func (p *connectorPlatform) diagnoseSpace(ctx context.Context, b *diagnosisBoard, f diagnosisFacts) diagnosisStep {
	ctx, cancel := context.WithTimeout(ctx, b.syncLimit)
	defer cancel()
	for {
		step := spaceStep(f)
		// A service shared a moment ago is registered by the next sync.
		if step.State != "pending" || !pause(ctx, 100*time.Millisecond) {
			return step
		}
		if next, ok := p.awaitFacts(ctx, f.target.ID); ok && next.found {
			f = next
		}
	}
}

func spaceStep(f diagnosisFacts) diagnosisStep {
	t := f.target
	step := diagnosisStep{ID: "space", State: "failed"}
	switch {
	case !f.bound:
		step.Code = "not_bound"
	case slices.Contains(rejectedFaults, f.fault):
		step.Code = "connector_rejected"
	case t.Disabled:
		step.Code = "disabled"
	case !t.shared():
		step.Code = "not_shared"
	case f.fault == "platform_unavailable":
		step.Code = "platform_unavailable"
	case f.fault != "" && !relayFault(f.fault):
		step.Code, step.Detail = "sync_failed", knownFault(f.fault)
	// Only a saved password is sealed for the App (sealTarget).
	case t.Password != "" && !f.spaceKey:
		step.Code = "space_key_missing"
	case f.lastSync.IsZero() || !t.Synced || !f.mapped || t.Password != "" && t.SealedSecret == nil:
		step.State, step.Code = "pending", "sync_pending"
	default:
		step.State = "passed"
	}
	return step
}

// appStep passes only with evidence of a real read by a Space device. Without
// it nothing is known, which is not a failure.
func appStep(f diagnosisFacts, earlier []diagnosisStep) diagnosisStep {
	step := diagnosisStep{ID: "app", State: "skipped"}
	switch {
	case !f.bound:
		step.Code = "not_bound"
	case f.target.Disabled:
		step.Code = "disabled"
	case !f.target.shared():
		step.Code = "not_shared"
	case f.target.Remote != nil:
		at := f.target.Remote.At
		step.State, step.At = "passed", &at
	case slices.ContainsFunc(earlier, func(s diagnosisStep) bool { return s.State == "failed" }):
		step.Code = "earlier_failed"
	default:
		step.State, step.Code = "pending", "waiting_app"
	}
	return step
}

/* ---- Repair steps ---- */

// diagnosisFixes lists the actions for a code, in the order to try them.
var diagnosisFixes = map[string][]string{
	"connect_failed":      {"check_device_on", "edit_service"},
	"timeout":             {"check_device_on", "edit_service"},
	"service_unavailable": {"check_device_on"},
	"wrong_service":       {"edit_service"},
	"not_found":           {"edit_service"},
	"protocol_error":      {"edit_service"},
	"tls_failed":          {"edit_service"},
	"unsupported_service": {"edit_service"},
	"auth_failed":         {"enter_password"},
	"password_missing":    {"enter_password"},
	"access_denied":       {"check_permission"},
	"host_key_unknown":    {"confirm_host_key"},
	"host_key_changed":    {"confirm_host_key"},
	"connector_busy":      {"retry_sync"},

	"relay_timeout":       {"check_internet", "allow_relay"},
	"relay_unreachable":   {"check_internet", "allow_relay"},
	"relay_not_connected": {"check_internet", "allow_relay", "restart_connector"},
	"relay_not_running":   {"restart_connector"},
	"relay_start_failed":  {"restart_connector"},
	"relay_refused":       {"retry_sync"},
	"no_relay_node":       {"retry_sync"},

	"not_bound":            {"bind_space"},
	"connector_rejected":   {"rebind_space"},
	"disabled":             {"enable_service"},
	"not_shared":           {"share_service"},
	"platform_unavailable": {"check_internet", "retry_sync"},
	"sync_failed":          {"retry_sync"},
	"sync_pending":         {"retry_sync"},
	"space_key_missing":    {"request_space_key"},

	"waiting_app": {"open_app"},
}

// diagnosisFix is about the first failure, or else the first open point.
func diagnosisFix(steps []diagnosisStep) []string {
	for _, state := range []string{"failed", "pending"} {
		for _, step := range steps {
			if step.State == state {
				return append([]string{}, diagnosisFixes[step.Code]...)
			}
		}
	}
	return []string{}
}

/* ---- Report ---- */

// Codes without a repair action; together with diagnosisFixes these are all.
var diagnosisSkips = []string{"not_reached", "no_account", "config_missing", "earlier_failed"}

var reportDetail = regexp.MustCompile(`^(HTTP [0-9]{3}|[0-9]{1,6} ms)$`)

// among returns value only if it is one of the allowed ones.
func among(value string, allowed ...string) string {
	if slices.Contains(allowed, value) {
		return value
	}
	return "other"
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

// diagnosisReport is written to be posted in public. It is put together from
// known values only; names, addresses and ids are never copied into it. Log
// lines are left out: the runtime keeps none, and they would name hosts.
func (p *connectorPlatform) diagnosisReport(ctx context.Context) string {
	p.diagnosisState() // forgets a stale result
	b := p.diagnosis()
	b.mu.Lock()
	id, known, steps, run := "", diagnosisFacts{}, []diagnosisStep(nil), b.run
	state, started := "idle", time.Time{}
	if run != nil {
		id, known, steps, started, state = run.id, run.facts, slices.Clone(run.steps), run.started, "running"
		if run.finished != nil {
			state = "done"
		}
	}
	b.mu.Unlock()
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	f, current := p.awaitFacts(short, id)
	if !current {
		f = known
	}

	var out strings.Builder
	line := func(name, format string, args ...any) {
		fmt.Fprintf(&out, "%-14s %s\n", name+":", fmt.Sprintf(format, args...))
	}
	now := time.Now()
	fmt.Fprintf(&out, "OpenPlayX Connector diagnosis\n")
	line("generated", "%s", now.UTC().Format(time.RFC3339))
	line("version", "%s", version)
	line("system", "%s/%s", runtime.GOOS, runtime.GOARCH)
	if !current && run == nil {
		line("connector", "busy, no details available")
		return out.String()
	}
	line("environment", "%s", among(f.environment, platformProduction, platformTest))
	line("bound", "%s", yesNo(f.bound))
	line("space key", "%s", yesNo(f.spaceKey))
	for _, name := range []string{"sing-box", "frpc"} {
		line(name, "%s", among(f.components[name], "active", "inactive", "failed"))
	}
	line("relay nodes", "%d (selected: %s)", f.nodes, yesNo(f.nodeListed))
	line("published", "%d", len(f.tunnels))
	if f.lastSync.IsZero() {
		line("last sync", "never")
	} else {
		line("last sync", "%s ago", now.Sub(f.lastSync).Round(time.Second))
	}
	if f.fault == "" {
		line("sync error", "none")
	} else {
		line("sync error", "%s", knownFault(f.fault))
	}
	fmt.Fprintf(&out, "\ndiagnosis: %s", state)
	if run == nil {
		out.WriteString("\n")
		return out.String()
	}
	fmt.Fprintf(&out, ", started %s ago\n", now.Sub(started).Round(time.Second))
	if f.found {
		t := f.target
		line("service type", "%s", among(t.Type, "smb", "webdav", "sftp", "jellyfin", "emby", "plex", "mcp", "other_tcp"))
		if t.Software != "" {
			line("software", "%s", among(t.Software, "jackett", "prowlarr", "qbittorrent", "yt-dlp", "jellyfin", "emby", "plex", "smb", "webdav", "sftp", "custom-mcp"))
		}
		line("flags", "enabled=%s shared=%s registered=%s synced=%s mapped=%s account=%s", yesNo(!t.Disabled), yesNo(t.shared()),
			yesNo(t.ServiceID != ""), yesNo(t.Synced), yesNo(f.mapped), yesNo(t.hasAccount()))
	}
	for _, step := range steps {
		text := fmt.Sprintf("%-6s %-8s %6d ms", step.ID, step.State, step.DurationMS)
		if step.Code != "" {
			code := "other"
			if _, ok := diagnosisFixes[step.Code]; ok || slices.Contains(diagnosisSkips, step.Code) {
				code = step.Code
			}
			text += "  " + code
		}
		if reportDetail.MatchString(step.Detail) || step.Detail != "" && knownFault(step.Detail) == step.Detail {
			text += "  (" + step.Detail + ")"
		}
		if step.At != nil {
			text += fmt.Sprintf("  last read %s ago", now.Sub(*step.At).Round(time.Second))
		}
		out.WriteString(text + "\n")
	}
	return out.String()
}

func init() {
	platformQuery("POST /api/platform/diagnose", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		return p.diagnose(stringValue(data["id"]))
	})
	platformQuery("GET /api/platform/diagnose", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		return p.diagnosisState(), nil
	})
	platformQuery("GET /api/platform/diagnose/report", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		return obj{"text": p.diagnosisReport(r.Context())}, nil
	})
}
