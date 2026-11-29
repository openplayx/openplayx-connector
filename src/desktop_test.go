package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/pkg/transport"
)

func TestDesktopLaunchLoginIsLocalSingleUseAndRequiresCSRF(t *testing.T) {
	f := newFixture(t, roleConnector)
	server := startServer(t, f.store, f.saved["management"].(obj), "127.0.0.1:0")
	if err := server.prepareDesktop(); err != nil {
		t.Fatal(err)
	}
	record, err := readObj(f.store.file("desktop.json"))
	if err != nil {
		t.Fatal(err)
	}
	target := stringValue(record["url"])
	token := strings.SplitN(target, "#launch=", 2)[1]
	c := &client{t: t, base: strings.Split(target, "/desktop")[0], host: server.listener.Addr().String()}
	c.origin = c.base
	if status, _, _ := c.request("POST", "/api/desktop/login", obj{"token": "wrong"}, nil); status != 401 {
		t.Fatalf("invalid token: %d", status)
	}
	status, data, response := c.request("POST", "/api/desktop/login", obj{"token": token}, nil)
	if status != 200 {
		t.Fatalf("desktop login: %d %v", status, data)
	}
	c.cookie = strings.Split(response.Header.Get("Set-Cookie"), ";")[0]
	if status, _, _ := c.request("POST", "/api/desktop/login", obj{"token": token}, nil); status != 401 {
		t.Fatalf("replayed token: %d", status)
	}
	if status, _, _ := c.request("GET", "/api/desktop", nil, nil); status != 200 {
		t.Fatalf("session not established: %d", status)
	}
	if status, _, _ := c.request("POST", "/api/desktop/stop", obj{}, nil); status != 403 {
		t.Fatalf("stop without CSRF: %d", status)
	}
	raw, _ := os.ReadFile(f.store.file("desktop.json"))
	if strings.Contains(string(raw), token) {
		t.Fatal("consumed launch token remained on disk")
	}
	// A valid but expired credential cannot mint a session.
	server.desktop.token, server.desktop.expires = token, time.Now().Add(-time.Second)
	if status, _, _ := c.request("POST", "/api/desktop/login", obj{"token": token}, nil); status != 401 {
		t.Fatalf("expired token: %d", status)
	}
}

func TestDesktopFileLockExcludesSecondInstance(t *testing.T) {
	path := t.TempDir() + "/instance.lock"
	unlock, err := lockFile(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	second, err := lockFile(path, true)
	if err == nil {
		second()
		t.Fatal("second instance acquired live lock")
	}
}

func TestSystemCASelectorKeepsVerificationEnabled(t *testing.T) {
	config, err := transport.NewClientTLSConfig("", "", "@system", "relay.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if config.InsecureSkipVerify || config.RootCAs == nil || config.ServerName != "relay.example.com" {
		t.Fatal("system CA did not enable hostname and certificate verification")
	}
}

func TestDesktopReopenAndEnrollmentStayAuthenticated(t *testing.T) {
	f := newFixture(t, roleConnector)
	server := startServer(t, f.store, f.saved["management"].(obj), "127.0.0.1:0")
	if err := server.prepareDesktop(); err != nil {
		t.Fatal(err)
	}
	platform, err := newConnectorPlatform(f.store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	server.platform = platform
	c := &client{t: t, base: "http://" + server.listener.Addr().String(), host: server.listener.Addr().String()}
	c.origin = c.base
	if status, _, _ := c.request("POST", "/api/desktop/open", obj{"token": "wrong"}, nil); status != 401 {
		t.Fatalf("untrusted reopen: %d", status)
	}
	status, data, _ := c.request("POST", "/api/desktop/open", obj{"token": server.desktop.ownerToken}, nil)
	if status != 200 {
		t.Fatalf("owner reopen: %d %v", status, data)
	}
	status, sessionData, response := c.request("POST", "/api/desktop/login", obj{"token": data["token"]}, nil)
	if status != 200 {
		t.Fatalf("fresh launch login: %d", status)
	}
	c.cookie = strings.Split(response.Header.Get("Set-Cookie"), ";")[0]
	enrollment := obj{"schemaVersion": 1, "type": enrollmentType, "api": platform.origin, "name": "Desktop test", "enrollmentToken": "opxe_" + strings.Repeat("a", 43), "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if status, _, _ := c.request("POST", "/api/desktop/enroll", obj{"enrollment": enrollment}, nil); status != 403 {
		t.Fatalf("import without CSRF: %d", status)
	}
	c.csrf = sessionData["csrfToken"].(string)
	status, data, _ = c.request("POST", "/api/desktop/enroll", obj{"enrollment": enrollment}, nil)
	if status != 200 {
		t.Fatalf("import: %d %v", status, data)
	}
	if platform.state.Proof != enrollment["enrollmentToken"] || platform.state.Enrollment != "Desktop test" {
		t.Fatal("enrollment not persisted")
	}
	if strings.Contains(canonical(data), enrollment["enrollmentToken"].(string)) {
		t.Fatal("enrollment token returned to browser")
	}
	platform.state.MachineToken = "already-bound"
	if status, _, _ := c.request("POST", "/api/desktop/enroll", obj{"enrollment": enrollment}, nil); status != 400 {
		t.Fatalf("replaced bound identity: %d", status)
	}
}
