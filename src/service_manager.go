package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// serviceSpec is what a service definition needs to start this program.
type serviceSpec struct {
	prefix, directory string
	platform          bool
}

func (s serviceSpec) executable() string {
	return filepath.Join(s.prefix, "current", binaryName())
}

// serviceManager hides the init system of the host from install, update,
// rollback, uninstall and apply.
type serviceManager interface {
	name() string
	// path is the service definition; its presence means "installed".
	path() string
	definition(spec serviceSpec) string
	mode() os.FileMode
	// reload makes the init system read a changed definition.
	reload() error
	enable() error
	restart() error
	active() error
	// disable stops the service and removes it from boot.
	disable()
	logs() string
}

// hostPaths is the root every host probe is resolved against; tests replace it.
var hostRoot = "/"

func hostPath(path string) string { return filepath.Join(hostRoot, path) }

func quiet(name string, args ...string) error {
	command := exec.Command(name, args...)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	return command.Run()
}

func hasCommand(name string) bool { _, err := exec.LookPath(name); return err == nil }

// isOpenWrt reports a procd system. Its /var is a RAM disk, so state and
// binaries must live elsewhere.
func isOpenWrt() bool {
	return exists(hostPath("/etc/openwrt_release")) && exists(hostPath("/sbin/procd"))
}

// applianceHint explains where to go on NAS systems that rebuild their root
// file system at boot or update: a service written there would silently vanish.
func applianceHint() string {
	switch {
	case exists(hostPath("/etc/synoinfo.conf")):
		return "Synology DSM: use the .spk package or Container Manager (deploy/synology, deploy/docker)"
	case exists(hostPath("/etc/config/qpkg.conf")):
		return "QNAP: use Container Station with deploy/docker/compose.yaml"
	case exists(hostPath("/etc/unraid-version")):
		return "Unraid: use the Docker template in deploy/unraid"
	case exists(hostPath("/usr/bin/midclt")):
		return "TrueNAS: install a custom app from deploy/docker/compose.yaml"
	}
	return ""
}

func detectServiceManager(goos string) (serviceManager, error) {
	if goos == "freebsd" {
		return freebsdService{}, nil
	}
	if goos != "linux" {
		return nil, errors.New("service installation supports Linux and FreeBSD; use desktop mode on this system")
	}
	if hint := applianceHint(); hint != "" {
		return nil, errors.New("this system does not keep services installed outside its own package manager. " + hint)
	}
	switch {
	case exists(hostPath("/run/systemd/system")):
		return systemdService{}, nil
	case isOpenWrt():
		return procdService{}, nil
	case exists(hostPath("/sbin/openrc-run")):
		return openrcService{}, nil
	case exists(hostPath("/etc/init.d")) && hasCommand("start-stop-daemon") && (hasCommand("update-rc.d") || hasCommand("chkconfig")):
		return sysvService{}, nil
	}
	return nil, errors.New("no supported service manager found (systemd, procd, OpenRC, SysV init); run `" + binaryName() + " serve` under your own supervisor, or use the container image")
}

// installedServiceManager returns the manager whose definition is present.
func installedServiceManager() serviceManager {
	manager, err := detectServiceManager(runtime.GOOS)
	if err != nil || !exists(manager.path()) {
		return nil
	}
	return manager
}

func serviceInstalled() bool { return installedServiceManager() != nil }

const platformEnv = "OPENPLAYX_CONNECTOR_PLATFORM=1"

// keepsPlatformMode reports whether the installed definition already runs in
// platform mode, so an update without --platform does not leave it.
func keepsPlatformMode(manager serviceManager) bool {
	data, err := os.ReadFile(manager.path())
	return err == nil && strings.Contains(string(data), platformEnv)
}

// systemd

type systemdService struct{}

func (systemdService) name() string      { return "systemd" }
func (systemdService) path() string      { return unitPath() }
func (systemdService) mode() os.FileMode { return 0o644 }

// The platform setting lives in a drop-in on systemd, not in the unit.
func (systemdService) definition(s serviceSpec) string { return unitText(s.prefix, s.directory) }
func (systemdService) reload() error                   { return systemctl("daemon-reload") }
func (systemdService) enable() error                   { return systemctl("enable", serviceUnit()) }
func (systemdService) restart() error                  { return systemctl("restart", serviceUnit()) }
func (systemdService) active() error                   { return systemctl("is-active", "--quiet", serviceUnit()) }
func (systemdService) disable()                        { _ = systemctl("disable", "--now", serviceUnit()) }
func (systemdService) logs() string                    { return "journalctl -u " + serviceUnit() }

// OpenWrt

type procdService struct{}

