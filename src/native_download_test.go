package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func packageOf(data []byte, url, format, binary string) nativePackage {
	sum := sha256.Sum256(data)
	return nativePackage{Name: "tool", URL: url, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Format: format, Binary: binary}
}

func TestFetchPackageResumesAndVerifies(t *testing.T) {
	data := bytes.Repeat([]byte("package"), 50000)
	ranges := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		http.ServeContent(w, r, "tool", time.Time{}, bytes.NewReader(data))
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(file, data[:1000], 0o600); err != nil {
		t.Fatal(err)
	}
	seen := int64(0)
	if err := fetchPackage(t.Context(), server.Client(), packageOf(data, server.URL, "file", "tool"), file, func(n int64) { seen = n }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); !bytes.Equal(got, data) || seen != int64(len(data)) || len(ranges) != 1 || ranges[0] != "bytes=1000-" {
		t.Fatal(len(got), seen, ranges)
	}
	// A finished file is verified again, not downloaded again.
	if err := fetchPackage(t.Context(), server.Client(), packageOf(data, server.URL, "file", "tool"), file, func(int64) {}); err != nil || len(ranges) != 1 {
		t.Fatal(err, ranges)
	}
	wrong := packageOf(data, server.URL, "file", "tool")
	wrong.SHA256 = hex.EncodeToString(make([]byte, 32))
	if err := fetchOnce(t.Context(), server.Client(), wrong, file, func(int64) {}); err == nil || err.Error() != "checksum_mismatch" {
		t.Fatal(err)
	}
	if info, _ := os.Stat(file); info.Size() != 0 {
		t.Fatal("a file that failed verification is kept")
	}
}

type entry struct {
	name, text, link string
	mode             int64
}

func tarball(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var out bytes.Buffer
	compressed := gzip.NewWriter(&out)
	archive := tar.NewWriter(compressed)
	for _, e := range entries {
		header := &tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.text)), Typeflag: tar.TypeReg}
		if e.link != "" {
			header.Typeflag, header.Linkname = tar.TypeSymlink, e.link
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		_, _ = archive.Write([]byte(e.text))
	}
	archive.Close()
	compressed.Close()
	return out.Bytes()
}

func TestUnpackStaysInItsFolder(t *testing.T) {
	attempt := func(format string, data []byte) (string, error) {
		parent := t.TempDir()
		directory := filepath.Join(parent, "app")
		_ = os.Mkdir(directory, 0o755)
		file := filepath.Join(parent, "archive")
		_ = os.WriteFile(file, data, 0o600)
		err := unpack(context.Background(), packageOf(data, "", format, "bin/tool"), file, directory)
		if entries, _ := os.ReadDir(parent); len(entries) != 2 {
			t.Fatal("wrote outside its folder:", entries)
		}
		return directory, err
	}
	directory, err := attempt("tar.gz", tarball(t, entry{name: "bin/tool", text: "run", mode: 0o644}, entry{name: "bin/alias", link: "tool"}))
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(filepath.Join(directory, "bin", "alias")); info == nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatal("the program is not executable")
	}
	good := entry{name: "bin/tool", text: "run", mode: 0o755}
	for name, entries := range map[string][]entry{
		"parent":       {good, {name: "../evil", text: "x", mode: 0o644}},
		"absolute":     {good, {name: "/evil", text: "x", mode: 0o644}},
		"link":         {good, {name: "out", link: "../.."}, {name: "out/evil", text: "x", mode: 0o644}},
		"absoluteLink": {good, {name: "out", link: "/etc"}},
		"twice":        {good, good},
		"noProgram":    {{name: "readme", text: "x", mode: 0o644}},
	} {
		if _, err := attempt("tar.gz", tarball(t, entries...)); err == nil || err.Error() != "package_invalid" {
			t.Errorf("%s: %v", name, err)
		}
	}
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, name := range []string{"bin/tool", "../evil"} {
		w, _ := archive.Create(name)
		_, _ = w.Write([]byte("x"))
	}
	archive.Close()
	if _, err := attempt("zip", out.Bytes()); err == nil {
		t.Error("zip entry outside the folder accepted")
	}
}
