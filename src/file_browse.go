package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// A folder is read up to fileReadLimit entries, so the sorted first
	// fileListLimit are the right ones in all but absurdly large folders.
	fileReadLimit = 20000
	fileListLimit = 2000
	// fileByteLimit bounds what a server may send for one operation.
	fileByteLimit    = 32 << 20
	fileBrowseBudget = 15 * time.Second
)

// fileEntry is one item of a folder on a file service. Modified is left out
// of the reply when the service does not tell it (SMB shares).
type fileEntry struct {
	Name     string    `json:"name"`
	Dir      bool      `json:"dir"`
	Bytes    int64     `json:"bytes"`
	Modified time.Time `json:"modified,omitzero"`
}

// fileSession reads folders of one file service. Paths start with "/"; on SMB
// the first part is the share. A context that ends during a call also ends the
// session. List returns folders first and at most fileListLimit+1 entries: the
// extra one says that the folder has more.
type fileSession interface {
	List(ctx context.Context, path string) ([]fileEntry, error)
	Stat(ctx context.Context, path string) (fileEntry, error)
	Close() error
}

// hostKeyError reports the key of an SFTP server the user has not confirmed
// (host_key_unknown) or that differs from the confirmed one (host_key_changed).
type hostKeyError struct{ Code, Fingerprint string }

func (e *hostKeyError) Error() string { return e.Code }

// fileError is a code the UI translates. The text of the server or library
// is never passed on: it can hold addresses, account names or anything else.
type fileError string

func (e fileError) Error() string { return string(e) }

// fileFault turns an error into its code; fallback is for errors that say
// nothing by themselves.
func fileFault(ctx context.Context, err error, fallback string) error {
	if err == nil {
		return nil
	}
	var key *hostKeyError
	if errors.As(err, &key) {
		return key
	}
	// The connection is closed when the context ends, so any error may follow.
	var network net.Error
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
		return fileError("timeout")
	}
	var code fileError
	if errors.As(err, &code) {
		return code
	}
	if errors.Is(err, os.ErrNotExist) {
		return fileError("not_found")
	}
	if errors.Is(err, os.ErrPermission) {
		return fileError("access_denied")
	}
	return fileError(fallback)
}

// openFiles connects and signs in to a smb, webdav or sftp service.
func openFiles(ctx context.Context, t platformTarget) (fileSession, error) {
	switch t.Type {
	case "smb":
		return openSMB(ctx, t)
	case "webdav":
		return openWebDAV(ctx, t)
	case "sftp":
		return openSFTP(ctx, t)
	}
	return nil, fileError("unsupported_service")
}

func dialFiles(ctx context.Context, t platformTarget) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(t.Host, strconv.Itoa(t.Port)))
	if err != nil {
		return nil, fileFault(ctx, err, "connect_failed")
	}
	return conn, nil
}

// closeOnDone closes the connection when ctx ends, which unblocks every read
// and write of the protocol libraries. Call the result when the work is done.
func closeOnDone(ctx context.Context, conn net.Conn) func() bool {
	return context.AfterFunc(ctx, func() { _ = conn.Close() })
}

// cleanFilePath makes the path absolute and resolves "..", which stops at "/".
func cleanFilePath(value string) (string, error) {
	if strings.ContainsRune(value, 0) || len(value) > 4096 {
		return "", fileError("not_found")
	}
	return path.Clean("/" + value), nil
}

// fileName accepts names that are one path segment; anything else sent by a
// server could point outside the folder.
func fileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

// finishList sorts what a server returned and applies the limit.
func finishList(entries []fileEntry) []fileEntry {
	result := make([]fileEntry, 0, len(entries))
	for _, entry := range entries {
		if fileName(entry.Name) {
			result = append(result, tidyEntry(entry))
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Dir != result[j].Dir {
			return result[i].Dir
		}
		return naturalLess(result[i].Name, result[j].Name)
	})
	if len(result) > fileListLimit+1 {
		result = result[:fileListLimit+1]
	}
	return result
}

func tidyEntry(entry fileEntry) fileEntry {
	if entry.Dir || entry.Bytes < 0 {
		entry.Bytes = 0
	}
	entry.Modified = entry.Modified.UTC()
	// JSON cannot carry other years; servers send them for "unknown".
	if year := entry.Modified.Year(); year <= 1601 || year > 9999 {
		entry.Modified = time.Time{}
	}
	return entry
}

// naturalLess ignores case and compares numbers by value: "E2" before "E10".
func naturalLess(a, b string) bool {
	x, y := strings.ToLower(a), strings.ToLower(b)
	for x != "" && y != "" {
		m, n := digits(x), digits(y)
		if m > 0 && n > 0 {
			left, right := strings.TrimLeft(x[:m], "0"), strings.TrimLeft(y[:n], "0")
			if len(left) != len(right) {
				return len(left) < len(right)
			}
			if left != right {
				return left < right
			}
			x, y = x[m:], y[n:]
			continue
		}
		if x[0] != y[0] {
			return x[0] < y[0]
		}
		x, y = x[1:], y[1:]
	}
	if x != "" || y != "" {
		return x == ""
	}
	return a < b
}

func digits(value string) int {
	n := 0
	for n < len(value) && value[n] >= '0' && value[n] <= '9' {
		n++
	}
	return n
}

// browseFiles lists a folder of a saved service for the manager page.
func (p *connectorPlatform) browseFiles(ctx context.Context, id, folder string) (any, error) {
	target, ok := p.target(id)
	if !ok {
		return nil, errors.New("service_not_found")
	}
	folder, err := cleanFilePath(folder)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, fileBrowseBudget)
	defer cancel()
	session, err := openFiles(ctx, target)
	if err != nil {
		var key *hostKeyError
		if errors.As(err, &key) {
			// Not an error reply: the page needs the fingerprint to ask the user.
			return obj{"path": folder, "entries": []fileEntry{}, "truncated": false, "code": key.Code, "hostKey": key.Fingerprint}, nil
		}
		return nil, err
	}
	defer session.Close()
	entries, err := session.List(ctx, folder)
	if err != nil {
		return nil, err
	}
	truncated := len(entries) > fileListLimit
	if truncated {
		entries = entries[:fileListLimit]
	}
	return obj{"path": folder, "entries": entries, "truncated": truncated}, nil
}

func init() {
	platformQuery("POST /api/platform/files", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		folder, ok := data["path"].(string)
		if !ok && data["path"] != nil {
			return nil, errors.New("invalid_request")
		}
		return p.browseFiles(r.Context(), stringValue(data["id"]), folder)
	})
}
