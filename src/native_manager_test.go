//go:build !windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for the programs of a service.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "service-exec" {
		err := cmdServiceExec(os.Args[2:])
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) > 3 && os.Args[1] == "fake-service" {
		// fake-service <port> <data folder> <version>
		if exists(filepath.Join(os.Args[3], "refuse-"+os.Args[4])) {
			os.Exit(3)
		}
		fmt.Println("listening, password", os.Getenv("FAKE_PASSWORD"), "own settings", os.Getenv("OPENPLAYX_CONNECTOR_ADMIN_PASSWORD"))
		_ = os.WriteFile(filepath.Join(os.Args[3], "written-by"), []byte(os.Args[4]), 0o600)
		_ = http.ListenAndServe("127.0.0.1:"+os.Args[2], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/crash" {
				os.Exit(4)
			}
			fmt.Fprint(w, os.Args[4])
		}))
		os.Exit(5)
	}
	os.Exit(m.Run())
}

type fakeServices struct {
	*nativeManager
	t      *testing.T
	store  *Store
	server *httptest.Server
	// hold makes downloads of a service wait until the channel is closed.
	hold map[string]chan struct{}
	end  func()
}

func fakeRelease(server *httptest.Server, id, version string) nativeRelease {
	content := fakeProgram(version)
	sum := sha256.Sum256([]byte(content))
	return nativeRelease{Version: version, Platforms: map[string][]nativePackage{"test/any": {{Name: "main", URL: server.URL + "/" + id + "/" + version, Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:]), Format: "file", Binary: "program"}}}}
}

func fakeProgram(version string) string {
	return "#!/bin/sh\nexec \"$FAKE_PROGRAM\" fake-service \"$@\" " + version + "\n"
}

func newFakeServices(t *testing.T) *fakeServices {
	t.Helper()
	previous := maps.Clone(nativeSoftwareByID)
	t.Cleanup(func() { nativeSoftwareByID = previous })
	nativeSoftwareByID = maps.Clone(previous)
	executable, _ := os.Executable()
	for i, id := range nativeOrder {
		software := nativeSoftware{id: id, name: previous[id].name, folder: previous[id].folder, page: true, ports: []nativePort{{"web", 41000 + 100*i}},
			configure: func(nativeRun) error { return nil },
			processes: func(r nativeRun) []nativeProcess {
				return []nativeProcess{{name: id, path: r.packages["main"], args: []string{strconv.Itoa(r.Ports["web"]), r.data}, env: []string{"FAKE_PROGRAM=" + executable, "FAKE_PASSWORD=" + r.Password}, ready: answers(r.Ports["web"], "/", 200)}}
			},
			target: previous[id].target}
		nativeSoftwareByID[id] = software
	}
	f := &fakeServices{t: t, hold: map[string]chan struct{}{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, rest, _ := strings.Cut(r.URL.Path, "/")
		id, version, _ := strings.Cut(rest, "/")
		if wait := f.hold[id]; wait != nil {
			select {
			case <-wait:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, fakeProgram(version))
	}))
	t.Cleanup(f.server.Close)
	var err error
	if f.store, err = NewStore(t.TempDir(), roleConnector); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fakeServices) boot(version string) {
	f.t.Helper()
	n, err := newNativeManager(f.store)
	if err != nil {
		f.t.Fatal(err)
	}
	n.platform, n.backoff, n.releases = "test/any", 10*time.Millisecond, map[string]nativeRelease{}
	for _, id := range nativeOrder {
		n.releases[id] = fakeRelease(f.server, id, version)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); n.run(ctx) }()
	stopped := false
	f.nativeManager, f.end = n, func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	f.t.Cleanup(f.end)
}

func (f *fakeServices) until(what string, ready func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ready(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out: %s\n%v", what, f.view())
		}
	}
}

func (f *fakeServices) phaseOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.units[id].phase
}

func (f *fakeServices) item(id string) nativeItem {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state.Job != nil {
		for _, item := range f.state.Job.Items {
			if item.ID == id {
				return item
			}
		}
	}
	return nativeItem{}
}

func (f *fakeServices) answer(id string) string {
	s, _ := f.service(id)
	raw, _ := call(context.Background(), "GET", loopbackURL(s.Ports["web"], "/"), nil, nil)
	return string(raw)
}

func (f *fakeServices) add(id string) {
	f.t.Helper()
	if err := f.install(nativeRequest{items: []string{id}, folder: filepath.Join(f.t.TempDir(), "files")}); err != nil {
		f.t.Fatal(err)
	}
	f.until("install "+id, func() bool { return f.item(id).State == "ready" })
}

