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
	"slices"
	"strconv"
	"strings"
	"time"
)

func serviceUnit() string { return binaryName() + ".service" }

func unitPath() string { return filepath.Join("/etc/systemd/system", serviceUnit()) }

// Units of the previous Python deployment, migrated away by install.
func legacyUnits() []string {
	frp := map[string]string{roleRelay: "frps", roleConnector: "frpc"}[role]
	return []string{"openplayx-" + role + "-manager.service", "openplayx-" + role + "-sing-box.service", "openplayx-" + role + "-" + frp + ".service"}
}

func systemctl(args ...string) error {
	command := exec.Command("systemctl", args...)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	return command.Run()
}

// requireServiceManager returns the host's init system for a root command.
func requireServiceManager() (serviceManager, error) {
	manager, err := detectServiceManager(runtime.GOOS)
	if err != nil {
		return nil, err
	}
	if os.Geteuid() != 0 {
		return nil, errors.New("requires root")
	}
	return manager, nil
}

type installOptions struct {
	directory, prefix, enroll string
	enableLAN, platform       bool
}

func installFlags(name string) installOptions {
	flags, directory := newFlags(name)
	prefix := flags.String("prefix", "/opt/openplayx-"+role, "installation prefix for binary releases")
	enableLAN := flags.Bool("enable-lan", false, "Connector only: migrate an existing loopback configuration to LAN access")
	platform := flags.Bool("platform", false, "Connector only: run the service in platform account mode")
	enroll := flags.String("enroll", "", "Connector only: import a pre-registration file from the account page (implies --platform)")
	_ = flags.Parse(os.Args[2:])
	return installOptions{directory: *directory, prefix: *prefix, enroll: *enroll, enableLAN: *enableLAN, platform: *platform || *enroll != ""}
}

func platformDropIn() string {
	return filepath.Join("/etc/systemd/system", serviceUnit()+".d", "platform.conf")
}

func unitText(prefix, directory string) string {
	writable := ""
	if role == roleConnector {
		// Where media of installed services may live; "-" allows for absence.
		writable = " -/srv -/mnt -/media"
	}
	return fmt.Sprintf(`[Unit]
Description=OpenPlayX %[1]s (manager + embedded sing-box + %[4]s)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%[2]s
Group=%[2]s
ExecStart=%[3]s/current/%[2]s serve --config-dir %[5]s
Restart=on-failure
RestartSec=5
UMask=0077
LimitNOFILE=65535
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ReadWritePaths=%[5]s%[6]s
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
`, role, binaryName(), prefix, map[string]string{roleRelay: "frps", roleConnector: "frpc"}[role], directory, writable)
}

// linuxMedia is where installed services keep media on a Linux host.
const linuxMedia = "/srv/openplayx/media"

// createMediaFolder gives the service account a media folder outside its
// private state. Failing is fine: another folder can be chosen when a service
// is installed.
func createMediaFolder(uid, gid int) {
	if exists(linuxMedia) {
		return
	}
	if err := makeTraversable(linuxMedia); err == nil {
		err = os.Lchown(linuxMedia, uid, gid)
		if err != nil {
			fmt.Fprintln(os.Stderr, "cannot prepare", linuxMedia+":", err)
		}
	}
}

// ensureAccount creates the dedicated system account the service runs as.
func ensureAccount() (int, int, error) {
	name := binaryName()
	if _, err := user.Lookup(name); err != nil {
		if err := createAccount(name); err != nil {
			return 0, 0, err
		}
	}
	account, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, _ := strconv.Atoi(account.Uid)
	gid, _ := strconv.Atoi(account.Gid)
	return uid, gid, nil
}

func chownTree(directory string, uid, gid int) error {
	return filepath.Walk(directory, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	})
}

func copyExecutable(destination string) error {
	source, err := os.Executable()
	if err != nil {
		return err
	}
	if source, err = filepath.EvalSymlinks(source); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err = io.Copy(output, input); err == nil {
		err = output.Sync()
	}
	if closeErr := output.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(destination, 0o755)
	}
	return err
}

