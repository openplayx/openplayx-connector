package main

// LAN discovery helps the administrator pick targets for platform services.
// It only reports candidates; nothing is registered until the administrator
// saves a service explicitly.
//
// A scan runs in the background: host discovery (broadcast protocols, NetBIOS,
// ARP and a short TCP sweep), a TCP connect scan of live hosts, a QUIC
// version-negotiation sweep of the same UDP range, and protocol
// fingerprinting of every open port. Open ports are identified while the
// sweep still runs, so the page can show services as they are found.
//
// The quick mode looks only at the usual ports of home services; the full
// mode takes a port range and includes QUIC.
import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	scanQuick = "quick"
	scanFull  = "full"
)

// localDevice groups everything found on this machine, whichever of its
// addresses answered.
const localDevice = "127.0.0.1"

type scanResult struct {
	Host      string `json:"host"`
	HostName  string `json:"hostName,omitempty"`
	Device    string `json:"device"` // the host, or 127.0.0.1 for this machine
	Port      int    `json:"port"`
	Proto     string `json:"proto"` // tcp | udp
	Type      string `json:"type"`  // smb nfs ftp ftps sftp webdav dlna http https h3 jellyfin emby plex mcp other
	Name      string `json:"name,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Confirmed bool   `json:"confirmed"`
	Service   string `json:"service,omitempty"` // platform service type when the result can be mapped
	Path      string `json:"path,omitempty"`    // HTTP endpoint path (an MCP server's /mcp) or base path
	Software  string `json:"software,omitempty"`
}

type scanStatus struct {
	Scope      []scanRange  `json:"scope"`
	Mode       string       `json:"mode,omitempty"` // quick | full
	Running    bool         `json:"running"`
	Phase      string       `json:"phase,omitempty"` // discover | ports | identify | done | canceled | failed
	Done       int64        `json:"done"`
	Total      int64        `json:"total"`
	Hosts      int          `json:"hosts"`
	Live       int          `json:"live"`
	PortStart  int          `json:"portStart,omitempty"`
	PortEnd    int          `json:"portEnd,omitempty"`
	StartedAt  *time.Time   `json:"startedAt,omitempty"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty"`
	Error      string       `json:"error,omitempty"`
	Results    []scanResult `json:"results"`
}

type scanRange struct {
	CIDR  string `json:"cidr"`
	Start string `json:"start"`
	End   string `json:"end"`
}

// Describe the actual candidate addresses, including the global host limit.
func scanScope(hosts []netip.Addr, networks []netip.Prefix) []scanRange {
	ranges := []scanRange{}
	seen := map[netip.Prefix]bool{}
	for _, network := range networks {
		prefix := network.Masked()
		if seen[prefix] {
			continue
		}
		seen[prefix] = true
		var first, last netip.Addr
		for _, host := range hosts {
			if !prefix.Contains(host) {
				continue
			}
			if !first.IsValid() || host.Less(first) {
				first = host
			}
			if !last.IsValid() || last.Less(host) {
				last = host
			}
		}
		if first.IsValid() {
			ranges = append(ranges, scanRange{CIDR: prefix.String(), Start: first.String(), End: last.String()})
		}
	}
	return ranges
}

// discovery collects what broadcast protocols and liveness checks found.
type discovery struct {
	mu    sync.Mutex
	live  map[netip.Addr]bool
	names map[netip.Addr]string
	hints map[string]scanResult // key: scanKey(host, proto, port)
}

func newDiscovery() *discovery {
	return &discovery{live: map[netip.Addr]bool{}, names: map[netip.Addr]string{}, hints: map[string]scanResult{}}
}

func (d *discovery) alive(addr netip.Addr, name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.live[addr] = true
	if name != "" && d.names[addr] == "" {
		d.names[addr] = name
	}
}

func (d *discovery) hint(r scanResult) {
	addr, err := netip.ParseAddr(r.Host)
	if err != nil || !platformHost(r.Host) || r.Port < 1 || r.Port > 65535 {
		return
	}
	d.alive(addr, "")
	d.mu.Lock()
	defer d.mu.Unlock()
	key := scanKey(r.Host, r.Proto, r.Port)
	if old, ok := d.hints[key]; !ok || (!old.Confirmed && r.Confirmed) || old.Name == "" {
		if r.Name == "" {
			r.Name = old.Name
		}
		d.hints[key] = r
	}
}

func scanKey(host, proto string, port int) string {
	return proto + "/" + net.JoinHostPort(host, strconv.Itoa(port))
}

