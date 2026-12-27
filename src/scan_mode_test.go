package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

func scanPage(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, body)
	}
}

// The answers of Jackett 0.24 and Prowlarr 3.2 without a login.
func scanJackett(prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", prefix + "/":
			w.Header().Set("Location", prefix+"/UI/Dashboard")
			w.WriteHeader(301)
		case prefix + "/api/v2.0/indexers/all/results/torznab/api":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><error code="100" description="Invalid API Key" />`)
		default:
			w.WriteHeader(404)
		}
	}
}

func scanProwlarrLogin(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/initialize.json" {
			t.Error("asked for a page that contains the API key")
		}
		if r.URL.Path == "/login" {
			scanPage(`<meta name="description" content="Prowlarr" /><title>Login - Mine</title>`)(w, r)
			return
		}
		http.Redirect(w, r, "/login?returnUrl=/", 302)
	}
}

func TestQuickScanNamesTheSoftware(t *testing.T) {
	credentials := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" || r.URL.Query().Get("apikey") != "" {
				t.Errorf("credentials sent to %s", r.URL)
			}
			next(w, r)
		}
	}
	mcp := func(path, challenge string, ready string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case path:
				w.Header().Set("WWW-Authenticate", challenge)
				w.WriteHeader(401)
			case "/readyz":
				io.WriteString(w, ready)
			default:
				w.WriteHeader(404)
			}
		}
	}
	cases := []struct {
		handler                 http.HandlerFunc
		software, service, path string
	}{
		{scanJackett(""), "jackett", "mcp", ""},
		{scanJackett("/jackett"), "jackett", "mcp", "/jackett"},
		{scanPage(`<title>Prowlarr</title>`), "prowlarr", "mcp", ""},
		{scanProwlarrLogin(t), "prowlarr", "mcp", ""},
		{mcp("/api/mcp", `Bearer realm="bittorrent-server"`, ""), "qbittorrent", "mcp", "/api/mcp"},
		{mcp("/mcp", "Bearer", `{"checks":{"yt_dlp":true}}`), "yt-dlp", "mcp", "/mcp"},
		{mcp("/mcp", "Bearer", `{"status":"ready"}`), "custom-mcp", "mcp", "/mcp"},
		{scanPage(`<title>My Prowlarr and Jackett links</title>`), "", "other_tcp", ""},
	}
	ports := []int{}
	for i := range cases {
		ports = append(ports, webServer(t, false, credentials(cases[i].handler)))
	}
	s := loopbackScanner(ports)
	if err := s.startRequest(obj{"mode": "quick"}); err != nil {
		t.Fatal(err)
	}
	<-s.done
	status := s.view()
	if status.Mode != "quick" || status.Phase != "done" || status.PortStart != 0 || len(status.Results) != len(cases) {
		t.Fatalf("%+v", status)
	}
	for i, want := range cases {
		for _, r := range status.Results {
			if r.Port == ports[i] && (r.Software != want.software || r.Service != want.service || r.Path != want.path || r.Device != "127.0.0.1") {
				t.Errorf("case %d: %+v", i, r)
			}
		}
	}
}

func TestScanRequestModes(t *testing.T) {
	for _, c := range []struct {
		data obj
		mode string
	}{{obj{}, "full"}, {obj{"mode": "full", "portStart": json.Number("5"), "portEnd": json.Number("9")}, "full"}, {obj{"portStart": json.Number("5"), "portEnd": json.Number("9")}, "full"}, {obj{"mode": "quick"}, "quick"}} {
		s := loopbackScanner([]int{1})
		s.udpRate = 0
		if err := s.startRequest(c.data); err != nil {
			t.Fatal(err)
		}
		<-s.done
		status := s.view()
		if status.Mode != c.mode || c.data["portEnd"] != nil && status.PortEnd != 9 || c.mode == "full" && c.data["portEnd"] == nil && status.PortEnd != 65535 {
			t.Errorf("%v: %+v", c.data, status)
		}
	}
	if err := loopbackScanner(nil).startRequest(obj{"mode": "deep"}); err == nil || err.Error() != "invalid_scan_mode" {
		t.Fatal(err)
	}
	for _, p := range []int{9117, 9696, 18780, 18800, 18820, 8096, 8920, 32400, 445, 139, 22, 5005, 80, 443, 8080, 8443} {
		if !containsInt(quickPorts, p) {
			t.Errorf("quick scan misses port %d", p)
		}
	}
	if len(quickPorts) > 64 {
		t.Errorf("quick scan has %d ports", len(quickPorts))
	}
}

// Services appear while the scan runs, and a cancel keeps them.
func TestScanShowsPartialResultsAndKeepsThemOnCancel(t *testing.T) {
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	ssh := fakeTCP(t, func(c net.Conn) { io.WriteString(c, "SSH-2.0-test\r\n") })
	slow := webServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	})
	s := loopbackScanner([]int{ssh, slow})
	if err := s.startRequest(obj{"mode": "quick"}); err != nil {
		t.Fatal(err)
	}
	var status scanStatus
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if status = s.view(); len(status.Results) > 0 {
			break
		}
	}
	if !status.Running || len(status.Results) != 1 || status.Results[0].Software != "sftp" {
		t.Fatalf("while running: %+v", status)
	}
	s.stop()
	status = s.view()
	if status.Running || status.Phase != "canceled" || len(status.Results) != 1 || status.Results[0].Port != ssh {
		t.Fatalf("after cancel: %+v", status)
	}
}

func TestScanFindsAnnouncedServicesAndDevices(t *testing.T) {
	port := webServer(t, false, scanPage("<title>Prowlarr</title>"))
	gone := fakeTCP(t, func(net.Conn) {})
	s := loopbackScanner([]int{1})
	s.discover = func(context.Context, []netip.Addr) *discovery {
		d := newDiscovery()
		d.hint(scanResult{Host: "127.0.0.1", Port: port, Proto: "tcp", Type: "http"})
		d.hint(scanResult{Host: "192.168.77.1", Port: gone, Proto: "tcp", Type: "smb"})
		return d
	}
	if err := s.startQuick(); err != nil {
		t.Fatal(err)
	}
	<-s.done
	if status := s.view(); len(status.Results) != 1 || status.Results[0].Port != port {
		t.Fatalf("%+v", status.Results)
	}

	own := netip.MustParseAddr("192.168.1.5")
	found := newDiscovery()
	found.names[netip.MustParseAddr("192.168.1.9")] = "NAS"
	results := finishResults([]scanResult{
		{Host: "192.168.1.9", Port: 139, Proto: "tcp", Type: "smb"},
		{Host: "192.168.1.9", Port: 445, Proto: "tcp", Type: "smb"},
		{Host: "192.168.1.5", Port: 32400, Proto: "tcp", Type: "plex"},
		{Host: "127.0.0.1", Port: 8096, Proto: "tcp", Type: "jellyfin"},
	}, found, map[netip.Addr]bool{own: true})
	if len(results) != 3 || results[0].Device != "127.0.0.1" || results[1].Device != "127.0.0.1" || results[2].Device != "192.168.1.9" || results[2].HostName != "NAS" || results[2].Port != 445 || results[2].Software != "smb" {
		t.Fatalf("%+v", results)
	}
}

// OPX_SCAN_LAN=1 measures one real quick scan; it is read-only.
func TestQuickScanOfTheRealLAN(t *testing.T) {
	if os.Getenv("OPX_SCAN_LAN") != "1" {
		t.Skip("set OPX_SCAN_LAN=1 to scan the real network")
	}
	started := time.Now()
	if err := connectorScanner.startQuick(); err != nil {
		t.Fatal(err)
	}
	first := time.Duration(0)
	phase := ""
	for running := true; running; time.Sleep(100 * time.Millisecond) {
		status := connectorScanner.view()
		running = status.Running
		if status.Phase != phase {
			phase = status.Phase
			fmt.Printf("%5.1fs %s live %d\n", time.Since(started).Seconds(), phase, status.Live)
		}
		if first == 0 && len(status.Results) > 0 {
			first = time.Since(started)
		}
	}
	status := connectorScanner.view()
	fmt.Printf("took %.1fs, first result after %.1fs, %d of %d hosts live, %d results\n", time.Since(started).Seconds(), first.Seconds(), status.Live, status.Hosts, len(status.Results))
	for _, r := range status.Results {
		if r.Software != "" {
			raw, _ := json.Marshal(r)
			fmt.Println(strings.TrimSpace(string(raw)))
		}
	}
}

func TestScanRoutes(t *testing.T) {
	hold := make(chan struct{})
	previous := connectorScanner
	connectorScanner = loopbackScanner([]int{fakeTCP(t, func(net.Conn) { <-hold })})
	t.Cleanup(func() { connectorScanner.stop(); connectorScanner = previous; close(hold) })
	call := func(route string, data obj) (scanStatus, error) {
		reply, err := platformRoutes[route].handle(nil, nil, data)
		status, _ := reply.(scanStatus)
		return status, err
	}
	if status, err := call("POST /api/platform/scan", obj{"mode": "quick"}); err != nil || !status.Running || status.Mode != "quick" || status.Results == nil {
		t.Fatal(status, err)
	}
	_, err := call("POST /api/platform/scan", obj{"mode": "quick"})
	if configError, ok := err.(*ConfigError); !ok || configError.Code != "scanFailed" || configError.Status != 409 || !strings.HasSuffix(configError.Message, "scan_in_progress") {
		t.Fatal(err)
	}
	if status, err := call("POST /api/platform/scan/cancel", obj{}); err != nil || status.Running || status.Phase != "canceled" {
		t.Fatal(status, err)
	}
	if status, err := call("GET /api/platform/scan", nil); err != nil || status.Mode != "quick" {
		t.Fatal(status, err)
	}
}

// Probing a gateway would look like a Space device using the service.
func TestScanLeavesTheGatewayAlone(t *testing.T) {
	port := fakeTCP(t, func(net.Conn) { t.Error("gateway port probed") })
	gatewayPorts.Store(port, true)
	t.Cleanup(func() { gatewayPorts.Delete(port) })
	s := loopbackScanner([]int{port})
	s.udpRate = 0
	if err := s.startQuick(); err != nil {
		t.Fatal(err)
	}
	<-s.done
	if status := s.view(); status.Phase != "done" || len(status.Results) != 0 {
		t.Fatalf("%+v", status)
	}
}
