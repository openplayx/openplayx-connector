package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fakeHost(t *testing.T, files ...string) {
	t.Helper()
	root := t.TempDir()
	for _, file := range files {
		path := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := hostRoot
	hostRoot = root
	t.Cleanup(func() { hostRoot = old })
}

func TestDetectServiceManager(t *testing.T) {
	for _, test := range []struct {
		goos, want string
		files      []string
	}{
		{"linux", "systemd", []string{"run/systemd/system/x"}},
		{"linux", "procd", []string{"etc/openwrt_release", "sbin/procd"}},
		{"linux", "OpenRC", []string{"sbin/openrc-run"}},
		{"freebsd", "FreeBSD rc.d", nil},
	} {
		fakeHost(t, test.files...)
		manager, err := detectServiceManager(test.goos)
		if err != nil || manager.name() != test.want {
			t.Errorf("%s %v: got %v, %v; want %s", test.goos, test.files, manager, err, test.want)
		}
	}
}

func TestApplianceSystemsAreRefusedWithGuidance(t *testing.T) {
	for marker, want := range map[string]string{
		"etc/synoinfo.conf": "Synology", "etc/config/qpkg.conf": "QNAP",
		"etc/unraid-version": "Unraid", "usr/bin/midclt": "TrueNAS",
	} {
		// Synology and TrueNAS run systemd; the marker must win.
		fakeHost(t, marker, "run/systemd/system/x")
		if _, err := detectServiceManager("linux"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", marker, err)
		}
	}
}

func TestServiceDefinitions(t *testing.T) {
	for _, manager := range []serviceManager{procdService{}, openrcService{}, sysvService{}, freebsdService{}} {
		for _, platform := range []bool{false, true} {
			text := manager.definition(serviceSpec{prefix: "/opt/p", directory: "/state/d", platform: platform})
			if !strings.Contains(text, "/opt/p/current/"+binaryName()+" serve --config-dir /state/d") &&
				!(strings.Contains(text, `command="/opt/p/current/`+binaryName()+`"`) && strings.Contains(text, "serve --config-dir /state/d")) {
				t.Errorf("%s does not start the installed binary:\n%s", manager.name(), text)
			}
			if strings.Contains(text, platformEnv) != platform {
				t.Errorf("%s platform=%v not reflected", manager.name(), platform)
			}
			if strings.Contains(text, "%!") {
				t.Errorf("%s: bad format:\n%s", manager.name(), text)
			}
			if shell, err := exec.LookPath("sh"); err == nil {
				command := exec.Command(shell, "-n")
				command.Stdin = strings.NewReader(text)
				if output, err := command.CombinedOutput(); err != nil {
					t.Errorf("%s syntax: %s", manager.name(), output)
				}
			}
		}
	}
}

func TestApplyEnvironment(t *testing.T) {
	defer func() { managementPort = 9080 }()
	stored := obj{"listen": "0.0.0.0", "port": 9080, "https": false, "allowedHosts": []any{"localhost"}}
	t.Setenv(envPort, "19080")
	t.Setenv(envAllowedHosts, "192.168.1.10, nas.local")
	result, err := applyEnvironment(stored)
	if err != nil {
		t.Fatal(err)
	}
	if number, _ := port(result["port"]); number != 19080 || len(result["allowedHosts"].([]any)) != 3 {
		t.Fatalf("got %v", result)
	}
	if len(stored["allowedHosts"].([]any)) != 1 {
		t.Fatal("stored settings were modified")
	}
	if validPlatformTarget("x", "smb", "127.0.0.1", 19080) == nil {
		t.Fatal("the overridden management port must not be publishable")
	}
	for _, bad := range []string{"http://nas", "nas:9080", "*"} {
		t.Setenv(envAllowedHosts, bad)
		if _, err := applyEnvironment(stored); err == nil {
			t.Errorf("accepted host %q", bad)
		}
	}
	t.Setenv(envAllowedHosts, "")
	t.Setenv(envPort, "0")
	if _, err := applyEnvironment(stored); err == nil {
		t.Error("accepted port 0")
	}
}

func TestContainerAccountIsNeverRoot(t *testing.T) {
	for _, value := range []string{"0", "-1", "root"} {
		t.Setenv("PUID", value)
		if _, err := accountID("PUID"); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
}

func TestPruneReleases(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"1", "2", "3"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, binaryName()), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pruneReleases(root, filepath.Join(root, "3"), filepath.Join(root, "2"))
	if exists(filepath.Join(root, "1")) || !exists(filepath.Join(root, "2")) || !exists(filepath.Join(root, "3")) {
		t.Fatal("wrong releases removed")
	}
}

func TestMakeTraversableIgnoresUmask(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	privateUmask()
	if err := makeTraversable(filepath.Join(root, "opt", "app", "releases")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{"": 0o700, "opt": 0o755, "opt/app": 0o755, "opt/app/releases": 0o755} {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%q: %v %v, want %v", path, info.Mode(), err, want)
		}
	}
}

// The add-on names the image tag it pulls.
func TestHomeAssistantVersionMatches(t *testing.T) {
	release, err := os.ReadFile("../VERSION")
	if err != nil {
		t.Skip("source tree without packaging files")
	}
	addon, err := os.ReadFile("../deploy/home-assistant/openplayx_connector/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(addon), `version: "`+strings.TrimSpace(string(release))+`"`) {
		t.Fatal("deploy/home-assistant version differs from VERSION")
	}
}

// Installed services store media outside the private state directory.
func TestSystemdUnitAllowsMediaFolders(t *testing.T) {
	text := unitText("/opt/openplayx-connector", "/var/lib/openplayx-connector")
	if !strings.Contains(text, "\nReadWritePaths=/var/lib/openplayx-connector -/srv -/mnt -/media\n") || strings.Contains(text, "%!") {
		t.Fatalf("got:\n%s", text)
	}
	reference, err := os.ReadFile("../deploy/openplayx-connector.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(reference), text[strings.Index(text, "[Service]"):]) {
		t.Error("deploy/openplayx-connector.service differs from the installed unit")
	}
}

// A folder of the image itself must not be mistaken for a volume.
func TestPlainFolderIsNotAMount(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "media")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if isMount(folder) || isMount(folder+"-missing") {
		t.Fatal("reported as a mount")
	}
}