type lanScanner struct {
	mu     sync.Mutex
	status scanStatus
	cancel context.CancelFunc
	done   chan struct{}
	swept  atomic.Int64
	// What the current scan identified so far, unsorted.
	partial []scanResult
	found   *discovery
	self    map[netip.Addr]bool

	hosts       func() ([]netip.Addr, map[netip.Addr]bool)
	discover    func(context.Context, []netip.Addr) *discovery // nil: only loopback and own addresses are live
	dialTimeout time.Duration
	workers     int
	udpRate     int   // QUIC sweep packets per second; 0 disables it
	ports       []int // overrides the ports of both modes (tests)
}

const (
	scanHostLimit   = 1024
	scanResultLimit = 512
)

var connectorScanner = &lanScanner{hosts: lanHosts, discover: discoverLAN, dialTimeout: 400 * time.Millisecond, workers: 512, udpRate: 15000}

// lanHosts returns loopback plus every address of each private IPv4 network
// this machine is attached to. Networks wider than /24 are narrowed to the
// /24 around the local address to keep a scan short and local.
func lanHosts() ([]netip.Addr, map[netip.Addr]bool) {
	loopback := netip.MustParseAddr("127.0.0.1")
	hosts, self, seen := []netip.Addr{loopback}, map[netip.Addr]bool{}, map[netip.Addr]bool{loopback: true}
	for _, network := range localNetworks() {
		self[network.Addr()] = true
		prefix := network.Masked()
		for a := prefix.Addr().Next(); prefix.Contains(a) && prefix.Contains(a.Next()); a = a.Next() { // skip broadcast
			if !seen[a] && len(hosts) < scanHostLimit {
				seen[a] = true
				hosts = append(hosts, a)
			}
		}
	}
	return hosts, self
}

// localNetworks lists this machine's private IPv4 addresses with their
// prefix, clamped to at least /24.
func localNetworks() []netip.Prefix {
	result := []netip.Prefix{}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			network, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(network.IP.To4())
			if !ok || !ip.IsPrivate() {
				continue
			}
			bits, _ := network.Mask.Size()
			if bits < 24 {
				bits = 24
			}
			if bits > 30 {
				continue
			}
			result = append(result, netip.PrefixFrom(ip, bits))
		}
	}
	return result
}

func (s *lanScanner) view() scanStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.status
	if status.Running {
		if status.Phase == "ports" {
			status.Done = s.swept.Load()
		}
		if len(s.partial) > 0 {
			status.Results = finishResults(s.partial, s.found, s.self)
		}
	}
	if status.Results == nil {
		status.Results = []scanResult{}
	}
	if status.Scope == nil {
		hosts, _ := s.hosts()
		status.Scope = scanScope(hosts, localNetworks())
	}
	return status
}

// start begins a full scan of a port range.
func (s *lanScanner) start(portStart, portEnd int) error {
	if portStart < 1 || portEnd > 65535 || portStart > portEnd {
		return errors.New("invalid_port_range")
	}
	ports := make([]int, 0, portEnd-portStart+1)
	for p := portStart; p <= portEnd; p++ {
		ports = append(ports, p)
	}
	return s.launch(scanStatus{Mode: scanFull, PortStart: portStart, PortEnd: portEnd}, ports, 20*time.Minute)
}

// startQuick begins a scan of the usual ports of home services.
func (s *lanScanner) startQuick() error {
	return s.launch(scanStatus{Mode: scanQuick}, quickPorts, time.Minute)
}

func (s *lanScanner) launch(status scanStatus, ports []int, limit time.Duration) error {
	if s.ports != nil {
		ports = s.ports
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.Running {
		return errors.New("scan_in_progress")
	}
	now := time.Now()
	status.Running, status.Phase, status.StartedAt = true, "discover", &now
	s.status, s.partial, s.found, s.self = status, nil, newDiscovery(), nil
	s.swept.Store(0)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	s.cancel = cancel
	done := make(chan struct{})
	s.done = done
	go func() {
		defer close(done)
		defer cancel()
		s.run(ctx, ports, status.Mode == scanFull)
		s.mu.Lock()
		defer s.mu.Unlock()
		finished := time.Now()
		// An interrupted scan keeps what it found.
		s.status.Results = finishResults(s.partial, s.found, s.self)
		s.status.Running, s.status.FinishedAt, s.partial = false, &finished, nil
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			s.status.Phase = "canceled"
		case ctx.Err() != nil:
			s.status.Phase, s.status.Error = "failed", "scan_timeout"
		default:
			s.status.Phase = "done"
		}
	}()
	return nil
}

// stop cancels a running scan and waits until it has finished.
func (s *lanScanner) stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (s *lanScanner) setPhase(phase string, done, total int) {
	s.mu.Lock()
	s.status.Phase, s.status.Done, s.status.Total = phase, int64(done), int64(total)
	s.mu.Unlock()
}

type scanTarget struct {
	host  netip.Addr
	port  int
	proto string
	// announced services were not seen open yet: check that first.
	announced bool
}

