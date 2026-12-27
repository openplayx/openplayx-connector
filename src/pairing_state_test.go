package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// pairingAPI issues numbered codes; claim decides what a claim answers.
type pairingAPI struct {
	sync.Mutex
	issued int
	down   bool
	claim  string // pending | refused
	names  []string
}

func (a *pairingAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.Lock()
	defer a.Unlock()
	var body obj
	_ = json.NewDecoder(r.Body).Decode(&body)
	reply := func(status int, value obj) { w.WriteHeader(status); json.NewEncoder(w).Encode(value) }
	switch path := strings.TrimPrefix(r.URL.Path, "/v1/remote-access/connector"); {
	case a.down:
		reply(503, obj{"error": obj{"code": "unavailable"}})
	case path == "/bindings" || path == "/space-key/requests":
		a.issued++
		a.names = append(a.names, stringValue(body["name"]))
		reply(201, obj{"proof": "proof-" + strconv.Itoa(a.issued), "userCode": "CODE" + strconv.Itoa(a.issued)})
	case strings.HasSuffix(path, "/claim") && a.claim == "refused":
		reply(400, obj{"error": obj{"code": "invalid_challenge"}})
	case strings.HasSuffix(path, "/claim"):
		reply(202, obj{"status": "pending"})
	default:
		reply(503, obj{"error": obj{"code": "stop_here"}})
	}
}

func pairingPlatform(t *testing.T) (*connectorPlatform, *pairingAPI) {
	store, _ := NewStore(t.TempDir(), roleConnector)
	p, err := newConnectorPlatform(store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	api := &pairingAPI{}
	mock := httptest.NewServer(api)
	t.Cleanup(mock.Close)
	p.origin, p.client = mock.URL, mock.Client()
	return p, api
}

func wantPairing(t *testing.T, p *connectorPlatform, state, purpose string) {
	t.Helper()
	pairing := p.view()["pairing"].(obj)
	if pairing["state"] != state || stringValue(pairing["purpose"]) != purpose || (pairing["expiresAt"] != nil) != (state == "waiting") {
		t.Fatalf("pairing %v, want %s %s", pairing, state, purpose)
	}
}

// Nothing of an ended code may stay, in memory or on disk.
func wantNoPairingKeys(t *testing.T, p *connectorPlatform) {
	t.Helper()
	if p.state.PairingSeed != nil || p.state.Proof != "" || p.state.Code != "" || p.state.KeyProof != "" || p.state.KeyCode != "" {
		t.Fatal("pairing secrets kept in memory")
	}
	raw, err := os.ReadFile(p.store.file(platformStateFile(p.environment)))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"pairingSeed", `"proof"`, "userCode", "keyProof", "keyCode"} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("%s kept on disk: %s", field, raw)
		}
	}
}

// Both purposes go through the same states.
func TestPairingTransitions(t *testing.T) {
	ctx := context.Background()
	for _, purpose := range []string{pairingBind, pairingSpaceKey} {
		t.Run(purpose, func(t *testing.T) {
			p, api := pairingPlatform(t)
			begin := func(renew bool) error { return p.beginPairing(ctx, "NAS", renew) }
			expires, code := &p.state.ExpiresAt, &p.state.Code
			if purpose == pairingSpaceKey {
				p.state.MachineToken, p.state.ConnectorID = "token", "connector_a"
				begin = func(renew bool) error { return p.beginSpaceKey(ctx, renew) }
				expires, code = &p.state.KeyExpiresAt, &p.state.KeyCode
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			wantPairing(t, p, "none", "")

			must(begin(false))
			must(begin(false)) // a second click keeps the code on screen
			_ = p.sync(ctx)
			wantPairing(t, p, "waiting", purpose)
			if *code != "CODE1" || p.state.PairingSeed == nil {
				t.Fatalf("code %q", *code)
			}

			seed := string(p.state.PairingSeed)
			must(begin(true))
			if *code != "CODE2" || string(p.state.PairingSeed) == seed {
				t.Fatal("renew kept the old code or key")
			}
			// A failed renewal keeps the working code.
			api.down = true
			if begin(true) == nil || *code != "CODE2" {
				t.Fatal("failed renewal lost the code")
			}
			wantPairing(t, p, "waiting", purpose)
			api.down = false

			*expires = time.Now().Add(-time.Second)
			wantPairing(t, p, "expired", purpose)
			_ = p.sync(ctx)
			wantPairing(t, p, "expired", purpose)
			wantNoPairingKeys(t, p)

			must(begin(false))
			wantPairing(t, p, "waiting", purpose)
			api.claim = "refused"
			_ = p.sync(ctx)
			wantPairing(t, p, "rejected", purpose)
			wantNoPairingKeys(t, p)

			// Refused at the very end of its time: that is an expiry.
			must(begin(false))
			*expires = time.Now().Add(time.Second)
			_ = p.sync(ctx)
			wantPairing(t, p, "expired", purpose)
			wantNoPairingKeys(t, p)

			api.claim = ""
			must(begin(false))
			must(p.cancelPairing())
			wantPairing(t, p, "none", "")
			wantNoPairingKeys(t, p)
		})
	}
}

func TestPairingRoutesRenewWithTheSavedName(t *testing.T) {
	p, api := pairingPlatform(t)
	call := func(route string, data obj) error {
		_, err := platformRoutes[route].handle(p, httptest.NewRequest("POST", "/", nil), data)
		return err
	}
	if err := call("POST /api/platform/bind", obj{"name": " NAS "}); err != nil {
		t.Fatal(err)
	}
	if err := call("POST /api/platform/bind", obj{"renew": true}); err != nil {
		t.Fatal(err)
	}
	if len(api.names) != 2 || api.names[0] != "NAS" || api.names[1] != "NAS" {
		t.Fatalf("names %v", api.names)
	}
	if err := call("POST /api/platform/space-key", obj{}); err == nil || err.Error() != "connector_not_bound" {
		t.Fatal(err)
	}
	if err := call("POST /api/platform/pairing/cancel", obj{}); err != nil {
		t.Fatal(err)
	}
	wantNoPairingKeys(t, p)
	if err := call("POST /api/platform/bind", obj{}); err == nil || err.Error() != "invalid_name" {
		t.Fatal(err)
	}
}

// The end of one code must not show up after a bind or an environment switch.
func TestPairingEndBelongsToItsPurposeAndEnvironment(t *testing.T) {
	p, _ := pairingPlatform(t)
	if err := p.endPairing(pairingBind, "expired"); err != nil {
		t.Fatal(err)
	}
	wantPairing(t, p, "expired", pairingBind)
	p.environment = platformTest
	wantPairing(t, p, "none", "")
	p.environment = platformProduction
	p.state.MachineToken = "token"
	wantPairing(t, p, "none", "")
}

// The page can read the state while the API is slow to issue a code.
func TestPairingRequestDoesNotBlockTheView(t *testing.T) {
	p, _ := pairingPlatform(t)
	asked, answer := make(chan struct{}), make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		<-answer
		w.Write([]byte(`{"proof":"proof","userCode":"CODE"}`))
	}))
	defer mock.Close()
	p.origin, p.client = mock.URL, mock.Client()
	done := make(chan error)
	go func() { done <- p.beginPairing(context.Background(), "NAS", false) }()
	<-asked
	wantPairing(t, p, "none", "")
	close(answer)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantPairing(t, p, "waiting", pairingBind)
}