func (procdService) name() string      { return "procd" }
func (procdService) path() string      { return "/etc/init.d/" + binaryName() }
func (procdService) mode() os.FileMode { return 0o755 }
func (procdService) definition(s serviceSpec) string {
	env := ""
	if s.platform {
		env = "\tprocd_set_param env " + platformEnv + "\n"
	}
	return fmt.Sprintf(`#!/bin/sh /etc/rc.common
# Written by "%[1]s install"; replaced on update.
START=95
STOP=10
USE_PROCD=1

start_service() {
	procd_open_instance
	procd_set_param command %[2]s serve --config-dir %[3]s
%[4]s	procd_set_param user %[1]s
	procd_set_param group %[1]s
	procd_set_param limits nofile="65535 65535"
	procd_set_param respawn 3600 5 0
	procd_set_param stdout 1
	procd_set_param stderr 1
	procd_close_instance
}
`, binaryName(), s.executable(), s.directory, env)
}
func (procdService) reload() error    { return nil }
func (p procdService) enable() error  { return quiet(p.path(), "enable") }
func (p procdService) restart() error { return quiet(p.path(), "restart") }
func (p procdService) active() error  { return quiet(p.path(), "running") }
func (p procdService) disable() {
	_ = quiet(p.path(), "stop")
	_ = quiet(p.path(), "disable")
}
func (procdService) logs() string { return "logread -e " + binaryName() }

// Alpine and other OpenRC systems

type openrcService struct{}

func (openrcService) name() string      { return "OpenRC" }
func (openrcService) path() string      { return "/etc/init.d/" + binaryName() }
func (openrcService) mode() os.FileMode { return 0o755 }
func (openrcService) definition(s serviceSpec) string {
	env := ""
	if s.platform {
		env = "export " + platformEnv + "\n"
	}
	return fmt.Sprintf(`#!/sbin/openrc-run
# Written by "%[1]s install"; replaced on update.
description="OpenPlayX %[5]s"
supervisor=supervise-daemon
command="%[2]s"
command_args="serve --config-dir %[3]s"
command_user="%[1]s:%[1]s"
respawn_delay=5
respawn_max=0
output_log="/var/log/%[1]s.log"
error_log="/var/log/%[1]s.log"
%[4]s
depend() {
	use net dns
	after firewall
}

start_pre() {
	checkpath --file --mode 0600 --owner %[1]s:%[1]s "/var/log/%[1]s.log"
}
`, binaryName(), s.executable(), s.directory, env, role)
}
func (openrcService) reload() error  { return nil }
func (openrcService) enable() error  { return quiet("rc-update", "add", binaryName(), "default") }
func (openrcService) restart() error { return quiet("rc-service", binaryName(), "restart") }
func (openrcService) active() error  { return quiet("rc-service", binaryName(), "status") }
func (openrcService) disable() {
	_ = quiet("rc-service", binaryName(), "stop")
	_ = quiet("rc-update", "del", binaryName(), "default")
}
func (openrcService) logs() string { return "/var/log/" + binaryName() + ".log" }

// Distributions still booting with SysV init scripts

type sysvService struct{}

func (sysvService) name() string      { return "SysV init" }
func (sysvService) path() string      { return "/etc/init.d/" + binaryName() }
func (sysvService) mode() os.FileMode { return 0o755 }
func (sysvService) definition(s serviceSpec) string {
	env := ""
	if s.platform {
		env = "export " + platformEnv + "\n"
	}
	// SysV init does not restart services; "supervise" is a small loop that
	// runs as the service account and does.
	return fmt.Sprintf(`#!/bin/sh
# Written by "%[1]s install"; replaced on update.
# chkconfig: 2345 95 10
# description: OpenPlayX %[5]s
### BEGIN INIT INFO
# Provides:          %[1]s
# Required-Start:    $remote_fs $network
# Required-Stop:     $remote_fs $network
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: OpenPlayX %[5]s
### END INIT INFO
pidfile=/var/run/%[1]s.pid
log=/var/log/%[1]s.log
%[4]s
case "$1" in
supervise)
	child=
	trap 'trap "" TERM; [ -z "$child" ] || kill "$child" 2>/dev/null; wait; exit 0' TERM INT
	while :; do
		%[2]s serve --config-dir %[3]s >>"$log" 2>&1 &
		child=$!
		wait "$child"
		sleep 5 &
		child=$!
		wait "$child"
	done
	;;
start)
	touch "$log" && chown %[1]s:%[1]s "$log" && chmod 0600 "$log"
	start-stop-daemon --start --oknodo --background --make-pidfile --pidfile "$pidfile" \
		--chuid %[1]s:%[1]s --startas /bin/sh -- "/etc/init.d/%[1]s" supervise
	;;
stop)
	start-stop-daemon --stop --oknodo --pidfile "$pidfile" --retry TERM/15/KILL/5
	rm -f "$pidfile"
	;;
restart|force-reload)
	"$0" stop
	"$0" start
	;;
status)
	pid="$(cat "$pidfile" 2>/dev/null)" && kill -0 "$pid" 2>/dev/null && pgrep -P "$pid" -f 'serve --config-dir' >/dev/null
	;;
*)
	echo "Usage: $0 {start|stop|restart|status}" >&2
	exit 2
	;;
esac
`, binaryName(), s.executable(), s.directory, env, role)
}
func (sysvService) reload() error { return nil }
func (sysvService) enable() error {
	if hasCommand("update-rc.d") {
		return quiet("update-rc.d", binaryName(), "defaults")
	}
	return quiet("chkconfig", "--add", binaryName())
}
func (s sysvService) restart() error { return quiet(s.path(), "restart") }
func (s sysvService) active() error  { return quiet(s.path(), "status") }
func (s sysvService) disable() {
	_ = quiet(s.path(), "stop")
	if hasCommand("update-rc.d") {
		// update-rc.d only removes links once the script is gone.
		_ = os.Remove(s.path())
		_ = quiet("update-rc.d", binaryName(), "remove")
	} else {
		_ = quiet("chkconfig", "--del", binaryName())
	}
}
func (sysvService) logs() string { return "/var/log/" + binaryName() + ".log" }