func switchLink(link, target string) error {
	temporary := link + ".next"
	_ = os.Remove(temporary)
	if err := os.Symlink(target, temporary); err != nil {
		return err
	}
	return os.Rename(temporary, link)
}

// isGoRelease reports whether a release directory holds this Go binary
// rather than a release of the previous Python deployment.
func isGoRelease(directory string) bool { return exists(filepath.Join(directory, binaryName())) }

// waitActive confirms that a restarted service really runs. systemd reports a
// crashing service itself; the supervisors of the other systems count as
// "running" while they respawn it, so there the manager port must also answer.
func waitActive(manager serviceManager, directory string) error {
	time.Sleep(2 * time.Second)
	if _, systemd := manager.(systemdService); systemd {
		return manager.active()
	}
	var err error
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		if err = checkManager(directory); err == nil {
			return manager.active()
		}
	}
	return err
}

// commandLink is the convenience path of the installed binary.
func commandLink() string {
	directory := "/usr/local/bin"
	if isOpenWrt() { // not in PATH there
		directory = "/usr/bin"
	}
	return filepath.Join(directory, binaryName())
}

// requireFreeSpace refuses an install that would fill a small flash device,
// before anything is written.
func requireFreeSpace(directory string) error {
	source, err := os.Executable()
	if err != nil {
		return err
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	const margin = 4 << 20
	free, err := freeSpace(directory)
	if err == nil && free < uint64(info.Size())+margin {
		return fmt.Errorf("not enough space in %s: %d MiB free, %d MiB needed; choose another disk with --prefix", directory, free>>20, (uint64(info.Size())+margin)>>20)
	}
	return nil
}

// makeTraversable creates path and gives every directory it had to create mode
// 0755 despite the 077 umask: systems without /opt would otherwise get one the
// service account cannot enter. Existing directories keep their mode.
func makeTraversable(path string) error {
	if exists(path) {
		return nil
	}
	if parent := filepath.Dir(path); parent != path {
		if err := makeTraversable(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		return err
	}
	return os.Chmod(path, 0o755)
}

// pruneReleases keeps only the given releases. systemd hosts keep all of
// them as before; the other hosts are often routers with little flash.
func pruneReleases(releases string, keep ...string) {
	entries, err := os.ReadDir(releases)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path := filepath.Join(releases, entry.Name())
		if resolved, err := filepath.EvalSymlinks(path); err == nil && !slices.Contains(keep, resolved) && isGoRelease(path) {
			_ = os.RemoveAll(path)
		}
	}
}

func cmdInstall(_ []string) error {
	options := installFlags(os.Args[1])
	if options.enableLAN && role != roleConnector {
		return errors.New("--enable-lan is only supported by Connector")
	}
	if options.platform && role != roleConnector {
		return errors.New("--platform and --enroll are only supported by Connector")
	}
	manager, err := requireServiceManager()
	if err != nil {
		return err
	}
	directory, err := filepath.Abs(options.directory)
	if err != nil {
		return err
	}
	prefix, err := filepath.Abs(options.prefix)
	if err != nil {
		return err
	}
	if strings.ContainsAny(directory+prefix, " \t\n") {
		return errors.New("paths cannot contain whitespace")
	}
	uid, gid, err := ensureAccount()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		return err
	}
	store, err := NewStore(directory, role)
	if err != nil {
		return err
	}
	if options.enableLAN {
		if _, err = store.enableLAN(); err != nil {
			return err
		}
	}
	if options.enroll != "" {
		if err = stageEnrollment(options.enroll, store); err != nil {
			return err
		}
	}
	if err = NewAdmin(store.dir).bootstrap(false); err != nil {
		return err
	}
	if err = chownTree(store.dir, uid, gid); err != nil {
		return err
	}
	releases := filepath.Join(prefix, "releases")
	if err = makeTraversable(releases); err != nil {
		return err
	}
	if err = requireFreeSpace(releases); err != nil {
		return err
	}
	release := filepath.Join(releases, strconv.FormatInt(time.Now().UnixNano(), 10))
	if err = os.Mkdir(release, 0o755); err != nil {
		return err
	}
	// The process umask is 077; the service account must be able to traverse
	// to and execute the binary, which holds no secrets.
	for _, directory := range []string{prefix, releases, release} {
		if err = os.Chmod(directory, 0o755); err != nil {
			return err
		}
	}
	if err = copyExecutable(filepath.Join(release, binaryName())); err != nil {
		_ = os.RemoveAll(release)
		return err
	}
	current := filepath.Join(prefix, "current")
	// oldTarget may be a release of the previous Python deployment, whose
	// units start components through current/bin; previous is only ever a
	// Go release, usable by rollback.
	oldTarget, _ := filepath.EvalSymlinks(current)
	previous := ""
	if oldTarget != "" && isGoRelease(oldTarget) {
		previous = oldTarget
	}
	// Stop the previous Python units (same ports) but keep their unit files
	// until the new service is confirmed active, so a failure can restore them.
	legacy := []string{}
	_, systemd := manager.(systemdService)
	if systemd {
		for _, unit := range legacyUnits() {
			if exists(filepath.Join("/etc/systemd/system", unit)) {
				legacy = append(legacy, unit)
			}
		}
	}
	for _, unit := range legacy {
		_ = systemctl("disable", "--now", unit)
	}
	spec := serviceSpec{prefix: prefix, directory: store.dir, platform: options.platform || keepsPlatformMode(manager)}
	oldDefinition, _ := os.ReadFile(manager.path())
	if err = os.MkdirAll(filepath.Dir(manager.path()), 0o755); err != nil {
		return err
	}
	if err = writeDefinition(manager, []byte(manager.definition(spec))); err != nil {
		return err
	}
	if spec.platform && runtime.GOOS == "linux" && !isOpenWrt() {
		createMediaFolder(uid, gid)
	}
	if options.platform && systemd {
		// A drop-in survives later install/update runs without --platform.
		if err = os.MkdirAll(filepath.Dir(platformDropIn()), 0o755); err != nil {
			return err
		}
		if err = os.WriteFile(platformDropIn(), []byte("[Service]\nEnvironment=OPENPLAYX_CONNECTOR_PLATFORM=1\n"), 0o644); err != nil {
			return err
		}
	}
	if err = switchLink(current, release); err != nil {
		return err
	}
	started := manager.reload()
	if started == nil {
		started = manager.enable()
	}
	if started == nil {
		started = manager.restart()
	}
	if started == nil {
		started = waitActive(manager, store.dir)
	}
	if started != nil {
		if oldTarget != "" {
			_ = switchLink(current, oldTarget)
		} else {
			_ = os.Remove(current)
		}
		if previous != "" {
			if len(oldDefinition) > 0 {
				_ = writeDefinition(manager, oldDefinition)
				_ = manager.reload()
			}
			_ = manager.restart()
		} else {
			manager.disable()
			_ = os.Remove(manager.path())
			_ = manager.reload()
			for _, unit := range legacy {
				_ = systemctl("enable", "--now", unit)
			}
		}
		if release != oldTarget {
			_ = os.RemoveAll(release)
		}
		return fmt.Errorf("service failed to start; previous installation restored (logs: %s)", manager.logs())
	}
	if previous != "" {
		_ = switchLink(filepath.Join(prefix, "previous"), previous)
	}
	if !systemd {
		active, _ := filepath.EvalSymlinks(current)
		pruneReleases(releases, active, previous)
	}
	if isOpenWrt() {
		// sysupgrade keeps the listed files. The binary is left out: it would
		// not fit the RAM-backed backup of small devices.
		keep := store.dir + "/\n" + manager.path() + "\n"
		_ = os.WriteFile(filepath.Join("/lib/upgrade/keep.d", binaryName()), []byte(keep), 0o644)
	}
	// Convenience command path for status/apply/check; only replaced when it
	// is absent or already ours.
	command := commandLink()
	if target, err := os.Readlink(command); err != nil && !exists(command) || err == nil && strings.HasPrefix(target, prefix+"/") {
		_ = switchLink(command, filepath.Join(current, binaryName()))
	}
	for _, unit := range legacy {
		_ = os.Remove(filepath.Join("/etc/systemd/system", unit))
	}
	if len(legacy) > 0 {
		_ = systemctl("daemon-reload")
		fmt.Println("Removed previous Python units:", strings.Join(legacy, ", "))
	}
	fmt.Printf("Installed %s %s as %s (config %s).\n", binaryName(), version, manager.name()+" service", store.dir)
	if options.enroll != "" {
		fmt.Println("Pre-registration staged: the service claims its platform identity within seconds; check https://openplayx.com/account/connectors.")
	}
	if exists(store.file("bootstrap-token")) {
		fmt.Println("No administrator password yet: read bootstrap-token in", store.dir, "to sign in (15 minute expiry).")
	}
	return nil
}

