package main

// Services this Connector installed and runs: what is saved about them, the
// folders they use, and the supervisor that keeps them running.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// nativeService is the saved record of one installed service. It holds its
// generated credentials, so the state file is private (0600).
type nativeService struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
	// Previous is set while an update has not proven itself yet.
	Previous string `json:"previous,omitempty"`
	// Folder is where the user finds the files: the library or the downloads.
	Folder   string         `json:"folder,omitempty"`
	Ports    map[string]int `json:"ports,omitempty"`
	Username string         `json:"username,omitempty"`
	Password string         `json:"password,omitempty"`
	Token    string         `json:"token,omitempty"`
	Locale   string         `json:"locale,omitempty"`
	// LAN lets other devices at home open the service.
	LAN bool `json:"lan,omitempty"`
	// Installed is true once the service was ready for the first time.
	Installed bool `json:"installed,omitempty"`
	// Stopped is the user's wish; everything else is started again.
	Stopped bool `json:"stopped,omitempty"`
	// Removed services keep their record while their data is kept.
	Removed bool `json:"removed,omitempty"`
}

type nativeItem struct {
	ID    string `json:"id"`
	State string `json:"state"` // waiting, installing, ready, failed, cancelled, skipped
	Code  string `json:"code,omitempty"`
	// Detail names what a code is about, such as a missing library.
	Detail string `json:"detail,omitempty"`
}

type nativeJob struct {
	Bundle bool         `json:"bundle"`
	Items  []nativeItem `json:"items"`
}

type nativeState struct {
	Schema   int                       `json:"schemaVersion"`
	Media    string                    `json:"mediaFolder,omitempty"`
	Services map[string]*nativeService `json:"services"`
	Job      *nativeJob                `json:"job,omitempty"`
}

// nativeUnit is what is known about a service while this process runs.
type nativeUnit struct {
	// op is held while something changes about the service.
	op sync.Mutex

	// The fields below belong to nativeManager.mu.
	cancel context.CancelFunc // ends the operation that holds op
	phase  string             // starting, running, degraded, failed, stopped, updating, uninstalling
	step   string             // during an installation
	code   string
	detail string
	notice string // result of the last update, until the next operation
	loaded int64
	total  int64
	since  time.Time // running since

	// Only the holder of op uses these.
	children []*nativeChild
	quit     chan struct{}
	failures int
}

type nativeManager struct {
	store    *Store
	client   *http.Client
	releases map[string]nativeRelease
	platform string
	// changed tells the platform to bring its service list up to date.
	changed func()
	wake    chan struct{}
	backoff time.Duration

	// mu is a leaf lock: nothing else is locked while holding it.
	mu        sync.Mutex
	state     nativeState
	units     map[string]*nativeUnit
	installer context.CancelFunc
	// ctx ends with run; every operation belongs to it.
	ctx  context.Context
	end  context.CancelFunc
	work sync.WaitGroup
}

const (
	nativeStateFile   = "native-services.json"
	nativeStartLimit  = 4 * time.Minute
	nativeProbeEvery  = 30 * time.Second
	nativeMaxFailures = 5
)

func newNativeManager(store *Store) (*nativeManager, error) {
	n := &nativeManager{store: store, client: newNativeClient(), releases: nativeReleases(), platform: nativePlatform(), changed: func() {},
		wake: make(chan struct{}, 1), backoff: 3 * time.Second, units: map[string]*nativeUnit{}}
	n.ctx, n.end = context.WithCancel(context.Background())
	for _, id := range nativeOrder {
		n.units[id] = &nativeUnit{phase: "stopped"}
	}
	raw, err := os.ReadFile(store.file(nativeStateFile))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil && (json.Unmarshal(raw, &n.state) != nil || n.state.Schema != 1) {
		return nil, errors.New("unsupported " + nativeStateFile)
	}
	n.state.Schema = 1
	if n.state.Services == nil {
		n.state.Services = map[string]*nativeService{}
	}
	for id := range n.state.Services {
		if n.units[id] == nil || n.state.Services[id] == nil {
			delete(n.state.Services, id)
		}
	}
	return n, nil
}

