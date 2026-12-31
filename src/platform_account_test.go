package main

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// appEnvelope mirrors SpaceCrypto.envelope in the App.
func appEnvelope(t *testing.T, key *spaceKey, recipient, space string) obj {
	peerBytes, err := b64.DecodeString(recipient)
	if err != nil {
		t.Fatal(err)
	}
	ephemeral, _ := ecdh.X25519().GenerateKey(rand.Reader)
	peer, _ := ecdh.X25519().NewPublicKey(peerBytes)
	shared, _ := ephemeral.ECDH(peer)
	sender := ephemeral.PublicKey().Bytes()
	wrap := spaceDerive(shared, "opx-pairing-wrap-v1", append(append([]byte{}, sender...), peerBytes...))
	sealed, err := spaceSeal(wrap, key.Bytes, spaceKeyAAD(space, key.ID))
	if err != nil {
		t.Fatal(err)
	}
	sealed["v"], sealed["kid"], sealed["epk"] = 1, key.ID, b64.EncodeToString(sender)
	return sealed
}

func qrPublicKey(t *testing.T, payload string) string {
	uri, err := url.Parse(payload)
	if err != nil || uri.Query().Get("v") != "2" || uri.Query().Get("pk") == "" {
		t.Fatalf("pairing payload %q", payload)
	}
	return uri.Query().Get("pk")
}

type accountAPI struct {
	sync.Mutex
	t        *testing.T
	key      *spaceKey
	service  obj
	posts    []obj
	patches  []obj
	approved bool
	public   string
}

func (a *accountAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.Lock()
	defer a.Unlock()
	var body obj
	_ = json.NewDecoder(r.Body).Decode(&body)
	reply := func(status int, value obj) { w.WriteHeader(status); json.NewEncoder(w).Encode(value) }
	switch {
	case r.URL.Path == "/v1/remote-access/connector/bindings":
		reply(201, obj{"proof": "proof", "userCode": "ABCDEFGHJK"})
	case r.URL.Path == "/v1/remote-access/connector/bindings/claim":
		result := obj{"connector": obj{"connectorId": "connector_a", "spaceId": "space_a"}, "machineToken": "token"}
		if a.public != "" {
			result["keyEnvelope"] = appEnvelope(a.t, a.key, a.public, "space_a")
		}
		reply(201, result)
	case r.URL.Path == "/v1/remote-access/connector/space-key/requests":
		reply(201, obj{"proof": "key-proof", "userCode": "KEYCODE234"})
	case r.URL.Path == "/v1/remote-access/connector/space-key/claim":
		if !a.approved {
			reply(202, obj{"status": "pending"})
			return
		}
		reply(200, obj{"status": "approved", "spaceId": "space_a", "keyEnvelope": appEnvelope(a.t, a.key, a.public, "space_a")})
	case r.URL.Path == "/v1/remote-access/connector/config":
		reply(200, obj{"connectorId": "connector_a", "spaceId": "space_a", "spaceKeyId": a.key.ID, "schemaVersion": 1, "revision": "1"})
	case r.URL.Path == "/v1/remote-access/connector/services" && r.Method == "POST":
		a.posts = append(a.posts, body)
		a.service = obj{"serviceId": "service_0f0e0d0c-0b0a-4908-8706-050403020100", "connectorId": "connector_a", "name": body["name"], "type": body["type"], "status": body["status"], "sourceDescriptor": body["sourceDescriptor"]}
		reply(201, obj{"service": a.service})
	case strings.HasPrefix(r.URL.Path, "/v1/remote-access/connector/services/") && r.Method == "PATCH":
		a.patches = append(a.patches, body)
		for k, v := range body {
			a.service[k] = v
		}
		reply(200, obj{"revision": "2"})
	case r.URL.Path == "/v1/remote-access/connector/services":
		items := []any{}
		if a.service != nil {
			items = append(items, a.service)
		}
		reply(200, obj{"items": items, "revision": "1"})
	default:
		reply(503, obj{"error": obj{"code": "stop_here"}})
	}
}

