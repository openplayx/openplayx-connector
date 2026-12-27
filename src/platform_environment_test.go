package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

type environmentTransport func(*http.Request) (*http.Response, error)

func (f environmentTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func environmentResponse(body obj, status int) *http.Response {
	raw, _ := json.Marshal(body)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}
}

func TestPlatformEnvironmentsKeepIdentityRequestsAndServicesSeparate(t *testing.T) {
	store, _ := NewStore(t.TempDir(), roleConnector)
	p, _ := newConnectorPlatform(store, NewRuntime(roleConnector))
	_, _, targets := platformFixture()
	p.state.MachineToken = "production-token"
	p.state.ConnectorID = "connector_a"
	p.state.UserID = "user_a"
	p.state.NodeID = "production-node"
	p.state.HighestRevision = "99"
	p.state.Targets = targets
	p.state.Targets[0].Synced = true
	p.profile = obj{"nodes": []any{obj{"nodeId": "production-node"}}}
	p.planHash = "old-plan"
	p.client.Transport = environmentTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme+"://"+r.URL.Host != platformTestOrigin {
			t.Error("test request sent to wrong origin", r.URL.Host)
		}
		if strings.Contains(r.Header.Get("Authorization"), "production") {
			t.Fatal("production credentials crossed environment")
		}
		switch r.URL.Path {
		case "/v1/remote-access/connector/bindings":
			if r.Header.Get("Authorization") != "" {
				t.Error("pairing sent credentials")
			}
			return environmentResponse(obj{"proof": "test-proof", "userCode": "ABCDEFGH23"}, 201), nil
		case "/v1/remote-access/connector/bindings/claim":
			return environmentResponse(obj{"machineToken": "test-token", "connector": obj{"connectorId": "connector_test", "accountId": "user_test"}}, 201), nil
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("wrong test identity")
		}
		if r.URL.Path == "/v1/remote-access/connector/unbind" {
			return environmentResponse(obj{}, 202), nil
		}
		if r.URL.Path == "/v1/remote-access/connector/services" {
			if r.Method == "GET" {
				return environmentResponse(obj{"items": []any{obj{"serviceId": "test-service", "connectorId": "connector_test", "name": "Jellyfin", "type": "jellyfin", "status": "enabled"}}, "revision": "2"}, 200), nil
			}
			return environmentResponse(obj{"service": obj{"serviceId": "test-service"}, "revision": "2"}, 201), nil
		}
		profile, _, _ := platformFixture()
		profile["connectorId"] = "connector_test"
		profile["accountId"] = "user_test"
		profile["nodes"] = []any{}
		profile["services"] = []any{obj{"serviceId": "test-service", "connectorId": "connector_test", "remotePort": 18001}}
		return environmentResponse(profile, 200), nil
	})
	if err := p.switchEnvironment(platformTest); err != nil {
		t.Fatal(err)
	}
	if p.origin != platformTestOrigin || p.state.MachineToken != "" || p.state.NodeID != "" || p.state.HighestRevision != "" || p.profile != nil || p.planHash != "" {
		t.Fatal("old identity/cache retained")
	}
	if len(p.state.Targets) != 1 || p.state.Targets[0].ServiceID != "" || p.state.Targets[0].ID == targets[0].ID || p.state.Targets[0].Synced {
		t.Fatal("service registration crossed environment")
	}
	if p.state.Targets[0].Host != targets[0].Host {
		t.Fatal("local target not kept as draft")
	}
	if err := p.begin(context.Background(), "Test Connector"); err != nil {
		t.Fatal(err)
	}
	if p.view()["approvalURL"] != nil || p.view()["pairingQR"] == nil {
		t.Fatal("test pairing must use app, not production website")
	}
	if p.state.Targets[0].shared() {
		t.Fatal("services are shared with a new Space without asking")
	}
	if err := p.share(p.state.Targets[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(context.Background()); err == nil || err.Error() != "selected_node_unavailable" {
		t.Fatal("unexpected profile result", err)
	}
	if p.state.MachineToken != "test-token" || p.state.Targets[0].ServiceID != "test-service" {
		t.Fatal("test identity not persisted")
	}
	restarted, err := newConnectorPlatform(store, NewRuntime(roleConnector))
	if err != nil || restarted.origin != platformTestOrigin || restarted.state.MachineToken != "test-token" {
		t.Fatal("test environment did not survive restart", err)
	}
	if err := p.unbind(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := p.switchEnvironment(platformProduction); err != nil {
		t.Fatal(err)
	}
	if p.origin != platformOrigin || p.state.MachineToken != "production-token" || p.state.Targets[0].ServiceID != targets[0].ServiceID || p.state.HighestRevision != "99" {
		t.Fatal("original production binding not restored")
	}
	if !platformBound(store) {
		t.Fatal("CLI bound check ignored active environment")
	}
	if err := p.switchEnvironment(platformTest); err != nil {
		t.Fatal(err)
	}
	if platformBound(store) {
		t.Fatal("test unbind removed wrong environment")
	}
}

func TestPlatformEnvironmentRefusesWrongOriginsAndInvalidState(t *testing.T) {
	store, _ := NewStore(t.TempDir(), roleConnector)
	if err := os.WriteFile(store.file("platform.json"), []byte(`{"schemaVersion":1,"machineToken":"legacy-production-token"}`), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := newConnectorPlatform(store, NewRuntime(roleConnector))
	if err != nil || p.state.MachineToken != "legacy-production-token" {
		t.Fatal("legacy production migration failed", err)
	}
	for _, environment := range []string{"", "https://evil.example", "Production", "staging"} {
		if p.switchEnvironment(environment) == nil {
			t.Fatal("accepted unknown environment", environment)
		}
	}
	if err := os.WriteFile(store.file("platform-test.json"), []byte(`{"schemaVersion":1,"machineToken":"legacy-production-token"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.switchEnvironment(platformTest); err == nil {
		t.Fatal("copied production state accepted as test")
	}
	if p.environment != platformProduction || p.origin != platformOrigin || p.state.MachineToken != "legacy-production-token" {
		t.Fatal("failed switch changed active identity")
	}
	if err := os.Remove(store.file("platform-test.json")); err != nil {
		t.Fatal(err)
	}
	if err := p.switchEnvironment(platformTest); err != nil {
		t.Fatal(err)
	}
	token := "opxe_" + strings.Repeat("A", 43)
	if _, err := p.importEnrollment(enrollmentJSON(platformOrigin, token, time.Now().Add(time.Hour))); err == nil {
		t.Fatal("production enrollment imported into test")
	}
	if _, err := p.importEnrollment(enrollmentJSON("", token, time.Now().Add(time.Hour))); err == nil {
		t.Fatal("originless legacy enrollment imported into test")
	}
	source := store.file("test-enrollment.json")
	if err := os.WriteFile(source, enrollmentJSON(platformTestOrigin, token, time.Now().Add(time.Hour)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := stageEnrollment(source, store); err != nil {
		t.Fatal("CLI did not use selected test origin", err)
	}
	if err := atomicWrite(store.file("platform-environment.json"), platformEnvironmentSelection{Schema: 1, Environment: "https://evil.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := newConnectorPlatform(store, NewRuntime(roleConnector)); err == nil {
		t.Fatal("invalid selector silently fell back to production")
	}
}

func TestPlatformEnvironmentWaitsForOldSyncBeforeSwitch(t *testing.T) {
	store, _ := NewStore(t.TempDir(), roleConnector)
	p, _ := newConnectorPlatform(store, NewRuntime(roleConnector))
	p.state.MachineToken = "old-token"
	entered, release := make(chan struct{}), make(chan struct{})
	p.client.Transport = environmentTransport(func(*http.Request) (*http.Response, error) {
		close(entered)
		<-release
		return environmentResponse(obj{}, 503), nil
	})
	synced := make(chan struct{})
	go func() { _ = p.sync(context.Background()); close(synced) }()
	<-entered
	switched := make(chan error, 1)
	go func() { switched <- p.switchEnvironment(platformTest) }()
	select {
	case <-switched:
		t.Fatal("environment changed while old request was in flight")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-synced
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	if p.environment != platformTest || p.state.MachineToken != "" || p.profile != nil {
		t.Fatal("old sync restored production identity after switch")
	}
}