func cmdRollback(_ []string) error {
	options := installFlags("rollback")
	prefixFlag := &options.prefix
	manager, err := requireServiceManager()
	if err != nil {
		return err
	}
	prefix, err := filepath.Abs(*prefixFlag)
	if err != nil {
		return err
	}
	previous, err := filepath.EvalSymlinks(filepath.Join(prefix, "previous"))
	if err != nil || !isGoRelease(previous) {
		return errors.New("no previous release")
	}
	current, _ := filepath.EvalSymlinks(filepath.Join(prefix, "current"))
	if err = switchLink(filepath.Join(prefix, "current"), previous); err != nil {
		return err
	}
	if err = manager.restart(); err == nil {
		err = waitActive(manager, options.directory)
	}
	if err != nil {
		if current != "" {
			_ = switchLink(filepath.Join(prefix, "current"), current)
			_ = manager.restart()
		}
		return errors.New("previous release failed to start; current release restored")
	}
	if current != "" {
		_ = switchLink(filepath.Join(prefix, "previous"), current)
	}
	fmt.Println("Rolled back to", previous)
	return nil
}

func cmdUninstall(_ []string) error {
	options := installFlags("uninstall")
	prefixFlag := &options.prefix
	manager, err := requireServiceManager()
	if err != nil {
		return err
	}
	manager.disable()
	_ = os.Remove(manager.path())
	_ = os.Remove(filepath.Join("/lib/upgrade/keep.d", binaryName()))
	command := commandLink()
	if target, err := os.Readlink(command); err == nil && strings.HasPrefix(target, *prefixFlag+"/") {
		_ = os.Remove(command)
	}
	_ = manager.reload()
	fmt.Println("Service removed. Configuration, credentials and releases preserved at", *prefixFlag, "and the config directory.")
	return nil
}