func accountPlatform(t *testing.T) (*connectorPlatform, *accountAPI) {
	store, _ := NewStore(t.TempDir(), roleConnector)
	p, _ := newConnectorPlatform(store, NewRuntime(roleConnector))
	api := &accountAPI{t: t, key: &spaceKey{ID: "AAAAAAAAAAAAAAAAAAAAAA", Bytes: make([]byte, 32)}}
	rand.Read(api.key.Bytes)
	mock := httptest.NewServer(api)
	t.Cleanup(mock.Close)
	p.origin, p.client = mock.URL, mock.Client()
	return p, api
}

func TestPlatformSealsServicePasswordWithSpaceKeyFromBindingQR(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	if err := p.begin(ctx, "NAS"); err != nil {
		t.Fatal(err)
	}
	api.public = qrPublicKey(t, pairingPayload(p.state.Code, p.state.PairingSeed))
	_ = p.sync(ctx)
	if p.state.SpaceKey == nil || p.state.SpaceKey.ID != api.key.ID || p.state.PairingSeed != nil {
		t.Fatal("Space key not received from the binding envelope")
	}
	password := "nas-pässword"
	if err := p.addWithAccount("NAS", "smb", "192.168.1.10", 445, platformAccount{Username: "alice", Domain: "WORKGROUP", Password: &password}, obj{"schemaVersion": 1, "kind": "smb", "application": obj{"scheme": "smb"}}); err != nil {
		t.Fatal(err)
	}
	_ = p.sync(ctx)
	_ = p.sync(ctx)
	if len(api.posts) != 1 || len(api.patches) != 1 {
		t.Fatalf("posts %d patches %d", len(api.posts), len(api.patches))
	}
	registered := api.posts[0]["sourceDescriptor"].(map[string]any)["connection"].(map[string]any)
	if registered["username"] != "alice" || registered["domain"] != "WORKGROUP" || registered["secret"] != nil {
		t.Fatalf("registration %v", registered)
	}
	connection := api.patches[0]["sourceDescriptor"].(map[string]any)["connection"].(map[string]any)
	clear, err := openSpaceSecret(api.key, connection["secret"].(map[string]any), "space_a", "0f0e0d0c-0b0a-4908-8706-050403020100")
	if err != nil || clear != password {
		t.Fatalf("App cannot open the password: %q %v", clear, err)
	}
	for _, body := range append(api.posts, api.patches...) {
		text, _ := json.Marshal(body)
		if strings.Contains(string(text), password) {
			t.Fatal("plaintext password sent to the API")
		}
	}
	view, _ := json.Marshal(p.view())
	if strings.Contains(string(view), password) || !strings.Contains(string(view), `"hasPassword":true`) || !strings.Contains(string(view), `"passwordSynced":true`) {
		t.Fatalf("view %s", view)
	}
	// Editing without a new password keeps it; clearing the username removes the account.
	id := p.state.Targets[0].ID
	if err := p.changeWithAccount(id, "NAS", "smb", "192.168.1.10", 445, false, false, &platformAccount{Username: "bob"}); err != nil {
		t.Fatal(err)
	}
	if p.state.Targets[0].Password != password {
		t.Fatal("password lost on edit")
	}
	_ = p.sync(ctx)
	connection = api.service["sourceDescriptor"].(map[string]any)["connection"].(map[string]any)
	if connection["username"] != "bob" || connection["domain"] != nil || connection["secret"] == nil {
		t.Fatalf("edited connection %v", connection)
	}
	if err := p.changeWithAccount(id, "NAS", "smb", "192.168.1.10", 445, false, false, &platformAccount{}); err != nil {
		t.Fatal(err)
	}
	_ = p.sync(ctx)
	if target := p.state.Targets[0]; target.Password != "" || target.SealedSecret != nil || api.service["sourceDescriptor"].(map[string]any)["connection"] != nil {
		t.Fatal("guest access kept the account")
	}
}

