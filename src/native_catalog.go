package main

// Services this Connector can install and run by itself: which packages exist
// for this device, and whether the device has what they need. Every package is
// pinned by address, size and SHA-256 in native_packages.json, written by
// scripts/update-native-packages.py.
import (
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type nativePackage struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Format is file, zip, tar.gz or tar.xz; Binary is the program inside.
	Format string `json:"format"`
	Binary string `json:"binary"`
}

type nativeRelease struct {
	Version   string                     `json:"version"`
	Platforms map[string][]nativePackage `json:"platforms"`
}

//go:embed native_packages.json
var nativePackagesJSON []byte

func nativeReleases() map[string]nativeRelease {
	releases := map[string]nativeRelease{}
	if err := json.Unmarshal(nativePackagesJSON, &releases); err != nil {
		panic("native_packages.json: " + err.Error())
	}
	return releases
}

// nativePlatform names the packages this device can run. Linux systems with
// the musl C library (Alpine, OpenWrt) need their own builds.
func nativePlatform() string {
	system := runtime.GOOS
	if system == "linux" && muslSystem() {
		system = "linux-musl"
	}
	if runtime.GOARCH == "arm" && !armv7() {
		return system + "/armv6" // no packages
	}
	return system + "/" + runtime.GOARCH
}

func anyFile(patterns ...string) bool {
	for _, pattern := range patterns {
		if found, _ := filepath.Glob(hostPath(pattern)); len(found) > 0 {
			return true
		}
	}
	return false
}

func muslSystem() bool {
	return anyFile("/lib/ld-musl-*.so.1") && !anyFile("/lib/ld-linux*.so*", "/lib64/ld-linux*.so*", "/lib/*/ld-linux*.so*")
}

func armv7() bool {
	raw, err := os.ReadFile(hostPath("/proc/cpuinfo"))
	return err == nil && (strings.Contains(string(raw), "ARMv7") || strings.Contains(string(raw), "ARMv8") || strings.Contains(string(raw), "architecture: 7") || strings.Contains(string(raw), "architecture: 8"))
}

func hasLibrary(name string) bool {
	return anyFile("/lib/"+name, "/lib64/"+name, "/usr/lib/"+name, "/usr/lib64/"+name, "/usr/local/lib/"+name, "/lib/*/"+name, "/usr/lib/*/"+name)
}

// nativeProblem says why a service cannot be installed here: a code for the
// page and what is missing. Both are empty when it can.
func (n *nativeManager) nativeProblem(id string) (code, detail string) {
	software, ok := nativeSoftwareByID[id]
	if !ok || len(n.releases[id].Platforms[n.platform]) == 0 || software.supported != nil && !software.supported() {
		return "platform_unsupported", ""
	}
	if !strings.HasPrefix(n.platform, "linux") {
		return "", ""
	}
	missing := []string{}
	for _, library := range software.libraries {
		if !hasLibrary(library) {
			missing = append(missing, library)
		}
	}
	if len(missing) > 0 {
		return "library_missing", strings.Join(missing, ", ")
	}
	if software.ffmpeg && strings.HasPrefix(n.platform, "linux-musl") {
		if _, err := exec.LookPath("ffmpeg"); err != nil {
			return "library_missing", "ffmpeg"
		}
	}
	return "", ""
}

func packagesSize(packages []nativePackage) (total int64) {
	for _, item := range packages {
		total += item.Size
	}
	return total
}