func (s *lanScanner) run(ctx context.Context, ports []int, quic bool) {
	hosts, self := s.hosts()
	s.mu.Lock()
	s.status.Hosts = len(hosts)
	s.status.Scope = scanScope(hosts, localNetworks())
	s.mu.Unlock()
	found := newDiscovery()
	if s.discover != nil {
		found = s.discover(ctx, hosts)
	}
	live := []netip.Addr{}
	loopback := false
	for _, h := range hosts {
		if h.IsLoopback() || self[h] || found.live[h] {
			live = append(live, h)
			loopback = loopback || h.IsLoopback()
		}
	}
	s.mu.Lock()
	s.status.Live = len(live)
	s.found, s.self = found, self
	s.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	s.setPhase("ports", 0, len(live)*len(ports))

	targets := make(chan scanTarget, 1024)
	var mu sync.Mutex
	queued, identified, sweeping := map[string]bool{}, 0, true
	progress := func() { // caller holds mu
		if !sweeping {
			s.setPhase("identify", identified, len(queued))
		}
	}
	add := func(t scanTarget) {
		key := scanKey(t.host.String(), t.proto, t.port)
		mu.Lock()
		known := queued[key]
		queued[key] = true
		mu.Unlock()
		if !known {
			select {
			case targets <- t:
			case <-ctx.Done():
			}
		}
	}
	var identify sync.WaitGroup
	for i := 0; i < 32; i++ {
		identify.Add(1)
		go func() {
			defer identify.Done()
			for t := range targets {
				// A service on all interfaces is reported once, on loopback.
				duplicate := loopback && self[t.host] && t.proto == "tcp" && s.reachable(ctx, localDevice, t.port)
				if ctx.Err() == nil && !duplicate {
					if r, ok := s.identify(ctx, t, found); ok {
						s.mu.Lock()
						s.partial = append(s.partial, r)
						s.mu.Unlock()
					}
				}
				mu.Lock()
				identified++
				progress()
				mu.Unlock()
			}
		}()
	}

	// Services announced by broadcast discovery may sit outside the range.
	for _, hint := range found.hints {
		addr, err := netip.ParseAddr(hint.Host)
		if err == nil && hint.Proto == "tcp" && (addr.IsLoopback() || self[addr] || found.live[addr]) {
			add(scanTarget{addr, hint.Port, "tcp", true})
		}
	}
	var sweep sync.WaitGroup
	if quic && s.udpRate > 0 {
		sweep.Add(1)
		go func() {
			defer sweep.Done()
			for h, list := range quicSweep(ctx, live, ports, s.udpRate) {
				for _, p := range list {
					add(scanTarget{h, p, "udp", false})
				}
			}
		}()
	}
	s.tcpSweep(ctx, live, ports, func(h netip.Addr, p int) { add(scanTarget{h, p, "tcp", false}) })
	sweep.Wait()
	mu.Lock()
	sweeping = false
	progress()
	mu.Unlock()
	close(targets)
	identify.Wait()
}

func (s *lanScanner) identify(ctx context.Context, t scanTarget, found *discovery) (scanResult, bool) {
	host := t.host.String()
	var r scanResult
	switch {
	case t.proto == "udp":
		r = probeQUIC(ctx, host, t.port)
	case t.announced && !s.reachable(ctx, host, t.port):
		return r, false
	default:
		r = fingerprintTCP(ctx, host, t.port, found.hints[scanKey(host, "tcp", t.port)])
	}
	// A probe cut short by a cancel says nothing about the service.
	return r, ctx.Err() == nil
}

