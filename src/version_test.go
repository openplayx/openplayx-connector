package main

import "testing"

func TestVersionIsPublicAndMinimal(t *testing.T) {
	store, err := NewStore(t.TempDir(), roleConnector)
	if err != nil {
		t.Fatal(err)
	}
	server := startServer(t, store, store.blank()["management"].(obj), "127.0.0.1:0")
	authority := server.listener.Addr().String()
	c := &client{t: t, base: "http://" + authority, host: authority, origin: "http://" + authority}
	status, body, _ := c.request("GET", "/api/version", nil, nil)
	if status != 200 || len(body) != 3 || body["name"] != binaryName() || body["version"] != version || body["commit"] != commit {
		t.Fatalf("version: %d %v", status, body)
	}
	if status, _, _ = c.request("GET", "/api/status", nil, nil); status != 401 {
		t.Fatalf("status must still require sign-in, got %d", status)
	}
}