func TestBundleKeepsGoingAndStaysIndependent(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	broken := f.releases["qbittorrent"].Platforms["test/any"]
	broken[0].SHA256 = strings.Repeat("0", 64)
	media := filepath.Join(t.TempDir(), "Media")
	if err := f.install(nativeRequest{items: nativeBundle, bundle: true, folder: media}); err != nil {
		t.Fatal(err)
	}
	f.until("bundle", func() bool { return f.item("prowlarr").State == "ready" })
	if item := f.item("qbittorrent"); item.State != "failed" || item.Code != "checksum_mismatch" {
		t.Fatalf("%+v", item)
	}
	if f.item("jellyfin").State != "ready" || f.answer("jellyfin") != "1" {
		t.Fatal("a failed service affected another one")
	}
	if s, _ := f.service("jellyfin"); s.Folder != media {
		t.Fatal(s.Folder)
	}
	if s, _ := f.service("qbittorrent"); s.Folder != filepath.Join(media, "downloads") {
		t.Fatal(s.Folder)
	}
	broken[0] = fakeRelease(f.server, "qbittorrent", "1").Platforms["test/any"][0]
	if err := f.retryInstall("qbittorrent"); err != nil {
		t.Fatal(err)
	}
	f.until("retry", func() bool { return f.item("qbittorrent").State == "ready" })
	if err := f.install(nativeRequest{items: []string{"jellyfin"}}); err == nil || err.Error() != "already_installed" {
		t.Fatal(err)
	}
	if exists(f.downloads()) {
		f.until("downloads removed", func() bool { return !exists(f.downloads()) })
	}
}

func TestCancelKeepsReadyServices(t *testing.T) {
	f := newFakeServices(t)
	f.hold["qbittorrent"] = make(chan struct{})
	f.boot("1")
	if err := f.install(nativeRequest{items: nativeBundle, bundle: true, folder: filepath.Join(t.TempDir(), "m")}); err != nil {
		t.Fatal(err)
	}
	f.until("second item", func() bool { return f.item("qbittorrent").State == "installing" })
	if err := f.cancelInstall(); err != nil {
		t.Fatal(err)
	}
	f.until("cancelled", func() bool { _, ok := f.service("qbittorrent"); return !ok })
	if f.item("prowlarr").State != "cancelled" || f.item("jellyfin").State != "ready" || f.answer("jellyfin") != "1" {
		t.Fatal(f.view())
	}
	if exists(f.serviceDir("qbittorrent")) {
		t.Fatal("files of the cancelled service are still there")
	}
}

func TestInstallationContinuesAfterRestart(t *testing.T) {
	f := newFakeServices(t)
	wait := make(chan struct{})
	f.hold["prowlarr"] = wait
	f.boot("1")
	if err := f.install(nativeRequest{items: nativeBundle, bundle: true, folder: filepath.Join(t.TempDir(), "m")}); err != nil {
		t.Fatal(err)
	}
	f.until("third item", func() bool { return f.item("prowlarr").State == "installing" })
	before, _ := f.service("prowlarr")
	f.end()
	if f.answer("jellyfin") != "" {
		t.Fatal("a program outlived the Connector")
	}
	close(wait)
	f.boot("1")
	f.until("continued", func() bool {
		return f.item("prowlarr").State == "ready" && f.phaseOf("jellyfin") == "running" && f.phaseOf("qbittorrent") == "running"
	})
	if after, _ := f.service("prowlarr"); after.Password != before.Password {
		t.Fatal("the credentials changed")
	}
}