func (s *lanScanner) reachable(ctx context.Context, host string, port int) bool {
	dialer := net.Dialer{Timeout: s.dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err == nil {
		conn.Close()
	}
	return err == nil
}

// tcpSweep connect-scans every port of every live host. Ports are the outer
// loop so the load is spread across hosts.
func (s *lanScanner) tcpSweep(ctx context.Context, hosts []netip.Addr, ports []int, open func(netip.Addr, int)) {
	type job struct {
		host netip.Addr
		port int
	}
	jobs := make(chan job, s.workers)
	var wait sync.WaitGroup
	for i := 0; i < s.workers; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			dialer := net.Dialer{Timeout: s.dialTimeout}
			for j := range jobs {
				address := net.JoinHostPort(j.host.String(), strconv.Itoa(j.port))
				for attempt := 0; attempt < 5 && ctx.Err() == nil; attempt++ {
					conn, err := dialer.DialContext(ctx, "tcp", address)
					if err == nil {
						conn.Close()
						open(j.host, j.port)
						break
					}
					// Out of descriptors or local ports: back off and retry.
					if !errors.Is(err, syscall.EMFILE) && !errors.Is(err, syscall.ENFILE) && !errors.Is(err, syscall.EADDRNOTAVAIL) && !errors.Is(err, syscall.ENOBUFS) {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				s.swept.Add(1)
			}
		}()
	}
feed:
	for _, p := range ports {
		for _, h := range hosts {
			if h.IsLoopback() && gatewayPort(p) {
				s.swept.Add(1)
				continue // our own gateway: a probe would count as remote use
			}
			select {
			case jobs <- job{h, p}:
			case <-ctx.Done():
				break feed
			}
		}
	}
	close(jobs)
	wait.Wait()
}

var scanTypeOrder = map[string]int{"jellyfin": 0, "emby": 1, "plex": 2, "smb": 3, "nfs": 4, "webdav": 5, "dlna": 6, "ftp": 7, "ftps": 8, "sftp": 9, "https": 10, "http": 11, "h3": 12, "mcp": 13, "other": 20}

// Ports of the Connector itself on this machine are never offered.
var connectorOwnPorts = map[int]bool{9080: true, 9082: true, 1080: true, 1082: true}

// finishResults cleans and sorts results. The order depends only on the
// services themselves, so a growing list never reshuffles.
func finishResults(results []scanResult, found *discovery, self map[netip.Addr]bool) []scanResult {
	local, smb := map[string]bool{}, map[string]bool{}
	for _, r := range results {
		if r.Type == "smb" && r.Port == 445 {
			smb[r.Host] = true
		}
		if r.Host == "127.0.0.1" {
			local[r.Proto+strconv.Itoa(r.Port)] = true
		}
	}
	kept := []scanResult{}
	for _, r := range results {
		addr, err := netip.ParseAddr(r.Host)
		if err != nil || r.Type == "" {
			continue
		}
		// A service on all interfaces shows up on loopback and the LAN
		// address; keep the loopback entry.
		if self[addr] && local[r.Proto+strconv.Itoa(r.Port)] {
			continue
		}
		if (addr.IsLoopback() || self[addr]) && connectorOwnPorts[r.Port] {
			continue
		}
		if r.Type == "smb" && r.Port == 139 && smb[r.Host] {
			continue // the same shares over NetBIOS
		}
		r.Device = r.Host
		if r.HostName == "" {
			r.HostName = found.names[addr]
		}
		if addr.IsLoopback() || self[addr] {
			r.Device = localDevice
			if name, err := os.Hostname(); err == nil {
				r.HostName = strings.TrimSuffix(name, ".local")
			}
		}
		r.Software = resultSoftware(r)
		r.Service = platformServiceType(r)
		kept = append(kept, r)
	}
	sort.Slice(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if scanTypeOrder[a.Type] != scanTypeOrder[b.Type] {
			return scanTypeOrder[a.Type] < scanTypeOrder[b.Type]
		}
		x, _ := netip.ParseAddr(a.Host)
		y, _ := netip.ParseAddr(b.Host)
		if x != y {
			return x.Less(y)
		}
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		return a.Proto < b.Proto
	})
	if len(kept) > scanResultLimit {
		kept = kept[:scanResultLimit]
	}
	return kept
}

// platformServiceType maps a result to a platform service type. FTP needs a
// range of passive data ports and DLNA advertises LAN URLs, so neither works
// through a single TCP mapping; UDP is not forwarded at all.
func platformServiceType(r scanResult) string {
	if r.Proto != "tcp" {
		return ""
	}
	kind := "other_tcp"
	switch r.Software {
	case "jackett", "prowlarr": // served as MCP by search_adapter.go
		kind = "mcp"
	}
	switch r.Type {
	case "smb", "webdav", "jellyfin", "emby", "plex", "sftp", "mcp":
		kind = r.Type
	case "ftp", "ftps", "dlna":
		return ""
	}
	if validPlatformTarget("scan", kind, r.Host, r.Port) != nil {
		return ""
	}
	return kind
}

func init() {
	// Scanning changes no configuration, so it never waits for other operations.
	platformQuery("GET /api/platform/scan", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		return connectorScanner.view(), nil
	})
	platformQuery("POST /api/platform/scan", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		if err := connectorScanner.startRequest(data); err != nil {
			return nil, cfgErr("scanFailed", "局域网扫描未开始："+err.Error(), 409)
		}
		return connectorScanner.view(), nil
	})
	platformQuery("POST /api/platform/scan/cancel", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		connectorScanner.stop()
		return connectorScanner.view(), nil
	})
}

// startRequest reads a scan request. One without a mode comes from an older
// page and is a full scan.
func (s *lanScanner) startRequest(data obj) error {
	switch data["mode"] {
	case scanQuick:
		return s.startQuick()
	case nil, "", scanFull:
	default:
		return errors.New("invalid_scan_mode")
	}
	first, okFirst := intValue(data["portStart"])
	last, okLast := intValue(data["portEnd"])
	if !okFirst || !okLast {
		first, last = 1, 65535
	}
	return s.start(int(first), int(last))
}
