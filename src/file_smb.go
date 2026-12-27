package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cloudsoda/go-smb2"
)

// smbShares is the part of an SMB connection smbFiles needs. Paths are
// relative to the share and use "/"; "" is the share itself.
type smbShares interface {
	shares(ctx context.Context) ([]string, error)
	list(ctx context.Context, share, folder string) ([]fileEntry, error)
	stat(ctx context.Context, share, name string) (fileEntry, error)
	close() error
}

type smbFiles struct{ smbShares }

func openSMB(ctx context.Context, t platformTarget) (fileSession, error) {
	user, domain := t.Username, t.Domain
	if before, after, ok := strings.Cut(user, `\`); ok && domain == "" {
		domain, user = before, after
	}
	if user != "" {
		conn, err := dialSMB(ctx, t, user, t.Password, domain)
		if err != nil {
			return nil, err
		}
		return &smbFiles{conn}, nil
	}
	// Servers without accounts take "Guest" or an empty name, not always both.
	conn, err := dialSMB(ctx, t, "Guest", "", "")
	if err == fileError("auth_failed") {
		conn, err = dialSMB(ctx, t, "", "", "")
	}
	if err != nil {
		return nil, err
	}
	return &smbFiles{conn}, nil
}

// smbPath splits "/share/dir/file" in share and rest.
func smbPath(value string) (string, string, error) {
	// A backslash separates folders on SMB, so ".." could hide behind one.
	if strings.Contains(value, `\`) {
		return "", "", fileError("not_found")
	}
	value, err := cleanFilePath(value)
	if err != nil {
		return "", "", err
	}
	share, rest, _ := strings.Cut(value[1:], "/")
	return share, rest, nil
}

func (f *smbFiles) List(ctx context.Context, value string) ([]fileEntry, error) {
	share, folder, err := smbPath(value)
	if err != nil {
		return nil, err
	}
	if share != "" {
		entries, err := f.list(ctx, share, folder)
		if err != nil {
			return nil, smbFault(ctx, err, "connect_failed")
		}
		return finishList(entries), nil
	}
	names, err := f.shares(ctx)
	if err != nil {
		return nil, smbFault(ctx, err, "connect_failed")
	}
	entries := []fileEntry{}
	for _, name := range names {
		// Administrative shares: C$, ADMIN$, IPC$, print$.
		if !strings.HasSuffix(name, "$") {
			entries = append(entries, fileEntry{Name: name, Dir: true})
		}
	}
	return finishList(entries), nil
}

func (f *smbFiles) Stat(ctx context.Context, value string) (fileEntry, error) {
	share, name, err := smbPath(value)
	if err != nil {
		return fileEntry{}, err
	}
	if share == "" {
		return fileEntry{Name: "/", Dir: true}, nil
	}
	entry, err := f.stat(ctx, share, name)
	if err != nil {
		return fileEntry{}, smbFault(ctx, err, "connect_failed")
	}
	if name == "" {
		entry.Name = share
	}
	return tidyEntry(entry), nil
}

func (f *smbFiles) Close() error { return f.close() }

type smbConn struct {
	conn    net.Conn
	session *smb2.Session
	mu      sync.Mutex
	mounted map[string]*smb2.Share
}

func dialSMB(ctx context.Context, t platformTarget, user, password, domain string) (*smbConn, error) {
	conn, err := dialFiles(ctx, t)
	if err != nil {
		return nil, err
	}
	defer closeOnDone(ctx, conn)()
	dialer := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: user, Password: password, Domain: domain}}
	session, err := dialer.DialConn(ctx, conn, t.Host)
	if err != nil {
		_ = conn.Close()
		// The server refuses the account with this status too, and a guest
		// where it insists on signing.
		if errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "account doesn't support signing") {
			err = fileError("auth_failed")
		}
		return nil, smbFault(ctx, err, "protocol_error")
	}
	return &smbConn{conn: conn, session: session, mounted: map[string]*smb2.Share{}}, nil
}

func (c *smbConn) shares(ctx context.Context) ([]string, error) {
	defer closeOnDone(ctx, c.conn)()
	shares, err := c.session.WithContext(ctx).ListShares()
	names := []string{}
	for _, share := range shares {
		if share.Type() == smb2.ShareTypeDiskTree && !share.IsSpecial() {
			names = append(names, share.Name)
		}
	}
	return names, err
}

func (c *smbConn) mount(ctx context.Context, name string) (*smb2.Share, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if share := c.mounted[name]; share != nil {
		return share.WithContext(ctx), nil
	}
	share, err := c.session.WithContext(ctx).Mount(name)
	if err != nil {
		return nil, err
	}
	c.mounted[name] = share
	return share.WithContext(ctx), nil
}

func (c *smbConn) list(ctx context.Context, name, folder string) ([]fileEntry, error) {
	defer closeOnDone(ctx, c.conn)()
	share, err := c.mount(ctx, name)
	if err != nil {
		return nil, err
	}
	dir, err := share.Open(folder)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fileError("not_found")
	}
	entries := []fileEntry{}
	for len(entries) < fileReadLimit {
		batch, err := dir.Readdir(500)
		for _, item := range batch {
			entries = append(entries, smbEntry(item))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (c *smbConn) stat(ctx context.Context, name, file string) (fileEntry, error) {
	defer closeOnDone(ctx, c.conn)()
	share, err := c.mount(ctx, name)
	if err != nil {
		return fileEntry{}, err
	}
	info, err := share.Stat(file)
	if err != nil {
		return fileEntry{}, err
	}
	return smbEntry(info), nil
}

func (c *smbConn) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	defer closeOnDone(ctx, c.conn)()
	_ = c.session.WithContext(ctx).Logoff()
	_ = c.conn.Close()
	return nil
}

func smbEntry(info os.FileInfo) fileEntry {
	return fileEntry{Name: info.Name(), Dir: info.IsDir(), Bytes: info.Size(), Modified: info.ModTime()}
}

// NTSTATUS values, MS-ERREF 2.3.1.
var smbCodes = map[uint32]string{
	0xC0000064: "auth_failed", // NO_SUCH_USER
	0xC000006A: "auth_failed", // WRONG_PASSWORD
	0xC000006D: "auth_failed", // LOGON_FAILURE
	0xC000006E: "auth_failed", // ACCOUNT_RESTRICTION
	0xC000006F: "auth_failed", // INVALID_LOGON_HOURS
	0xC0000070: "auth_failed", // INVALID_WORKSTATION
	0xC0000071: "auth_failed", // PASSWORD_EXPIRED
	0xC0000072: "auth_failed", // ACCOUNT_DISABLED
	0xC000015B: "auth_failed", // LOGON_TYPE_NOT_GRANTED
	0xC0000193: "auth_failed", // ACCOUNT_EXPIRED
	0xC0000224: "auth_failed", // PASSWORD_MUST_CHANGE
	0xC0000234: "auth_failed", // ACCOUNT_LOCKED_OUT

	0xC0000022: "access_denied", // ACCESS_DENIED
	0xC0000043: "access_denied", // SHARING_VIOLATION
	0xC0000061: "access_denied", // PRIVILEGE_NOT_HELD
	0xC00000CA: "access_denied", // NETWORK_ACCESS_DENIED

	0xC000000F: "not_found", // NO_SUCH_FILE
	0xC0000033: "not_found", // OBJECT_NAME_INVALID
	0xC0000034: "not_found", // OBJECT_NAME_NOT_FOUND
	0xC0000039: "not_found", // OBJECT_PATH_INVALID
	0xC000003A: "not_found", // OBJECT_PATH_NOT_FOUND
	0xC000003B: "not_found", // OBJECT_PATH_SYNTAX_BAD
	0xC0000056: "not_found", // DELETE_PENDING
	0xC00000C9: "not_found", // NETWORK_NAME_DELETED
	0xC00000CC: "not_found", // BAD_NETWORK_NAME
	0xC0000103: "not_found", // NOT_A_DIRECTORY

	0xC00000B5: "timeout", // IO_TIMEOUT
}

func smbFault(ctx context.Context, err error, lost string) error {
	var status *smb2.ResponseError
	if errors.As(err, &status) {
		code := smbCodes[status.Code]
		if code == "" {
			code = "protocol_error"
		}
		return fileFault(ctx, fileError(code), code)
	}
	var transport *smb2.TransportError
	if errors.As(err, &transport) {
		// The type does not unwrap.
		return fileFault(ctx, transport.Err, lost)
	}
	return fileFault(ctx, err, "protocol_error")
}
