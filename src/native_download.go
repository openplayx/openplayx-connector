package main

// Downloading and unpacking a pinned package. Nothing is executed before its
// checksum matched, and an archive cannot write outside its folder.
import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ulikunitz/xz"
)

const (
	nativeStall       = 60 * time.Second
	nativeUnpackLimit = 4 << 30
)

func newNativeClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 30 * time.Second, TLSHandshakeTimeout: 20 * time.Second,
			DialContext: (&net.Dialer{Timeout: 20 * time.Second}).DialContext},
		// Release files are served from other hosts, but never without TLS.
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 10 || r.URL.Scheme != "https" && via[0].URL.Scheme == "https" {
				return errors.New("download_failed")
			}
			return nil
		},
	}
}

// diskError turns a full disk into its own code; others keep fallback.
func diskError(err error, fallback string) error {
	// 112 is ERROR_DISK_FULL.
	if errors.Is(err, syscall.ENOSPC) || runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(112)) {
		return errors.New("disk_full")
	}
	return errors.New(fallback)
}

// fetchPackage downloads a package to file and verifies it. An interrupted
// download continues where it stopped. progress receives the bytes so far.
func fetchPackage(ctx context.Context, client *http.Client, item nativePackage, file string, progress func(int64)) error {
	var err error
	for attempt := range 4 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		if err = fetchOnce(ctx, client, item, file, progress); err == nil || ctx.Err() != nil || err.Error() == "disk_full" {
			break
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func fetchOnce(ctx context.Context, client *http.Client, item nativePackage, file string, progress func(int64)) error {
	out, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return diskError(err, "folder_not_writable")
	}
	defer out.Close()
	digest := sha256.New()
	have, err := io.Copy(digest, out)
	if err != nil || have > item.Size {
		have = 0
	}
	if have < item.Size {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, "GET", item.URL, nil)
		if err != nil {
			return errors.New("download_failed")
		}
		request.Header.Set("User-Agent", "OpenPlayX-Connector/"+version)
		if have > 0 {
			request.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
		}
		response, err := client.Do(request)
		if err != nil {
			return errors.New("download_failed")
		}
		defer response.Body.Close()
		switch {
		case response.StatusCode == http.StatusPartialContent && strings.HasPrefix(response.Header.Get("Content-Range"), "bytes "+strconv.FormatInt(have, 10)+"-"):
		case response.StatusCode == http.StatusOK:
			have = 0
			digest.Reset()
		default:
			return errors.New("download_failed")
		}
		if err := errors.Join(out.Truncate(have), func() error { _, err := out.Seek(have, io.SeekStart); return err }()); err != nil {
			return diskError(err, "folder_not_writable")
		}
		// A connection that delivers nothing is given up and continued.
		stall := time.AfterFunc(nativeStall, cancel)
		defer stall.Stop()
		buffer := make([]byte, 128<<10)
		for {
			count, readErr := response.Body.Read(buffer)
			if count > 0 {
				stall.Reset(nativeStall)
				if have += int64(count); have > item.Size {
					break
				}
				if _, err := out.Write(buffer[:count]); err != nil {
					return diskError(err, "folder_not_writable")
				}
				digest.Write(buffer[:count])
				progress(have)
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return errors.New("download_failed")
			}
		}
		if have < item.Size {
			return errors.New("download_failed")
		}
	}
	if have != item.Size || hex.EncodeToString(digest.Sum(nil)) != item.SHA256 {
		_ = out.Truncate(0)
		return errors.New("checksum_mismatch")
	}
	progress(have)
	return nil
}

// unpack extracts a verified package into directory, which must exist.
func unpack(ctx context.Context, item nativePackage, file, directory string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return diskError(err, "folder_not_writable")
	}
	defer root.Close()
	left := int64(nativeUnpackLimit)
	if item.Format == "zip" {
		err = unzip(ctx, root, file, &left)
	} else {
		var in *os.File
		if in, err = os.Open(file); err == nil {
			defer in.Close()
			var reader io.Reader = in
			switch item.Format {
			case "file":
				err = writeEntry(ctx, root, item.Binary, in, 0o755, &left)
			case "tar.gz":
				if reader, err = gzip.NewReader(in); err == nil {
					err = untar(ctx, root, reader, &left)
				}
			case "tar.xz":
				if reader, err = xz.NewReader(in); err == nil {
					err = untar(ctx, root, reader, &left)
				}
			default:
				err = errors.New("package_invalid")
			}
		}
	}
	if err == nil {
		var info os.FileInfo
		if info, err = root.Stat(filepath.FromSlash(item.Binary)); err == nil {
			err = root.Chmod(filepath.FromSlash(item.Binary), info.Mode().Perm()|0o755)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return diskError(err, "package_invalid")
	}
	return nil
}

func untar(ctx context.Context, root *os.Root, reader io.Reader, left *int64) error {
	archive := tar.NewReader(reader)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(header.Name)
		switch header.Typeflag {
		case tar.TypeDir:
			if name != "." {
				err = root.MkdirAll(name, 0o755)
			}
		case tar.TypeReg:
			err = writeEntry(ctx, root, name, archive, os.FileMode(header.Mode).Perm(), left)
		case tar.TypeSymlink:
			err = linkEntry(root, name, header.Linkname)
		}
		if err != nil {
			return err
		}
	}
}

func unzip(ctx context.Context, root *os.Root, file string, left *int64) error {
	archive, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer archive.Close()
	for _, entry := range archive.File {
		name, mode := path.Clean(entry.Name), entry.Mode()
		if mode.IsDir() {
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
			continue
		}
		in, err := entry.Open()
		if err != nil {
			return err
		}
		if mode&os.ModeSymlink != 0 {
			var target []byte
			if target, err = io.ReadAll(io.LimitReader(in, 4096)); err == nil {
				err = linkEntry(root, name, string(target))
			}
		} else {
			err = writeEntry(ctx, root, name, in, mode.Perm(), left)
		}
		in.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func linkEntry(root *os.Root, name, target string) error {
	if path.IsAbs(target) || !filepath.IsLocal(filepath.FromSlash(path.Join(path.Dir(name), target))) {
		return errors.New("package_invalid")
	}
	if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return err
	}
	return root.Symlink(target, name)
}

type contextReader struct {
	ctx context.Context
	in  io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.in.Read(buffer)
}

func writeEntry(ctx context.Context, root *os.Root, name string, in io.Reader, mode os.FileMode, left *int64) error {
	if parent := path.Dir(name); parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	// Set-user-ID bits were dropped with Perm; the owner can always read.
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode|0o600)
	if err != nil {
		return err
	}
	written, err := io.Copy(out, io.LimitReader(contextReader{ctx, in}, *left+1))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if *left -= written; err == nil && *left < 0 {
		err = errors.New("package_invalid")
	}
	return err
}