func (n *nativeManager) serviceDir(id string) string {
	return filepath.Join(n.store.dir, "services", id)
}

// saveLocked writes the state. Caller holds n.mu.
func (n *nativeManager) saveLocked() error {
	if err := atomicWrite(n.store.file(nativeStateFile), n.state); err != nil {
		return diskError(err, "folder_not_writable")
	}
	return nil
}

// service returns a copy of a saved record.
func (n *nativeManager) service(id string) (nativeService, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.state.Services[id]
	if s == nil {
		return nativeService{}, false
	}
	result := *s
	result.Ports = maps.Clone(s.Ports)
	return result, true
}

func (n *nativeManager) change(id string, change func(*nativeService)) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.state.Services[id]
	if s == nil {
		return errors.New("service_not_found")
	}
	previous := *s
	previous.Ports = maps.Clone(s.Ports)
	change(s)
	if err := n.saveLocked(); err != nil {
		n.state.Services[id] = &previous
		return err
	}
	return nil
}

func (n *nativeManager) set(id string, change func(*nativeUnit)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	change(n.units[id])
}

func (n *nativeManager) phase(id, phase, code, detail string) {
	n.set(id, func(u *nativeUnit) {
		if phase == "running" && u.phase != "running" {
			u.since = time.Now()
		}
		u.phase, u.code, u.detail = phase, code, detail
	})
	n.changed()
}

/* ---- Folders ---- */

func defaultMediaFolder(store *Store) string {
	if folder := os.Getenv("OPENPLAYX_CONNECTOR_MEDIA_DIR"); folder != "" {
		return folder
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "OpenPlayX", "Media")
		}
	}
	for _, folder := range []string{containerMedia, linuxMedia} {
		// Without a volume, files would be lost with the container.
		if folder == containerMedia && !(inContainer() && isMount(folder)) {
			continue
		}
		if writableFolder(folder) == nil {
			return folder
		}
	}
	return filepath.Join(store.dir, "media")
}

func inContainer() bool { return exists("/.dockerenv") || exists("/run/.containerenv") }

func (n *nativeManager) mediaFolder() string {
	n.mu.Lock()
	folder := n.state.Media
	n.mu.Unlock()
	if folder == "" {
		folder = defaultMediaFolder(n.store)
	}
	return folder
}

func within(folder, parent string) bool {
	relative, err := filepath.Rel(parent, folder)
	return err == nil && filepath.IsLocal(relative)
}

// cleanMediaFolder accepts an absolute folder, or one below ~, that does not
// expose this Connector's private files.
func (n *nativeManager) cleanMediaFolder(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "~" || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", errors.New("folder_invalid")
		}
		value = filepath.Join(home, value[1:])
	}
	if !filepath.IsAbs(value) || len(value) > 1024 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", errors.New("folder_invalid")
	}
	value = filepath.Clean(value)
	if filepath.Dir(value) == value || within(n.store.dir, value) || within(value, n.store.dir) && !within(value, filepath.Join(n.store.dir, "media")) {
		return "", errors.New("folder_invalid")
	}
	return value, nil
}

// makeMediaFolder creates a folder other programs of the user can read.
func makeMediaFolder(folder string) error {
	missing := []string{}
	for at := folder; !exists(at); at = filepath.Dir(at) {
		missing = append(missing, at)
		if filepath.Dir(at) == at {
			break
		}
	}
	for _, at := range slices.Backward(missing) {
		if err := os.Mkdir(at, 0o755); err != nil && !os.IsExist(err) {
			return diskError(err, "folder_not_writable")
		}
		_ = os.Chmod(at, 0o755) // the umask of this process is private
	}
	if info, err := os.Stat(folder); err != nil || !info.IsDir() {
		return errors.New("folder_not_writable")
	}
	return nil
}

func writableFolder(folder string) error {
	file, err := os.CreateTemp(folder, ".openplayx-*")
	if err != nil {
		return diskError(err, "folder_not_writable")
	}
	file.Close()
	return os.Remove(file.Name())
}