func TestPlatformKeyRequestGivesBoundConnectorTheSpaceKey(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	_ = p.begin(ctx, "NAS")
	_ = p.sync(ctx) // typed code: no envelope
	if p.state.SpaceKey != nil || p.state.MachineToken == "" {
		t.Fatal("unexpected key")
	}
	password := "secret"
	_ = p.addWithAccount("Jelly", "jellyfin", "192.168.1.10", 8096, platformAccount{Username: "alice", Password: &password})
	_ = p.sync(ctx)
	if c := api.service["sourceDescriptor"].(map[string]any)["connection"].(map[string]any); c["username"] != "alice" || c["secret"] != nil {
		t.Fatalf("connection without key %v", c)
	}
	if err := p.beginSpaceKey(ctx, false); err != nil {
		t.Fatal(err)
	}
	view := p.view()
	if view["pairingPurpose"] != "space_key" || view["userCode"] != "KEYCODE234" || view["pairingQR"] == nil {
		t.Fatalf("view %v", view)
	}
	// The link to paste carries the public key like the QR code does.
	api.public = qrPublicKey(t, stringValue(view["pairingLink"]))
	_ = p.sync(ctx)
	if p.state.SpaceKey != nil || p.state.KeyProof == "" {
		t.Fatal("pending request resolved early")
	}
	api.approved = true
	_ = p.sync(ctx)
	if p.state.SpaceKey == nil || p.state.KeyProof != "" || p.state.PairingSeed != nil {
		t.Fatal("key request not completed")
	}
	c := api.service["sourceDescriptor"].(map[string]any)["connection"].(map[string]any)
	if clear, err := openSpaceSecret(api.key, c["secret"].(map[string]any), "space_a", "0f0e0d0c-0b0a-4908-8706-050403020100"); err != nil || clear != password {
		t.Fatalf("sealed after key request: %q %v", clear, err)
	}
	if d := api.service["sourceDescriptor"].(map[string]any); d["kind"] != "jellyfin" || d["application"].(map[string]any)["scheme"] != "http" {
		t.Fatalf("default descriptor %v", d)
	}
}

func TestPlatformServicesAreEditableBeforeBinding(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	password := "secret"
	if err := p.addWithAccount("NAS", "smb", "192.168.1.10", 445, platformAccount{Username: "alice", Password: &password}); err != nil {
		t.Fatal(err)
	}
	if err := p.add("Other", "other_tcp", "192.168.1.11", 8000); err != nil {
		t.Fatal(err)
	}
	id := p.state.Targets[0].ID
	if err := p.changeWithAccount(id, "NAS", "smb", "192.168.1.10", 445, false, false, &platformAccount{Username: "bob"}); err != nil {
		t.Fatal(err)
	}
	if err := p.change(p.state.Targets[1].ID, "", "", "", 0, false, true); err != nil {
		t.Fatal(err)
	}
	if len(p.state.Targets) != 1 || p.state.Targets[0].Username != "bob" || p.state.Targets[0].Password != password {
		t.Fatalf("targets %+v", p.state.Targets)
	}
	_ = p.begin(ctx, "NAS")
	_ = p.sync(ctx)
	if len(api.posts) != 1 || api.posts[0]["name"] != "NAS" {
		t.Fatalf("registrations after binding: %v", api.posts)
	}
}

func TestPlatformPlexPublishesOnlyASealedToken(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	_ = p.begin(ctx, "NAS")
	api.public = qrPublicKey(t, pairingPayload(p.state.Code, p.state.PairingSeed))
	_ = p.sync(ctx)
	token := "plex-token-123"
	if err := p.addWithAccount("Plex", "plex", "192.168.1.10", 32400, platformAccount{Username: "ignored", Password: &token}); err != nil {
		t.Fatal(err)
	}
	_ = p.sync(ctx)
	_ = p.sync(ctx)
	descriptor := api.service["sourceDescriptor"].(map[string]any)
	connection := descriptor["connection"].(map[string]any)
	if descriptor["kind"] != "plex" || connection["username"] != "" {
		t.Fatalf("descriptor %v", descriptor)
	}
	if clear, err := openSpaceSecret(api.key, connection["secret"].(map[string]any), "space_a", "0f0e0d0c-0b0a-4908-8706-050403020100"); err != nil || clear != token {
		t.Fatalf("token %q %v", clear, err)
	}
	empty := ""
	_ = p.changeWithAccount(p.state.Targets[0].ID, "Plex", "plex", "192.168.1.10", 32400, false, false, &platformAccount{Password: &empty})
	_ = p.sync(ctx)
	if d, _ := api.service["sourceDescriptor"].(map[string]any); d != nil && d["connection"] != nil {
		t.Fatal("cleared token still published")
	}
}

