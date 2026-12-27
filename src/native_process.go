package main

// The programs of an installed service run as children of this process, as the
// same unprivileged user, and never outlive it on purpose.
import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type nativeProcess struct {
	name string
	path string
	args []string
	env  []string
	// ready returns nil once the program answers.
	ready func(context.Context) error
}

type nativeChild struct {
	cmd     *exec.Cmd
	release func()
	done    chan struct{} // closed when the program ended
}

const (
	nativeLogLimit = 2 << 20
	nativeStopTime = 20 * time.Second
)

// nativeLog keeps the recent output of a program in name.log and name.log.1.
type nativeLog struct {
	mu   sync.Mutex
	path string
	file *os.File
	size int64
}

func (l *nativeLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil && l.size > nativeLogLimit {
		l.file.Close()
		l.file = nil
		_ = os.Rename(l.path, l.path+".1")
	}
	if l.file == nil {
		file, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return len(data), nil // never block a program on its log
		}
		l.file, l.size = file, 0
		if info, err := file.Stat(); err == nil {
			l.size = info.Size()
		}
	}
	written, _ := l.file.Write(data)
	l.size += int64(written)
	return len(data), nil
}

func (l *nativeLog) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
}

// nativeEnvironment is what a child inherits. The Connector's own settings can
// hold the administrator password and stay here.
func nativeEnvironment(home string, extra []string) []string {
	result := []string{}
	for _, value := range os.Environ() {
		name, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(name, "OPENPLAYX_") || runtime.GOOS != "windows" && name == "HOME" || strings.HasPrefix(name, "XDG_") || name == "NOTIFY_SOCKET" || name == "INVOCATION_ID" {
			continue
		}
		result = append(result, value)
	}
	if runtime.GOOS != "windows" {
		result = append(result, "HOME="+home)
	}
	return append(result, extra...)
}

func startNativeProcess(p nativeProcess, home, logs string) (*nativeChild, error) {
	path, args := nativeCommand(p.path, p.args)
	cmd := exec.Command(path, args...)
	cmd.Dir, cmd.Env = home, nativeEnvironment(home, p.env)
	output := &nativeLog{path: filepath.Join(logs, p.name+".log")}
	fmt.Fprintf(output, "--- %s %s started\n", time.Now().Format(time.RFC3339), p.name)
	cmd.Stdout, cmd.Stderr = output, output
	// A grandchild that keeps the output open must not block the restart.
	cmd.WaitDelay = 5 * time.Second
	prepareNative(cmd)
	child := &nativeChild{cmd: cmd, release: func() {}, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// Linux ends the child when the starting thread ends, so the thread
		// belongs to the child as long as it runs.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(child.done)
		defer output.Close()
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(output, "cannot start:", err)
			started <- errors.New("start_failed")
			return
		}
		child.release = adoptNative(cmd)
		started <- nil
		err := cmd.Wait()
		fmt.Fprintf(output, "--- %s %s ended: %v\n", time.Now().Format(time.RFC3339), p.name, err)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return child, nil
}

func (c *nativeChild) ended() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *nativeChild) stop() {
	if !c.ended() {
		endNative(c.cmd, false)
		select {
		case <-c.done:
		case <-time.After(nativeStopTime):
		}
	}
	// Also ends helpers the program left behind.
	endNative(c.cmd, true)
	<-c.done
	c.release()
}

// waitReady waits until the program answers, ends or takes too long.
func (c *nativeChild) waitReady(ctx context.Context, ready func(context.Context) error, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		attempt, stop := context.WithTimeout(ctx, 5*time.Second)
		err := ready(attempt)
		stop()
		if c.ended() {
			return errors.New("process_exited")
		}
		if err == nil {
			return nil
		}
		select {
		case <-c.done:
			return errors.New("process_exited")
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errors.New("health_timeout")
			}
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// loopbackClient talks to the installed programs only.
var loopbackClient = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func loopbackURL(port int, path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(port) + path
}

// answers is a readiness probe: the address replies with one of the codes.
func answers(port int, path string, codes ...int) func(context.Context) error {
	return func(ctx context.Context) error {
		request, err := http.NewRequestWithContext(ctx, "GET", loopbackURL(port, path), nil)
		if err != nil {
			return err
		}
		response, err := loopbackClient.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		for _, code := range codes {
			if response.StatusCode == code {
				return nil
			}
		}
		return errors.New("not_ready")
	}
}

// portFree reports whether a service can listen on the port, on loopback and
// on the home network.
func portFree(port int) bool {
	for _, address := range []string{"127.0.0.1", ""} {
		listener, err := net.Listen("tcp", net.JoinHostPort(address, strconv.Itoa(port)))
		if err != nil {
			return false
		}
		listener.Close()
	}
	return true
}

func nextPort(preferred int, taken map[int]bool) (int, error) {
	for port := preferred; port < preferred+500 && port < 65536; port++ {
		if taken[port] || validPlatformTarget("port", "mcp", "127.0.0.1", port) != nil {
			continue
		}
		if portFree(port) {
			return port, nil
		}
	}
	return 0, errors.New("port_unavailable")
}

/* ---- Programs left by a Connector that did not end properly ---- */

func (n *nativeManager) rememberProcesses(id string, children []*nativeChild) {
	pids := []any{}
	for _, child := range children {
		pids = append(pids, child.cmd.Process.Pid)
	}
	_ = atomicWrite(filepath.Join(n.serviceDir(id), "processes.json"), obj{"pids": pids})
}

// endLeftovers ends processes of the last run before the service starts again.
// A process counts only if its command line names the folder of the service.
func (n *nativeManager) endLeftovers(id string) {
	file := filepath.Join(n.serviceDir(id), "processes.json")
	record, err := readObj(file)
	if err != nil {
		return
	}
	pids, _ := record["pids"].([]any)
	for _, value := range pids {
		if pid, ok := intValue(value); ok && pid > 1 && strings.Contains(processCommand(int(pid)), n.serviceDir(id)) {
			endLeftover(int(pid))
		}
	}
	_ = os.Remove(file)
}