func TestCrashedServiceIsRestartedThenGivenUp(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	f.add("prowlarr")
	s, _ := f.service("prowlarr")
	_, _ = call(context.Background(), "GET", loopbackURL(s.Ports["web"], "/crash"), nil, nil)
	f.until("restarted", func() bool { return f.answer("prowlarr") == "1" && f.phaseOf("prowlarr") == "running" })
	refuse := filepath.Join(f.serviceDir("prowlarr"), "data", "refuse-1")
	if err := os.WriteFile(refuse, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = call(context.Background(), "GET", loopbackURL(s.Ports["web"], "/crash"), nil, nil)
	f.until("given up", func() bool { return f.phaseOf("prowlarr") == "failed" })
	_ = os.Remove(refuse)
	if err := f.start("prowlarr"); err != nil {
		t.Fatal(err)
	}
	f.until("started by hand", func() bool { return f.phaseOf("prowlarr") == "running" })
}

func TestStoppedServiceStaysStopped(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	f.add("prowlarr")
	if err := f.stop("prowlarr"); err != nil {
		t.Fatal(err)
	}
	f.until("stopped", func() bool { return f.phaseOf("prowlarr") == "stopped" })
	f.end()
	f.boot("1")
	time.Sleep(200 * time.Millisecond)
	if f.answer("prowlarr") != "" || f.phaseOf("prowlarr") != "stopped" {
		t.Fatal("a stopped service was started")
	}
}

func TestUpdateRollsBack(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	f.add("prowlarr")
	data := filepath.Join(f.serviceDir("prowlarr"), "data")
	if err := os.WriteFile(filepath.Join(data, "refuse-2"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.end()
	f.boot("2")
	f.until("old version runs", func() bool { return f.answer("prowlarr") == "1" && f.phaseOf("prowlarr") == "running" })
	if err := f.update("prowlarr"); err != nil {
		t.Fatal(err)
	}
	f.until("rolled back", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.units["prowlarr"].notice == "update_rolled_back" && f.units["prowlarr"].phase == "running"
	})
	if s, _ := f.service("prowlarr"); s.Version != "1" || s.Previous != "" || f.answer("prowlarr") != "1" {
		t.Fatalf("%+v", s)
	}
	_ = os.Remove(filepath.Join(data, "refuse-2"))
	if err := f.update("prowlarr"); err != nil {
		t.Fatal(err)
	}
	f.until("updated", func() bool { return f.answer("prowlarr") == "2" && f.phaseOf("prowlarr") == "running" })
	if s, _ := f.service("prowlarr"); s.Version != "2" || exists(filepath.Join(f.serviceDir("prowlarr"), "app", "1")) || exists(f.backup("prowlarr")) {
		t.Fatalf("%+v", s)
	}
	if err := f.update("prowlarr"); err == nil || err.Error() != "up_to_date" {
		t.Fatal(err)
	}
}

func TestInterruptedUpdateGoesBack(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	f.add("prowlarr")
	f.end()
	// What an update that lost its power halfway leaves behind.
	data := filepath.Join(f.serviceDir("prowlarr"), "data")
	if err := errors.Join(copyTree(context.Background(), data, f.backup("prowlarr")), os.WriteFile(filepath.Join(data, "half"), nil, 0o600),
		f.change("prowlarr", func(s *nativeService) { s.Version, s.Previous = "2", "1" })); err != nil {
		t.Fatal(err)
	}
	f.boot("2")
	f.until("recovered", func() bool { return f.phaseOf("prowlarr") == "running" })
	if f.answer("prowlarr") != "1" || exists(filepath.Join(data, "half")) {
		t.Fatal("the new version or its data is still in use")
	}
}

func TestUninstallKeepsWhatItPromises(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	f.add("qbittorrent")
	s, _ := f.service("qbittorrent")
	film := filepath.Join(s.Folder, "film.mkv")
	if err := os.WriteFile(film, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gone := func() bool { return f.phaseOf("qbittorrent") == "stopped" && len(f.installed()) == 0 }
	if err := f.uninstall("qbittorrent", false); err != nil {
		t.Fatal(err)
	}
	f.until("uninstalled", gone)
	if f.answer("qbittorrent") != "" || exists(filepath.Join(f.serviceDir("qbittorrent"), "app")) || !exists(filepath.Join(f.serviceDir("qbittorrent"), "data")) || !exists(film) {
		t.Fatal("wrong files kept")
	}
	if err := f.install(nativeRequest{items: []string{"qbittorrent"}, folder: s.Folder}); err != nil {
		t.Fatal(err)
	}
	f.until("installed again", func() bool { return f.item("qbittorrent").State == "ready" })
	if again, _ := f.service("qbittorrent"); again.Password != s.Password {
		t.Fatal("the kept settings were not used")
	}
	if err := f.uninstall("qbittorrent", true); err != nil {
		t.Fatal(err)
	}
	f.until("removed", func() bool { _, ok := f.service("qbittorrent"); return !ok && gone() })
	if exists(f.serviceDir("qbittorrent")) || !exists(film) {
		t.Fatal("wrong files removed")
	}
}

func TestPortsMoveAside(t *testing.T) {
	f := newFakeServices(t)
	busy := httptest.NewUnstartedServer(nil)
	busy.Start()
	defer busy.Close()
	port, _ := strconv.Atoi(busy.URL[strings.LastIndex(busy.URL, ":")+1:])
	software := nativeSoftwareByID["prowlarr"]
	software.ports = []nativePort{{"web", port}}
	nativeSoftwareByID["prowlarr"] = software
	f.boot("1")
	f.add("prowlarr")
	if s, _ := f.service("prowlarr"); s.Ports["web"] <= port {
		t.Fatalf("%+v, %d is taken", s.Ports, port)
	}
}

// The address of an installed service is in use elsewhere: a port that is busy
// for a moment must not move it.
func TestBrieflyBusyPortIsKept(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	f.add("prowlarr")
	before, _ := f.service("prowlarr")
	if err := f.stop("prowlarr"); err != nil {
		t.Fatal(err)
	}
	f.until("stopped", func() bool { return f.phaseOf("prowlarr") == "stopped" })
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(before.Ports["web"])))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(500*time.Millisecond, func() { listener.Close() })
	if err := f.start("prowlarr"); err != nil {
		t.Fatal(err)
	}
	f.until("running", func() bool { return f.phaseOf("prowlarr") == "running" })
	if after, _ := f.service("prowlarr"); after.Ports["web"] != before.Ports["web"] {
		t.Fatalf("moved from %d to %d", before.Ports["web"], after.Ports["web"])
	}
}

func TestSecretsStayPrivate(t *testing.T) {
	t.Setenv("OPENPLAYX_CONNECTOR_ADMIN_PASSWORD", "admin-secret")
	f := newFakeServices(t)
	f.boot("1")
	f.add("prowlarr")
	s, _ := f.service("prowlarr")
	text, err := f.logText("prowlarr")
	if err != nil || !strings.Contains(text, "listening, password ***") || strings.Contains(text, s.Password) || strings.Contains(text, "admin-secret") {
		t.Fatal(text, err)
	}
	view, _ := encodeJSON(f.view())
	if strings.Contains(string(view), s.Password) || strings.Contains(string(view), s.Token) {
		t.Fatal("the view contains credentials")
	}
	if info, err := os.Stat(f.store.file(nativeStateFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode(), err)
	}
}

func TestMediaFolders(t *testing.T) {
	f := newFakeServices(t)
	f.boot("1")
	for _, folder := range []string{"relative", "/", f.store.dir, filepath.Dir(f.store.dir), filepath.Join(f.store.dir, "services"), "/tmp/a\nb"} {
		if _, err := f.cleanMediaFolder(folder); err == nil {
			t.Errorf("accepted %q", folder)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if folder, err := f.cleanMediaFolder("~/Movies/"); err != nil || folder != filepath.Join(home, "Movies") {
		t.Error(folder, err)
	}
	// Other programs of the user have to read the files.
	folder := filepath.Join(home, "a", "b")
	if err := f.prepareFolder(folder); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(filepath.Dir(folder)); info.Mode().Perm() != 0o755 {
		t.Error(info.Mode())
	}
	// An unplugged disk is not replaced by an empty folder.
	f.add("qbittorrent")
	s, _ := f.service("qbittorrent")
	if err := os.RemoveAll(s.Folder); err != nil {
		t.Fatal(err)
	}
	if err := f.start("qbittorrent"); err != nil {
		t.Fatal(err)
	}
	f.until("missing folder", func() bool { return f.phaseOf("qbittorrent") == "failed" })
	if exists(s.Folder) {
		t.Error("the folder was created again")
	}
}

func TestManagedServicesInTheList(t *testing.T) {
	f := newFakeServices(t)
	p, err := newConnectorPlatform(f.store, NewRuntime(roleConnector))
	if err != nil {
		t.Fatal(err)
	}
	n := p.native
	n.state.Services["qbittorrent"] = &nativeService{ID: "qbittorrent", Installed: true, Token: "token", Ports: map[string]int{"web": 18780}}
	n.state.Services["prowlarr"] = &nativeService{ID: "prowlarr", Installed: true, Token: "key", Ports: map[string]int{"web": 9696}}
	p.state.Targets = []platformTarget{{ID: "own", Name: "Prowlarr", Type: "mcp", Host: "192.168.1.5", Port: 9696}}
	reconcile := func() []platformTarget {
		t.Helper()
		if err := p.reconcileManaged(); err != nil {
			t.Fatal(err)
		}
		return slices.Clone(p.state.Targets)
	}
	targets := reconcile()
	if len(targets) != 3 || targets[1].shared() || targets[2].Name != "Prowlarr 2" || targets[2].DownloadTargetID != targets[1].ID || targets[2].AdapterToken == "" || targets[1].Password != "token" {
		t.Fatalf("%+v", targets)
	}
	// Reading the file back must not look like a change.
	state, _, err := loadPlatformState(f.store, p.environment)
	if err != nil {
		t.Fatal(err)
	}
	p.state = state
	for i := range p.state.Targets {
		p.state.Targets[i].Synced = true
	}
	if targets = reconcile(); !targets[1].Synced || !targets[2].Synced {
		t.Fatal("an unchanged service was marked as changed")
	}
	p.state.Targets[1].ServiceID = "service_1"
	n.state.Services["prowlarr"].Ports["web"] = 9700
	n.state.Services["qbittorrent"].Removed = true
	targets = reconcile()
	if targets[2].Port != 9700 || targets[2].Synced || !targets[1].Deleted || targets[0].Deleted {
		t.Fatalf("%+v", targets)
	}
	n.state.Services["prowlarr"].Removed = true
	if targets = reconcile(); len(targets) != 2 || targets[0].ID != "own" {
		t.Fatalf("%+v", targets)
	}
}