func (n *nativeManager) prepareFolder(folder string) error {
	if err := makeMediaFolder(folder); err != nil {
		return err
	}
	return writableFolder(folder)
}

/* ---- Running ---- */

func (n *nativeManager) runOf(s nativeService) nativeRun {
	directory := n.serviceDir(s.ID)
	r := nativeRun{nativeService: s, app: filepath.Join(directory, "app", s.Version), data: filepath.Join(directory, "data"), logs: filepath.Join(directory, "logs"), packages: map[string]string{}}
	raw, _ := os.ReadFile(filepath.Join(r.app, "programs.json"))
	_ = json.Unmarshal(raw, &r.packages)
	for name, program := range r.packages {
		r.packages[name] = filepath.Join(r.app, name, filepath.FromSlash(program))
	}
	return r
}

// keepsPort waits a moment for the port of an installed service: its address is
// in use elsewhere, so a program that is just ending must not move it.
func keepsPort(s nativeService, port int) bool {
	deadline := time.Now()
	if s.Installed {
		deadline = deadline.Add(5 * time.Second)
	}
	for !portFree(port) {
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
	return true
}

// choosePorts keeps the saved ports as long as they are free.
func (n *nativeManager) choosePorts(id string) error {
	taken := map[int]bool{}
	n.mu.Lock()
	for _, s := range n.state.Services {
		if s.ID != id && !s.Removed {
			for _, port := range s.Ports {
				taken[port] = true
			}
		}
	}
	n.mu.Unlock()
	s, ok := n.service(id)
	if !ok {
		return errors.New("service_not_found")
	}
	ports, moved := map[string]int{}, false
	for _, port := range nativeSoftwareByID[id].ports {
		number := s.Ports[port.name]
		if number == 0 || taken[number] || !keepsPort(s, number) {
			var err error
			if number, err = nextPort(port.preferred, taken); err != nil {
				return err
			}
			moved = true
		}
		taken[number], ports[port.name] = true, number
	}
	if !moved {
		return nil
	}
	return n.change(id, func(s *nativeService) { s.Ports = ports })
}

// launch starts the programs and waits until they answer. Caller holds op.
func (n *nativeManager) launch(ctx context.Context, id string) error {
	n.halt(id)
	n.endLeftovers(id)
	if err := n.choosePorts(id); err != nil {
		return err
	}
	s, _ := n.service(id)
	software, r := nativeSoftwareByID[id], n.runOf(s)
	for _, directory := range []string{r.data, r.logs, filepath.Join(n.serviceDir(id), "cache")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return diskError(err, "folder_not_writable")
		}
	}
	if software.folder != "" {
		// A disk that is not connected must not be replaced by an empty folder.
		if s.Installed && !exists(s.Folder) {
			return errors.New("folder_missing")
		}
		if err := n.prepareFolder(s.Folder); err != nil {
			return err
		}
	}
	if err := software.configure(r); err != nil {
		return codeOr(err, "setup_failed")
	}
	u := n.units[id]
	for _, process := range software.processes(r) {
		child, err := startNativeProcess(process, r.data, r.logs)
		if err == nil {
			u.children = append(u.children, child)
			n.rememberProcesses(id, u.children)
			err = child.waitReady(ctx, process.ready, nativeStartLimit)
		}
		if err != nil {
			n.halt(id)
			return err
		}
	}
	if software.setup != nil {
		setup, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := software.setup(setup, r); err != nil {
			setupLog := &nativeLog{path: filepath.Join(r.logs, "setup.log")}
			fmt.Fprintln(setupLog, time.Now().Format(time.RFC3339), "setup failed:", err)
			setupLog.Close()
			n.halt(id)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return codeOr(err, "setup_failed")
		}
	}
	return nil
}

func codeOr(err error, fallback string) error {
	if errorCode.MatchString(err.Error()) {
		return err
	}
	return diskError(err, fallback)
}