// FreeBSD

type freebsdService struct{}

func (freebsdService) rcName() string    { return strings.ReplaceAll(binaryName(), "-", "_") }
func (freebsdService) name() string      { return "FreeBSD rc.d" }
func (f freebsdService) path() string    { return "/usr/local/etc/rc.d/" + f.rcName() }
func (freebsdService) mode() os.FileMode { return 0o755 }
func (f freebsdService) definition(s serviceSpec) string {
	env := ""
	if s.platform {
		env = f.rcName() + "_env=\"" + platformEnv + "\"\n"
	}
	return fmt.Sprintf(`#!/bin/sh
# Written by "%[1]s install"; replaced on update.
#
# PROVIDE: %[2]s
# REQUIRE: NETWORKING LOGIN
# KEYWORD: shutdown

. /etc/rc.subr

name=%[2]s
rcvar=%[2]s_enable
load_rc_config $name
: ${%[2]s_enable:="NO"}
%[5]s
pidfile="/var/run/%[1]s.pid"
command="/usr/sbin/daemon"
command_args="-f -r -R 5 -P ${pidfile} -u %[1]s -o /var/log/%[1]s.log %[3]s serve --config-dir %[4]s"

run_rc_command "$1"
`, binaryName(), f.rcName(), s.executable(), s.directory, env)
}
func (freebsdService) reload() error    { return nil }
func (f freebsdService) enable() error  { return quiet("sysrc", f.rcName()+"_enable=YES") }
func (f freebsdService) restart() error { return quiet("service", f.rcName(), "restart") }
func (f freebsdService) active() error  { return quiet("service", f.rcName(), "status") }
func (f freebsdService) disable() {
	_ = quiet("service", f.rcName(), "stop")
	_ = quiet("sysrc", "-x", f.rcName()+"_enable")
}
func (freebsdService) logs() string { return "/var/log/" + binaryName() + ".log" }

// createAccount adds the system account with whatever tool this host has.
func createAccount(name string) error {
	_, groupErr := user.LookupGroup(name)
	var command *exec.Cmd
	switch {
	case runtime.GOOS == "freebsd":
		command = exec.Command("pw", "useradd", "-n", name, "-d", "/nonexistent", "-s", "/usr/sbin/nologin", "-c", "OpenPlayX service")
	case hasCommand("useradd"):
		// The previous Python installer created a system group of this name
		// for its components; reuse it instead of failing on --user-group.
		group := []string{"--user-group"}
		if groupErr == nil {
			group = []string{"--gid", name}
		}
		args := append([]string{"--system"}, group...)
		command = exec.Command("useradd", append(args, "--no-create-home", "--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", name)...)
	case isOpenWrt():
		// OpenWrt has no account tools; these are the functions its own
		// packages use. $1 is never interpreted as code.
		command = exec.Command("/bin/sh", "-c", `. /lib/functions.sh; gid="$(group_add_next "$1")" && user_add "$1" "" "$gid" "OpenPlayX service" /nonexistent /bin/false`, "sh", name)
	case hasCommand("adduser") && hasCommand("addgroup"): // BusyBox
		if groupErr != nil {
			if output, err := exec.Command("addgroup", "-S", name).CombinedOutput(); err != nil {
				return fmt.Errorf("addgroup: %v: %s", err, strings.TrimSpace(string(output)))
			}
		}
		command = exec.Command("adduser", "-S", "-D", "-H", "-h", "/nonexistent", "-s", "/sbin/nologin", "-G", name, name)
	default:
		return errors.New("no tool to create the service account (useradd or adduser)")
	}
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v: %s", filepath.Base(command.Path), err, strings.TrimSpace(string(output)))
	}
	return nil
}
