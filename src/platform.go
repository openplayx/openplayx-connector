package main

// Platform enrollment keeps account passwords in the first-party HTTPS page.
// Only a one-use binding proof and the resulting scoped machine token live here.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
)

type platformRegistration struct {
	SourceDescriptor obj    `json:"sourceDescriptor,omitempty"`
	Name             string `json:"name"`
	Type             string `json:"type"`
	Status           string `json:"status"`
}
type platformTarget struct {
	SourceDescriptor obj                   `json:"sourceDescriptor,omitempty"`
	Registration     *platformRegistration `json:"registration,omitempty"`
	ID               string                `json:"id"`
	Disabled         bool                  `json:"disabled,omitempty"`
	Deleted          bool                  `json:"deleted,omitempty"`
	Synced           bool                  `json:"synced"`
	Generation       uint64                `json:"generation,omitempty"`
	ServiceID        string                `json:"serviceId,omitempty"`
	Name             string                `json:"name"`
	Type             string                `json:"type"`
	Host             string                `json:"host"`
	Port             int                   `json:"port"`
	// The media account, in the shape App sources use. The password stays in
	// this 0600 state file and leaves only sealed with the Space key.
	Username     string `json:"username,omitempty"`
	Domain       string `json:"domain,omitempty"`
	Password     string `json:"password,omitempty"`
	SealedSecret obj    `json:"sealedSecret,omitempty"`
	SecretTag    string `json:"secretTag,omitempty"`
	// What the service is for (service_category.go).
	Categories []string `json:"categories,omitempty"`
	Detected   []string `json:"detectedCategories,omitempty"`
	// Where finished downloads can be watched: another target and a folder in it.
	WatchTargetID string `json:"watchTargetId,omitempty"`
	WatchPath     string `json:"watchPath,omitempty"`
	// Shared is nil for services saved before sharing became an explicit step:
	// those stay published. New services are local until the user shares them.
	Shared *bool `json:"shared,omitempty"`
	// Software names the product behind the type, e.g. "qbittorrent" for an MCP
	// service. "jackett" and "prowlarr" are served by search_adapter.go.
	Software string `json:"software,omitempty"`
	// AdapterToken protects the MCP endpoint this Connector runs for an adapter.
	AdapterToken string `json:"adapterToken,omitempty"`
	// Tools limits the MCP tools the App may call; nil allows all (gateway).
	Tools *toolPolicy `json:"tools,omitempty"`
	// HostKey is the SSH host key fingerprint the user accepted.
	HostKey string `json:"hostKey,omitempty"`
	// DownloadTargetID is the download service a search service hands over to.
	DownloadTargetID string `json:"downloadTargetId,omitempty"`
	// Mapping is the last check that a finished download is the same file in
	// the watch service. It is dropped when either side changes.
	Mapping *mappingReport `json:"mapping,omitempty"`
	// Remote is the last time a Space device really read from this service.
	Remote *remoteAccess `json:"remote,omitempty"`
	// Managed names the installed service behind this entry (native_routes.go).
	// Its address and account follow that service.
	Managed string `json:"managed,omitempty"`
}

func (t platformTarget) shared() bool { return t.Shared == nil || *t.Shared }

type platformState struct {
	// ConnectorName is the device name chosen when binding.
	ConnectorName   string           `json:"connectorName,omitempty"`
	Environment     string           `json:"environment,omitempty"`
	HighestRevision string           `json:"highestRevision,omitempty"`
	Schema          int              `json:"schemaVersion"`
	MachineToken    string           `json:"machineToken,omitempty"`
	ConnectorID     string           `json:"connectorId,omitempty"`
	UserID          string           `json:"userId,omitempty"`
	SpaceID         string           `json:"spaceId,omitempty"`
	Proof           string           `json:"proof,omitempty"`
	Code            string           `json:"userCode,omitempty"`
	Enrollment      string           `json:"enrollmentName,omitempty"`
	ExpiresAt       time.Time        `json:"expiresAt,omitempty"`
	NodeID          string           `json:"nodeId,omitempty"`
	Targets         []platformTarget `json:"targets"`
	// Space end-to-end key (space_crypto.go). PairingSeed is the private half
	// of the X25519 key shown in the current binding or key-request QR code.
	SpaceKey     *spaceKey `json:"spaceKey,omitempty"`
	PairingSeed  []byte    `json:"pairingSeed,omitempty"`
	KeyProof     string    `json:"keyProof,omitempty"`
	KeyCode      string    `json:"keyCode,omitempty"`
	KeyExpiresAt time.Time `json:"keyExpiresAt,omitempty"`
}
type connectorPlatform struct {
	operationMu sync.Mutex
	environment string
	mu          sync.Mutex
	store       *Store
	runtime     *Runtime
	state       platformState
	profile     obj
	client      *http.Client
	origin      string
	baseHash    string
	planHash    string
	fault       string
	lastSync    time.Time
	// Node selection (node_select.go).
	probe        func(context.Context, string, int) (time.Duration, error)
	health       map[string]*nodeHealth
	lastProbe    time.Time
	reportedNode string
	reportedAt   time.Time
	reportFault  string
	// Asks run to look at the MCP services again (service_category.go).
	recheck chan struct{}
	gateway *serviceGateway
	checks  *checkBoard
	native  *nativeManager
	// Asks run to compare the installed services with the list.
	managed chan struct{}
	// Why the last pairing code stopped working: "", "expired" or "rejected".
	pairingEnd string
}