func TestPlatformMCPPublishesItsPathAndASealedBearerToken(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	_ = p.begin(ctx, "NAS")
	api.public = qrPublicKey(t, pairingPayload(p.state.Code, p.state.PairingSeed))
	_ = p.sync(ctx)
	token := "mcp-token-123"
	source := obj{"schemaVersion": 1, "kind": "mcp", "application": obj{"scheme": "http", "basePath": "/api/mcp"}}
	if err := p.addWithAccount("IMDb", "mcp", "192.168.1.10", 18820, platformAccount{Username: "ignored", Password: &token}, source); err != nil {
		t.Fatal(err)
	}
	_ = p.sync(ctx)
	_ = p.sync(ctx)
	descriptor := api.service["sourceDescriptor"].(map[string]any)
	connection := descriptor["connection"].(map[string]any)
	app := descriptor["application"].(map[string]any)
	if api.service["type"] != "mcp" || descriptor["kind"] != "mcp" || app["basePath"] != "/api/mcp" || connection["username"] != "" {
		t.Fatalf("service %v", api.service)
	}
	if clear, err := openSpaceSecret(api.key, connection["secret"].(map[string]any), "space_a", "0f0e0d0c-0b0a-4908-8706-050403020100"); err != nil || clear != token {
		t.Fatalf("token %q %v", clear, err)
	}
}

func TestPlatformSFTPServicesPublishTheirAccountOnPort22(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	if p.add("SSH", "other_tcp", "192.168.1.10", 22) == nil {
		t.Fatal("raw SSH published as other TCP")
	}
	password := "secret"
	if err := p.addWithAccount("NAS SFTP", "sftp", "192.168.1.10", 22, platformAccount{Username: "alice", Password: &password}, obj{"schemaVersion": 1, "kind": "sftp", "application": obj{"scheme": "sftp"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSourceDescriptor(obj{"schemaVersion": 1, "kind": "sftp", "application": obj{"scheme": "sftp"}, "localAccess": obj{"mode": "direct_https"}}, "sftp"); err == nil {
		t.Fatal("SFTP LAN entry accepted")
	}
	_ = p.begin(ctx, "NAS")
	api.public = qrPublicKey(t, pairingPayload(p.state.Code, p.state.PairingSeed))
	_ = p.sync(ctx)
	_ = p.sync(ctx)
	d := api.service["sourceDescriptor"].(map[string]any)
	c := d["connection"].(map[string]any)
	if d["kind"] != "sftp" || d["application"].(map[string]any)["scheme"] != "sftp" || c["username"] != "alice" || c["secret"] == nil {
		t.Fatalf("descriptor %v", d)
	}
}

func TestPlatformDropsSupersededSpaceKeyAfterPasswordReset(t *testing.T) {
	p, api := accountPlatform(t)
	ctx := context.Background()
	if err := p.begin(ctx, "NAS"); err != nil {
		t.Fatal(err)
	}
	api.public = qrPublicKey(t, pairingPayload(p.state.Code, p.state.PairingSeed))
	_ = p.sync(ctx)
	password := "nas-password"
	if err := p.addWithAccount("NAS", "smb", "192.168.1.10", 445, platformAccount{Username: "alice", Password: &password}); err != nil {
		t.Fatal(err)
	}
	_ = p.sync(ctx)
	if p.state.SpaceKey == nil || p.state.Targets[0].SealedSecret == nil {
		t.Fatal("fixture not sealed")
	}
	api.Lock()
	api.key = &spaceKey{ID: "BBBBBBBBBBBBBBBBBBBBBB", Bytes: make([]byte, 32)}
	api.Unlock()
	_ = p.sync(ctx)
	if p.state.SpaceKey != nil || p.state.Targets[0].SealedSecret != nil {
		t.Fatal("superseded key retained")
	}
	if p.state.Targets[0].Password != password {
		t.Fatal("local service credential lost")
	}
}