func writeDefinition(manager serviceManager, data []byte) error {
	if err := os.WriteFile(manager.path(), data, manager.mode()); err != nil {
		return err
	}
	// The process umask is 077.
	return os.Chmod(manager.path(), manager.mode())
}

// serviceController applies a revision to the installed service from the
// CLI: the service starts last-good.json at boot and publishes runtime.json.
type serviceController struct {
	store   *Store
	manager serviceManager
}

func (c *serviceController) Restart(cfg obj, plan *Plan) error {
	if err := atomicWrite(c.store.file("last-good.json"), cfg); err != nil {
		return err
	}
	restoreOwnership(c.store.dir)
	since := time.Now().UnixNano()
	if err := c.manager.restart(); err != nil {
		return err
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(time.Second)
		state, err := readObj(c.store.file("runtime.json"))
		if err != nil {
			continue
		}
		updated, _ := intValue(state["updatedAt"])
		if updated < since {
			continue
		}
		components, _ := state["components"].(obj)
		failed, active := false, len(components) > 0
		for _, value := range components {
			failed = failed || value == "failed"
			active = active && value == "active"
		}
		if failed {
			return errors.New("components failed to start")
		}
		if active && canonical(state["revision"]) == canonical(plan.Revision) {
			return nil
		}
	}
	return errors.New("timed out waiting for components")
}

func (c *serviceController) Stop() error {
	_ = os.Remove(c.store.file("last-good.json"))
	return c.manager.restart()
}

func (c *serviceController) Components() map[string]string { return c.store.recordedComponents() }