const platformOrigin = "https://api.openplayx.com"

func newConnectorPlatform(s *Store, r *Runtime) (*connectorPlatform, error) {
	environment, err := selectedPlatformEnvironment(s)
	if err != nil {
		return nil, err
	}
	origin, _ := platformEnvironmentOrigin(environment)
	state, _, err := loadPlatformState(s, environment)
	if err != nil {
		return nil, err
	}
	p := &connectorPlatform{environment: environment, state: state, store: s, runtime: r, origin: origin, client: &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, probe: probeTCP, recheck: make(chan struct{}, 1)}
	p.gateway = newServiceGateway(p.remoteAccessed)
	p.checks = newCheckBoard()
	if p.native, err = newNativeManager(s); err != nil {
		return nil, err
	}
	p.managed = make(chan struct{}, 1)
	p.native.changed = p.managedChanged
	p.pickupEnrollment()
	return p, nil
}
func (p *connectorPlatform) save() error {
	p.tidyRelations()
	p.state.Environment = p.environment
	return atomicWrite(p.store.file(platformStateFile(p.environment)), p.state)
}
func (p *connectorPlatform) request(ctx context.Context, path, token string, body any, key string) (obj, int, error) {
	method := "GET"
	if body != nil {
		method = "POST"
	}
	return p.requestAs(ctx, method, path, token, body, key, "")
}
func (p *connectorPlatform) requestAs(ctx context.Context, method, path, token string, body any, key, revision string) (obj, int, error) {
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.origin+"/v1/remote-access"+path, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if revision != "" {
		req.Header.Set("If-Match", "\""+revision+"\"")
	}
	req.Header.Set("User-Agent", "OpenPlayX-Connector/"+version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	response, err := p.client.Do(req)
	if err != nil {
		return nil, 0, errors.New("platform_unavailable")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
	if err != nil || len(raw) > 1024*1024 {
		return nil, response.StatusCode, errors.New("platform_invalid_response")
	}
	value, err := decodeJSON(raw)
	result, ok := value.(obj)
	if err != nil || !ok {
		return nil, response.StatusCode, errors.New("platform_invalid_response")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		code := "platform_request_failed"
		if detail, ok := result["error"].(map[string]any); ok {
			v := stringValue(detail["code"])
			if len(v) < 80 && !strings.ContainsAny(v, "\n\r <>\"'") {
				code = v
			}
		}
		return nil, response.StatusCode, errors.New(code)
	}
	return result, response.StatusCode, nil
}
func (p *connectorPlatform) begin(ctx context.Context, name string) error {
	return p.beginPairing(ctx, name, false)
}

// Serialize with sync so an in-flight profile cannot restore the old binding.
func (p *connectorPlatform) unbind(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.MachineToken != "" {
		_, status, err := p.request(ctx, "/connector/unbind", p.state.MachineToken, obj{}, "")
		// A lost successful response can be retried after the token was revoked.
		if err != nil && status != http.StatusUnauthorized {
			return err
		}
	}
	if err := p.runtime.Stop(); err != nil {
		return err
	}
	previous := p.state
	targets := unboundPlatformTargets(previous.Targets)
	p.state = platformState{Schema: 1, Targets: targets}
	if err := p.save(); err != nil {
		p.state = previous
		return err
	}
	p.resetPlatformRuntime()
	return nil
}
func platformHost(value string) bool {
	if value == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(value)
	return err == nil && (ip.IsPrivate() || ip.IsLoopback()) && !ip.IsUnspecified() && !ip.IsMulticast()
}
func validPlatformTarget(name, kind, host string, port int) error {
	allowed := map[string]bool{"smb": true, "webdav": true, "jellyfin": true, "emby": true, "plex": true, "sftp": true, "mcp": true, "other_tcp": true}
	if name == "" || len(name) > 128 || !allowed[kind] || !platformHost(host) || port < 1 || port > 65535 {
		return errors.New("invalid_service")
	}
	// SSH on 22 is published only as an explicit SFTP service.
	if port == managementPort || port == 9080 || port == 9082 || port == 1080 || port == 1082 || port == 22 && kind != "sftp" {
		return errors.New("management_port_denied")
	}
	return nil
}
func (p *connectorPlatform) add(name, kind, host string, port int, descriptors ...obj) error {
	return p.addWithAccount(name, kind, host, port, platformAccount{}, descriptors...)
}
func (p *connectorPlatform) addWithAccount(name, kind, host string, port int, account platformAccount, descriptors ...obj) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Local configuration is authoritative: services can be prepared before
	// binding and register once the Connector is bound.
	if err := validPlatformTarget(name, kind, host, port); err != nil {
		return err
	}
	if len(p.state.Targets) >= 32 {
		return errors.New("service_limit")
	}
	for _, t := range p.state.Targets {
		if !t.Deleted && t.Name == name {
			return errors.New("duplicate_service_name")
		}
	}
	var descriptor obj
	if len(descriptors) > 0 {
		var err error
		descriptor, err = validateSourceDescriptor(descriptors[0], kind)
		if err != nil {
			return err
		}
	}
	target := platformTarget{ID: tokenURLSafe(16), Name: name, Type: kind, Host: host, Port: port, SourceDescriptor: descriptor}
	account.apply(&target)
	p.state.Targets = append(p.state.Targets, target)
	return p.save()
}

// Local configuration is authoritative; deletion tombstones survive outages.
func (p *connectorPlatform) change(id, name, kind, host string, port int, disabled, remove bool, descriptors ...obj) error {
	return p.changeWithAccount(id, name, kind, host, port, disabled, remove, nil, descriptors...)
}

// A nil account keeps the saved one.
func (p *connectorPlatform) changeWithAccount(id, name, kind, host string, port int, disabled, remove bool, account *platformAccount, descriptors ...obj) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	index := -1
	for i, target := range p.state.Targets {
		if target.ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return errors.New("service_not_found")
	}
	target := p.state.Targets[index]
	if remove && target.ServiceID == "" && target.Registration == nil {
		// Never registered (or unbound since): nothing to clean up remotely.
		p.state.Targets = append(p.state.Targets[:index], p.state.Targets[index+1:]...)
		return p.save()
	}
	if remove {
		target.Deleted = true
	} else {
		if target.Deleted {
			return errors.New("service_deleting")
		}
		if err := validPlatformTarget(name, kind, host, port); err != nil {
			return err
		}
		for i, other := range p.state.Targets {
			if i != index && !other.Deleted && other.Name == name {
				return errors.New("duplicate_service_name")
			}
		}
		if len(descriptors) > 0 {
			var err error
			target.SourceDescriptor, err = validateSourceDescriptor(descriptors[0], kind)
			if err != nil {
				return err
			}
		} else if target.Type != kind {
			target.SourceDescriptor = nil
		}
		moved := target
		moved.Type, moved.Host, moved.Port = kind, host, port
		if !sameEndpoint(p.state.Targets[index], moved) && account != nil && account.Password == nil && target.Password != "" && target.Type == kind && (account.Username != "" || tokenOnly(kind)) {
			// Never send a saved password to an address it was not saved for.
			return errors.New("password_missing")
		}
		if target.Tools != nil && moved.tlsApplication() {
			// HTTPS hides the calls, so the tool limits would silently stop
			// working. The user has to share the service again knowingly.
			unshared := false
			target.Shared, target.Tools = &unshared, nil
		}
		if !reflect.DeepEqual(p.state.Targets[index].SourceDescriptor, target.SourceDescriptor) {
			target.connectionChanged()
		}
		if target.Type != kind || target.Host != host || target.Port != port {
			target.Detected = nil
			target.HostKey = ""
			target.connectionChanged()
			p.forgetMappings(target.ID)
		}
		if kind != "mcp" {
			target.WatchTargetID, target.WatchPath = "", ""
		}
		target.Name = name
		target.Type = kind
		target.Host = host
		target.Port = port
		target.Disabled = disabled
		if account != nil {
			if account.Password != nil && *account.Password != target.Password || account.Username != target.Username || account.Domain != target.Domain {
				target.connectionChanged()
				p.checks.forget(target.ID)
			}
			account.apply(&target)
		} else {
			platformAccount{Username: target.Username, Domain: target.Domain}.apply(&target)
		}
	}
	target.Synced = false
	p.state.Targets[index] = target
	if err := p.save(); err != nil {
		return err
	}
	if p.profile != nil {
		if err := p.applyProfile(p.profile); err != nil {
			// Never retain a removed mapping if a local dynamic update fails.
			_ = p.runtime.Stop()
			p.baseHash = ""
			p.planHash = ""
			p.fault = "service_update_failed"
		}
	}
	return nil
}
func (p *connectorPlatform) synchronizeTargets(ctx context.Context) error {
	for index, target := range p.state.Targets {
		// A frozen registration may already exist remotely: finish it, so the
		// reconciliation below can remove a service that is no longer shared.
		if target.ServiceID != "" || !target.shared() && target.Registration == nil {
			continue
		}
		key := target.ID
		if target.Generation > 0 {
			key = fmt.Sprintf("%s-%d", key, target.Generation)
		}
		if target.Registration == nil {
			status := "enabled"
			if target.Disabled || target.Deleted {
				status = "disabled"
			}
			target.Registration = &platformRegistration{Name: target.Name, Type: target.Type, Status: status, SourceDescriptor: target.publishedDescriptor()}
			p.state.Targets[index] = target
			if err := p.save(); err != nil {
				return err
			}
		}
		result, _, err := p.request(ctx, "/connector/services", p.state.MachineToken, target.Registration, key)
		if err != nil {
			return err
		}
		service, _ := result["service"].(map[string]any)
		target.ServiceID = stringValue(service["serviceId"])
		if target.ServiceID == "" {
			return errors.New("invalid_service_identity")
		}
		target.Registration = nil
		p.state.Targets[index] = target
		if err = p.save(); err != nil {
			return err
		}
	}
	catalog, _, err := p.request(ctx, "/connector/services?limit=100", p.state.MachineToken, nil, "")
	if err != nil {
		return err
	}
	if catalog["nextCursor"] != nil && catalog["nextCursor"] != "" {
		return errors.New("service_catalog_incomplete")
	}
	items, ok := catalog["items"].([]any)
	if !ok {
		return errors.New("invalid_service_catalog")
	}
	revision := stringValue(catalog["revision"])
	if revision == "" {
		return errors.New("invalid_profile_revision")
	}
	remote := map[string]obj{}
	for _, item := range items {
		service, ok := item.(map[string]any)
		if !ok || service["connectorId"] != p.state.ConnectorID {
			return errors.New("profile_identity_mismatch")
		}
		remote[stringValue(service["serviceId"])] = service
	}
	for index := 0; index < len(p.state.Targets); {
		target := p.state.Targets[index]
		service, found := remote[target.ServiceID]
		if target.Deleted {
			if found && service["status"] != "deleting" && service["status"] != "deleted" {
				result, _, err := p.requestAs(ctx, "DELETE", "/connector/services/"+url.PathEscape(target.ServiceID), p.state.MachineToken, obj{}, "", revision)
				if err != nil {
					return err
				}
				revision = stringValue(result["revision"])
			}
			delete(remote, target.ServiceID)
			p.state.Targets = append(p.state.Targets[:index], p.state.Targets[index+1:]...)
			if err := p.save(); err != nil {
				return err
			}
			continue
		}
		if !target.shared() {
			if found && service["status"] != "deleting" && service["status"] != "deleted" {
				result, _, err := p.requestAs(ctx, "DELETE", "/connector/services/"+url.PathEscape(target.ServiceID), p.state.MachineToken, obj{}, "", revision)
				if err != nil {
					return err
				}
				revision = stringValue(result["revision"])
			}
			if target.ServiceID != "" {
				delete(remote, target.ServiceID)
				// Sharing again registers a new identity.
				target.ServiceID = ""
				target.Generation++
				target.SealedSecret, target.SecretTag, target.Remote = nil, "", nil
				p.state.Targets[index] = target
				if err := p.save(); err != nil {
					return err
				}
			}
			index++
			continue
		}
		if !found {
			// Persist a fresh generation instead of replaying a retired registration.
			target.ServiceID = ""
			target.Generation++
			target.Synced = false
		} else if service["status"] == "deleting" {
			target.Synced = false
		} else {
			status := "enabled"
			if target.Disabled {
				status = "disabled"
			}
			if err := p.sealTarget(&target); err != nil {
				return err
			}
			descriptor := target.publishedDescriptor()
			body := obj{"name": target.Name, "type": target.Type, "status": status, "sourceDescriptor": descriptor}
			metadataChanged := p.addServiceMetadata(body, target, service, remote)
			if service["name"] != target.Name || service["type"] != target.Type || service["status"] != status || !descriptorsEqual(service["sourceDescriptor"], descriptor) || metadataChanged {
				result, _, err := p.requestAs(ctx, "PATCH", "/connector/services/"+url.PathEscape(target.ServiceID), p.state.MachineToken, body, "", revision)
				if err != nil {
					return err
				}
				revision = stringValue(result["revision"])
			}
			target.Synced = true
		}
		p.state.Targets[index] = target
		if err := p.save(); err != nil {
			return err
		}
		index++
	}
	// A complete catalog may contain stale registrations left by an older
	// local configuration. Only this Connector's records are reconciled.
	desired := map[string]bool{}
	for _, target := range p.state.Targets {
		desired[target.ServiceID] = true
	}
	for id, service := range remote {
		if desired[id] || service["status"] == "deleting" || service["status"] == "deleted" {
			continue
		}
		result, _, err := p.requestAs(ctx, "DELETE", "/connector/services/"+url.PathEscape(id), p.state.MachineToken, obj{}, "", revision)
		if err != nil {
			return err
		}
		revision = stringValue(result["revision"])
	}
	return nil
}
func (p *connectorPlatform) view() obj {
	p.mu.Lock()
	defer p.mu.Unlock()
	nodes := []any{}
	if p.profile != nil {
		nodes, _ = p.profile["nodes"].([]any)
	}
	result := obj{"environment": p.environment, "apiOrigin": p.origin, "bound": p.state.MachineToken != "", "connectorId": p.state.ConnectorID, "nodeId": p.state.NodeID, "nodes": nodes, "services": p.targetViews(), "spaceKey": p.state.SpaceKey != nil, "error": p.fault, "components": p.runtime.Components(), "version": version, "lastSync": p.lastSync, "nodeHealth": p.nodeLatencies(), "reportedNodeId": p.reportedNode, "reportError": p.reportFault}
	result["managed"] = p.native.view()
	result["connectorName"], result["spaceId"] = p.state.ConnectorName, p.state.SpaceID
	p.pairingView(result)
	if p.state.KeyProof != "" && time.Now().Before(p.state.KeyExpiresAt) {
		result["pairingPurpose"] = "space_key"
		result["userCode"] = p.state.KeyCode
		if qr := pairingQR(p.state.KeyCode, p.state.PairingSeed); qr != "" {
			result["pairingQR"] = qr
			result["pairingLink"] = pairingPayload(p.state.KeyCode, p.state.PairingSeed)
		}
	}
	if p.state.Proof != "" && time.Now().Before(p.state.ExpiresAt) {
		result["pairingPurpose"] = "bind"
		result["userCode"] = p.state.Code
		if p.state.Code != "" {
			payload := pairingPayload(p.state.Code, p.state.PairingSeed)
			result["pairingLink"] = payload
			if png, err := qrcode.Encode(payload, qrcode.Medium, 256); err == nil {
				result["pairingQR"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
			}
			if p.environment == platformProduction {
				result["approvalURL"] = "https://openplayx.com/account/connector#code=" + p.state.Code
			}
		}
		if p.state.Enrollment != "" {
			result["enrollmentName"] = p.state.Enrollment
		}
	}
	return result
}

// pairingPayload is the QR text. v=2 adds the X25519 public key the App seals
// the Space key to; it is read from this screen, never from the API.
func pairingPayload(code string, seed []byte) string {
	payload := "openplayx://connector-bind?v=1&code=" + url.QueryEscape(code)
	if public, err := spacePublicKey(seed); err == nil && len(seed) == 32 {
		payload = "openplayx://connector-bind?v=2&code=" + url.QueryEscape(code) + "&pk=" + public
	}
	return payload
}
func pairingQR(code string, seed []byte) string {
	if code == "" {
		return ""
	}
	png, err := qrcode.Encode(pairingPayload(code, seed), qrcode.Medium, 256)
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}
func (p *connectorPlatform) sync(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expirePairing()
	if p.state.MachineToken == "" {
		if p.state.Proof == "" {
			return nil
		}
		result, status, err := p.request(ctx, "/connector/bindings/claim", "", obj{"proof": p.state.Proof}, "")
		if err != nil {
			if err.Error() == "invalid_challenge" {
				// Expired, withdrawn or already used: allow a fresh binding.
				_ = p.endPairing(pairingBind, refusedPairing(p.state.ExpiresAt))
			}
			return err
		}
		if status == 202 {
			return nil
		}
		connector, _ := result["connector"].(map[string]any)
		p.state.MachineToken = stringValue(result["machineToken"])
		p.state.ConnectorID = stringValue(connector["connectorId"])
		p.state.UserID = stringValue(connector["accountId"])
		p.state.SpaceID = stringValue(connector["spaceId"])
		if p.state.MachineToken == "" || p.state.ConnectorID == "" {
			return errors.New("invalid_connector_identity")
		}
		// A code typed into the App carries no public key, so no envelope.
		if envelope, ok := result["keyEnvelope"].(map[string]any); ok {
			if key, err := openSpaceEnvelope(envelope, p.state.PairingSeed, p.state.SpaceID); err == nil {
				p.state.SpaceKey = key
			}
		}
		if err = p.endPairing(pairingBind, ""); err != nil {
			return err
		}
	}
	p.pollSpaceKey(ctx)
	profile, status, err := p.request(ctx, "/connector/config", p.state.MachineToken, nil, "")
	if err != nil {
		if status == 401 || status == 403 {
			_ = p.runtime.Stop()
			p.planHash = ""
			p.baseHash = ""
		}
		return err
	}
	// An authenticated centre can migrate a legacy Connector once to a Space.
	if profile["connectorId"] == p.state.ConnectorID && p.state.SpaceID == "" && p.state.UserID != "" && stringValue(profile["spaceId"]) != "" && stringValue(profile["accountId"]) == "" {
		p.state.SpaceID = stringValue(profile["spaceId"])
		p.state.UserID = ""
		if err = p.save(); err != nil {
			return err
		}
	}
	if profile["connectorId"] != p.state.ConnectorID || stringValue(profile["accountId"]) != p.state.UserID || stringValue(profile["spaceId"]) != p.state.SpaceID {
		return errors.New("profile_identity_mismatch")
	}
	if kid, ok := profile["spaceKeyId"].(string); ok && kid != "" && p.state.SpaceKey != nil && p.state.SpaceKey.ID != kid {
		p.state.SpaceKey = nil
		for i := range p.state.Targets {
			p.state.Targets[i].SealedSecret = nil
			p.state.Targets[i].SecretTag = ""
		}
		if err = p.save(); err != nil {
			return err
		}
	}
	if err := p.synchronizeTargets(ctx); err != nil {
		if err.Error() == "unauthorized" {
			_ = p.runtime.Stop()
			p.planHash = ""
			p.baseHash = ""
		}
		return err
	}
	if version, ok := intValue(profile["schemaVersion"]); !ok || version != 1 {
		return errors.New("unsupported_profile")
	}
	revision, err := strconv.ParseUint(stringValue(profile["revision"]), 10, 64)
	if err != nil {
		return errors.New("invalid_profile_revision")
	}
	highest, _ := strconv.ParseUint(p.state.HighestRevision, 10, 64)
	if revision < highest {
		return errors.New("profile_revision_rollback")
	}
	if p.state.HighestRevision != stringValue(profile["revision"]) {
		p.state.HighestRevision = stringValue(profile["revision"])
		if err = p.save(); err != nil {
			return err
		}
	}
	p.lastSync = time.Now()
	if _, err = p.ensureNode(ctx, profile); err != nil {
		return err
	}
	if err = p.applyProfile(profile); err != nil {
		return err
	}
	p.reportNode(ctx)
	return nil
}

// Caller holds p.mu. Service-only changes reuse the existing transport.
func (p *connectorPlatform) applyProfile(profile obj) error {
	p.profile = profile
	nodes, _ := profile["nodes"].([]any)
	// sync() chooses the node (ensureNode) before applying the profile.
	var node obj
	for _, item := range nodes {
		n, _ := item.(map[string]any)
		if n["nodeId"] == p.state.NodeID {
			node = n
		}
	}
	if node == nil {
		_ = p.runtime.Stop()
		p.planHash = ""
		p.baseHash = ""
		return errors.New("selected_node_unavailable")
	}
	plan, baseHash, hash, err := platformPlan(profile, node, p.gateway.routed(p.state.Targets))
	if err != nil {
		return err
	}
	if p.planHash == hash {
		return nil
	}
	if p.baseHash == baseHash && p.planHash != "" {
		_, proxies, err := frpClientConfig(plan.FRP)
		if err != nil {
			return err
		}
		p.runtime.mu.Lock()
		client := p.runtime.frpc
		if client != nil {
			err = client.UpdateAllConfigurer(proxies, nil)
		} else {
			err = errors.New("client_unavailable")
		}
		p.runtime.mu.Unlock()
		if err != nil {
			return errors.New("service_update_failed")
		}
	} else {
		if err = p.runtime.Restart(nil, plan); err != nil {
			return errors.New("connector_start_failed")
		}
	}
	p.baseHash = baseHash
	p.planHash = hash
	return nil
}

// frp skips certificate verification when trustedCaFile is empty. Always pass
// an OS root bundle explicitly and fail closed when none is available.
func platformCAFile() string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return "@system"
	}
	for _, path := range []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/ssl/cert.pem", "/etc/pki/tls/certs/ca-bundle.crt", "/usr/local/share/certs/ca-root-nss.crt"} {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return "/nonexistent/openplayx-required-ca-bundle"
}
func platformHash(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func platformPlan(profile, node obj, targets []platformTarget) (*Plan, string, string, error) {
	credential, _ := profile["credential"].(map[string]any)
	frpCredential, _ := profile["frpCredential"].(map[string]any)
	uuid := stringValue(credential["uuid"])
	auth := stringValue(frpCredential["value"])
	connector := stringValue(profile["connectorId"])
	if !parseUUID(uuid) || len(auth) < 32 || connector == "" {
		return nil, "", "", errors.New("invalid_platform_credentials")
	}
	if _, err := host(node["host"]); err != nil {
		return nil, "", "", err
	}
	if _, err := host(node["tlsServerName"]); err != nil {
		return nil, "", "", err
	}
	number, err := port(node["port"])
	if err != nil {
		return nil, "", "", err
	}
	control, err := port(node["frpsControlPort"])
	if err != nil {
		return nil, "", "", err
	}
	sing := obj{"log": obj{"disabled": true}, "inbounds": []any{obj{"type": "socks", "tag": "socks", "listen": "127.0.0.1", "listen_port": 1082}}, "outbounds": []any{obj{"type": "vless", "tag": "relay", "server": node["host"], "server_port": number, "uuid": uuid, "tls": obj{"enabled": true, "server_name": node["tlsServerName"]}}}, "route": obj{"final": "relay"}}
	frp := obj{"serverAddr": "127.0.0.1", "serverPort": control, "user": connector, "loginFailExit": false, "auth": obj{"method": "token", "token": auth, "additionalScopes": []any{"HeartBeats", "NewWorkConns"}}, "transport": obj{"protocol": "tcp", "poolCount": frpWorkConnPool, "proxyURL": "socks5://127.0.0.1:1082", "tls": obj{"enable": true, "serverName": node["tlsServerName"], "trustedCaFile": platformCAFile()}}, "log": obj{"to": "console", "level": "error"}}
	base := platformHash(obj{"sing": sing, "frp": frp})
	proxies := []any{}
	services, _ := profile["services"].([]any)
	for _, target := range targets {
		if target.Deleted || target.Disabled || !target.shared() {
			continue
		}
		for _, item := range services {
			service, _ := item.(map[string]any)
			if service["serviceId"] != target.ServiceID || service["connectorId"] != connector {
				continue
			}
			remote, err := port(service["remotePort"])
			if err != nil || !platformHost(target.Host) || target.Port < 1 || target.Port > 65535 {
				return nil, "", "", errors.New("invalid_service_mapping")
			}
			proxies = append(proxies, obj{"name": target.ServiceID, "type": "tcp", "localIP": target.Host, "localPort": target.Port, "remotePort": remote})
		}
	}
	frp["proxies"] = proxies
	singBytes, _ := json.Marshal(sing)
	frpBytes, _ := json.Marshal(frp)
	plan := &Plan{Role: roleConnector, Revision: profile["revision"], SingBox: singBytes, FRP: frpBytes, SocksPort: 1082, Retry: 5 * time.Second, LogLevel: "error", secrets: obj{"uuid": uuid, "token": auth}}
	if err = checkPlan(plan); err != nil {
		return nil, "", "", fmt.Errorf("platform plan invalid: %w", err)
	}
	return plan, base, platformHash(obj{"sing": sing, "frp": frp}), nil
}
func (p *connectorPlatform) run(ctx context.Context) {
	go p.watchCategories(ctx)
	go p.watchChecks(ctx)
	go p.watchManaged(ctx)
	nativeDone := make(chan struct{})
	go func() { defer close(nativeDone); p.native.run(ctx) }()
	defer func() { <-nativeDone }()
	for {
		err := p.sync(ctx)
		p.mu.Lock()
		p.fault = ""
		if err != nil {
			p.fault = err.Error()
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
func (m *ManagerServer) platformRequest(w http.ResponseWriter, r *http.Request, data obj) error {
	p := m.platform
	if p == nil {
		return cfgErr("notFound", "仅 Connector 支持平台连接。", 404)
	}
	route, routed := platformRoutes[r.Method+" "+r.RequestURI]
	if r.Method != http.MethodGet {
		// Serialize browser writes with environment selection. A stale tab must
		// never unbind or publish a service into a different active environment.
		if !route.concurrent {
			p.operationMu.Lock()
			defer p.operationMu.Unlock()
		}
		expected := r.Header.Get("X-OPX-Platform-Environment")
		if expected == "" {
			expected = platformProduction
		}
		p.mu.Lock()
		current := p.environment
		p.mu.Unlock()
		if expected != current {
			return cfgErr("environmentChanged", "环境已变化，请刷新后重试。", 409)
		}
	}
	if routed {
		return m.platformRoute(w, r, p, route, data)
	}
	if r.RequestURI == "/api/platform/services/update" || r.RequestURI == "/api/platform/services/remove" {
		if target, ok := p.target(stringValue(data["id"])); ok && target.Managed != "" {
			return platformError(errors.New("managed_service"))
		}
	}
	var err error
	switch {
	case r.Method == "GET" && r.RequestURI == "/api/platform":
	case r.Method == "POST" && r.RequestURI == "/api/platform/environment":
		if confirmed, _ := data["confirm"].(bool); !confirmed {
			return cfgErr("confirmationRequired", "请确认切换环境后再继续。", 400)
		}
		err = p.switchEnvironment(stringValue(data["environment"]))
	case r.Method == "POST" && r.RequestURI == "/api/platform/unbind":
		if confirmed, _ := data["confirm"].(bool); !confirmed {
			return cfgErr("confirmationRequired", "请确认解绑后再继续。", 400)
		}
		err = p.unbind(r.Context())
	case r.Method == "POST" && r.RequestURI == "/api/platform/services":
		number, ok := intValue(data["port"])
		if !ok {
			return errors.New("invalid_port")
		}
		account, accountErr := accountFromRequest(data)
		if accountErr != nil {
			return platformError(accountErr)
		}
		metadata, metadataErr := metadataFromRequest(data)
		if metadataErr == nil {
			metadataErr = p.checkMetadata(metadata)
		}
		if metadataErr != nil {
			return platformError(metadataErr)
		}
		name := strings.TrimSpace(stringValue(data["name"]))
		if err = p.addWithAccount(name, stringValue(data["type"]), strings.TrimSpace(stringValue(data["host"])), int(number), account, descriptorFromRequest(data)); err == nil {
			err = errors.Join(p.setMetadata(name, metadata), p.setOptions(name, data, true))
			p.recheckCategories()
		}
	case r.Method == "POST" && r.RequestURI == "/api/platform/services/update":
		number, ok := intValue(data["port"])
		if !ok {
			return errors.New("invalid_port")
		}
		disabled, _ := data["disabled"].(bool)
		account, accountErr := accountFromRequest(data)
		if accountErr != nil {
			return platformError(accountErr)
		}
		metadata, metadataErr := metadataFromRequest(data)
		if metadataErr == nil {
			metadataErr = p.checkMetadata(metadata)
		}
		if metadataErr != nil {
			return platformError(metadataErr)
		}
		name := strings.TrimSpace(stringValue(data["name"]))
		if err = p.changeWithAccount(stringValue(data["id"]), name, stringValue(data["type"]), strings.TrimSpace(stringValue(data["host"])), int(number), disabled, false, &account, descriptorFromRequest(data)); err == nil {
			err = errors.Join(p.setMetadata(name, metadata), p.setOptions(name, data, false))
			p.recheckCategories()
		}
	case r.Method == "POST" && r.RequestURI == "/api/platform/services/remove":
		err = p.change(stringValue(data["id"]), "", "", "", 0, false, true)
	default:
		return cfgErr("notFound", "接口不存在。", 404)
	}
	if err != nil {
		return platformError(err)
	}
	m.reply(w, 200, p.view(), nil)
	return nil
}
