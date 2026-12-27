package main

import (
	"strings"
	"testing"
	"time"
)

func desktopTestPlatform(t *testing.T) *connectorPlatform {
	store, _ := NewStore(t.TempDir(), roleConnector)
	p, err := newConnectorPlatform(store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDesktopServiceCounts(t *testing.T) {
	p := desktopTestPlatform(t)
	yes, no := true, false
	seen := &remoteAccess{At: time.Now()}
	p.state.MachineToken = "private-machine-token"
	p.state.Targets = []platformTarget{
		{ID: "a", Name: "NAS", Type: "smb", Password: "private-password", Shared: &yes, Remote: seen},
		{ID: "b", Name: "Jellyfin", Type: "jellyfin", Shared: &yes},
		{ID: "c", Name: "Local", Type: "webdav", Shared: &no},
		{ID: "d", Name: "Off", Type: "plex", Shared: &yes, Disabled: true, Remote: seen},
		{ID: "e", Name: "Gone", Type: "plex", Deleted: true},
	}
	reply := p.desktopServices()
	if reply["bound"] != true || reply["localTotal"] != 3 || reply["sharedTotal"] != 2 || reply["remoteVerified"] != 1 || len(reply["services"].([]obj)) != 4 {
		t.Fatalf("%v", reply)
	}
	if text := canonical(reply); strings.Contains(text, "private-") {
		t.Fatal("secret in the summary")
	}
	if checkState(nil) != "" || checkState(obj{"state": "passed"}) != "passed" || checkState((*struct{ State string })(nil)) != "" {
		t.Fatal("check state")
	}
	status := (&ManagerServer{store: p.store, platform: p}).desktopSummary()
	if status["localTotal"] != 3 || status["remoteVerified"] != 1 || status["services"] != nil {
		t.Fatalf("native status %v", status)
	}
}

func TestDesktopMenuCounts(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.UTF-8")
	local, remote := desktopCounts(obj{"localAvailable": 2.0, "localTotal": 3.0, "remoteVerified": 0.0, "sharedTotal": 2.0})
	if local != "Available locally: 2/3" || remote != "Verified remotely: 0/2" {
		t.Fatal(local, remote)
	}
	if local, remote = desktopCounts(nil); local != "" || remote != "" {
		t.Fatal("counts without a status", local, remote)
	}
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	if local, _ = desktopCounts(obj{"localAvailable": 1.0, "localTotal": 1.0}); !hasHan(local) || !strings.HasSuffix(local, "1/1") {
		t.Fatal(local)
	}
}
