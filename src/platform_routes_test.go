package main

import "testing"

func editableService(t *testing.T, target platformTarget) *connectorPlatform {
	t.Helper()
	store, err := NewStore(t.TempDir(), roleConnector)
	if err != nil {
		t.Fatal(err)
	}
	p, err := newConnectorPlatform(store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	p.state.Targets = []platformTarget{target}
	return p
}

func TestSavedPasswordStaysWithItsAddress(t *testing.T) {
	p := editableService(t, platformTarget{ID: "a", Name: "NAS", Type: "smb", Host: "192.168.1.10", Port: 445, Username: "bob", Password: "secret"})
	move := func(host string, password *string) error {
		return p.changeWithAccount("a", "NAS", "smb", host, 445, false, false, &platformAccount{Username: "bob", Password: password})
	}
	if err := move("192.168.1.11", nil); err == nil || err.Error() != "password_missing" {
		t.Fatalf("saved password was kept for a new address: %v", err)
	}
	if p.state.Targets[0].Host != "192.168.1.10" {
		t.Fatal("refused change was stored")
	}
	again := "secret"
	if err := move("192.168.1.11", &again); err != nil {
		t.Fatal(err)
	}
	if err := move("192.168.1.11", nil); err != nil || p.state.Targets[0].Password != "secret" {
		t.Fatalf("same address must keep the password: %v", err)
	}
}

func TestToolLimitsAreNotLostSilentlyOverHTTPS(t *testing.T) {
	shared := true
	p := editableService(t, platformTarget{ID: "a", Name: "Tools", Type: "mcp", Host: "192.168.1.10", Port: 8443, Shared: &shared, Tools: &toolPolicy{Allowed: []string{"search"}}})
	if err := p.changeWithAccount("a", "Tools", "mcp", "192.168.1.10", 8443, false, false, &platformAccount{}, obj{"schemaVersion": 1, "kind": "mcp", "application": map[string]any{"scheme": "https", "tlsServerName": "tools.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if target := p.state.Targets[0]; target.shared() || target.Tools != nil {
		t.Fatalf("still shared without limits: %+v", target)
	}
}