// halt ends the programs and their watcher. Caller holds op.
func (n *nativeManager) halt(id string) {
	u := n.units[id]
	if u.quit != nil {
		close(u.quit)
		u.quit = nil
	}
	for _, child := range slices.Backward(u.children) {
		child.stop()
	}
	if len(u.children) > 0 {
		_ = os.Remove(filepath.Join(n.serviceDir(id), "processes.json"))
	}
	u.children = nil
}

// watch restarts the service when it ends or stops answering. Caller holds op.
func (n *nativeManager) watch(id string) {
	u := n.units[id]
	s, _ := n.service(id)
	quit, ended := make(chan struct{}), make(chan struct{}, len(u.children))
	u.quit = quit
	probes := []func(context.Context) error{}
	for _, process := range nativeSoftwareByID[id].processes(n.runOf(s)) {
		probes = append(probes, process.ready)
	}
	for _, child := range u.children {
		go func() { <-child.done; ended <- struct{}{} }()
	}
	n.work.Add(1)
	go func() {
		defer n.work.Done()
		started, missed := time.Now(), 0
		for missed < 4 {
			select {
			case <-quit:
				return
			case <-n.ctx.Done():
				return
			case <-ended:
				missed = 4
				continue
			case <-time.After(nativeProbeEvery):
			}
			healthy := true
			for _, ready := range probes {
				ctx, cancel := context.WithTimeout(n.ctx, 10*time.Second)
				healthy = ready(ctx) == nil && healthy
				cancel()
			}
			if n.ctx.Err() != nil || closed(quit) {
				return
			}
			if missed++; healthy {
				missed = 0
			}
			if healthy {
				n.phaseFrom(id, "degraded", "running", "")
			} else {
				n.phaseFrom(id, "running", "degraded", "health_timeout")
			}
		}
		n.revive(id, quit, time.Since(started) > 5*time.Minute)
	}()
}

func closed(channel chan struct{}) bool {
	select {
	case <-channel:
		return true
	default:
		return false
	}
}

func (n *nativeManager) phaseFrom(id, from, to, code string) {
	n.mu.Lock()
	matches := n.units[id].phase == from
	n.mu.Unlock()
	if matches {
		n.phase(id, to, code, "")
	}
}

// revive starts a service that ended by itself, more slowly each time, and
// gives up after several quick failures.
func (n *nativeManager) revive(id string, quit chan struct{}, lasted bool) {
	u := n.units[id]
	n.phaseFrom(id, "running", "degraded", "process_exited")
	for first := true; ; first = false {
		u.op.Lock()
		if closed(quit) || n.ctx.Err() != nil {
			u.op.Unlock()
			return
		}
		if first && lasted {
			u.failures = 0
		}
		u.failures++
		failures := u.failures
		u.op.Unlock()
		select {
		case <-quit:
			return
		case <-n.ctx.Done():
			return
		case <-time.After(n.backoff << (failures - 1)):
		}
		u.op.Lock()
		if closed(quit) || n.ctx.Err() != nil {
			u.op.Unlock()
			return
		}
		// launch closes quit, so a failure needs a new one.
		ctx, release := n.operation(id)
		n.phase(id, "starting", "", "")
		err := n.launch(ctx, id)
		cancelled := ctx.Err() != nil
		release()
		if err == nil {
			n.watch(id)
			n.phase(id, "running", "", "")
			u.op.Unlock()
			return
		}
		if cancelled || failures >= nativeMaxFailures {
			if !cancelled {
				n.phase(id, "failed", err.Error(), "")
			}
			u.op.Unlock()
			return
		}
		n.phase(id, "degraded", err.Error(), "")
		quit = make(chan struct{})
		u.quit = quit
		u.op.Unlock()
	}
}

// operation gives the holder of op a context that stop and cancel can end.
func (n *nativeManager) operation(id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(n.ctx)
	n.set(id, func(u *nativeUnit) { u.cancel = cancel })
	return ctx, func() {
		cancel()
		n.set(id, func(u *nativeUnit) { u.cancel = nil })
	}
}

// begin runs an operation in the background. Only stopping and uninstalling
// interrupt another one.
func (n *nativeManager) begin(id, phase string, interrupt bool, run func(ctx context.Context) error) error {
	u := n.units[id]
	if u == nil {
		return errors.New("service_not_found")
	}
	if s, ok := n.service(id); !ok || !s.Installed || s.Removed {
		return errors.New("service_not_found")
	}
	if n.ctx.Err() != nil {
		return errors.New("service_busy")
	}
	if interrupt {
		n.set(id, func(u *nativeUnit) {
			if u.cancel != nil {
				u.cancel()
			}
		})
	} else if !u.op.TryLock() {
		return errors.New("service_busy")
	}
	n.phase(id, phase, "", "")
	n.work.Add(1)
	go func() {
		defer n.work.Done()
		if interrupt {
			u.op.Lock()
			n.phase(id, phase, "", "")
		}
		defer u.op.Unlock()
		ctx, release := n.operation(id)
		defer release()
		n.set(id, func(u *nativeUnit) { u.notice = "" })
		u.failures = 0
		if err := run(ctx); err != nil && ctx.Err() == nil {
			n.phase(id, "failed", err.Error(), "")
		} else if err != nil {
			n.phase(id, "stopped", "", "")
		}
	}()
	return nil
}

func (n *nativeManager) start(id string) error {
	return n.begin(id, "starting", false, func(ctx context.Context) error {
		if err := n.change(id, func(s *nativeService) { s.Stopped = false }); err != nil {
			return err
		}
		return n.launchAndWatch(ctx, id)
	})
}

func (n *nativeManager) launchAndWatch(ctx context.Context, id string) error {
	if err := n.launch(ctx, id); err != nil {
		return err
	}
	n.watch(id)
	n.phase(id, "running", "", "")
	return nil
}

func (n *nativeManager) stop(id string) error {
	return n.begin(id, "stopping", true, func(context.Context) error {
		err := n.change(id, func(s *nativeService) { s.Stopped = true })
		n.halt(id)
		if err != nil {
			return err
		}
		n.phase(id, "stopped", "", "")
		return nil
	})
}

func (n *nativeManager) setLAN(id string, lan bool) error {
	return n.begin(id, "starting", false, func(ctx context.Context) error {
		if err := n.change(id, func(s *nativeService) { s.LAN, s.Stopped = lan, false }); err != nil {
			return err
		}
		return n.launchAndWatch(ctx, id)
	})
}

// run starts the installed services, works off installations and ends every
// program before it returns.
func (n *nativeManager) run(ctx context.Context) {
	defer context.AfterFunc(ctx, n.end)()
	for _, id := range nativeOrder {
		s, ok := n.service(id)
		if !ok || !s.Installed || s.Removed {
			n.endLeftovers(id)
			continue
		}
		if s.Stopped && s.Previous == "" {
			n.endLeftovers(id)
			continue
		}
		_ = n.begin(id, "starting", false, func(ctx context.Context) error {
			if err := n.recoverUpdate(id); err != nil {
				return err
			}
			if s.Stopped {
				n.phase(id, "stopped", "", "")
				return nil
			}
			return n.launchAndWatch(ctx, id)
		})
	}
	n.workOff(ctx)
	n.work.Wait()
	var ending sync.WaitGroup
	for _, id := range nativeOrder {
		ending.Go(func() {
			u := n.units[id]
			u.op.Lock()
			defer u.op.Unlock()
			n.halt(id)
		})
	}
	ending.Wait()
}

/* ---- Files ---- */

// copyTree copies plain files and folders; links and sockets are skipped.
func copyTree(ctx context.Context, from, to string) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, err = out.ReadFrom(contextReader{ctx, in})
		return errors.Join(err, out.Close())
	})
}

func treeSize(folder string) (total int64) {
	_ = filepath.WalkDir(folder, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func requireSpace(folder string, bytes int64) error {
	if free, err := freeSpace(folder); err == nil && free < uint64(bytes) {
		return errors.New("disk_full")
	}
	return nil
}
