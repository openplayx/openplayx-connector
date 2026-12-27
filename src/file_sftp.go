package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// sftpHostKeys fixes which of its keys a server shows. The library's own
// order may change with an update and would then look like a changed server.
var sftpHostKeys = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA,
}

type sftpFiles struct {
	conn   *budgetConn
	ssh    *ssh.Client
	client *sftp.Client
}

func openSFTP(ctx context.Context, t platformTarget) (fileSession, error) {
	raw, err := dialFiles(ctx, t)
	if err != nil {
		return nil, err
	}
	conn := &budgetConn{Conn: raw}
	conn.left.Store(fileByteLimit)
	defer closeOnDone(ctx, conn)()
	// The callback runs before any sign-in, so an unconfirmed server never
	// sees the password.
	trusted := false
	config := &ssh.ClientConfig{
		User:              t.Username,
		ClientVersion:     "SSH-2.0-OpenPlayX",
		HostKeyAlgorithms: sftpHostKeys,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fingerprint := ssh.FingerprintSHA256(key)
			if t.HostKey == "" {
				return &hostKeyError{"host_key_unknown", fingerprint}
			}
			if plainFingerprint(t.HostKey) != plainFingerprint(fingerprint) {
				return &hostKeyError{"host_key_changed", fingerprint}
			}
			trusted = true
			return nil
		},
	}
	if config.User == "" {
		config.User = "anonymous"
	}
	if t.Password != "" {
		config.Auth = []ssh.AuthMethod{ssh.Password(t.Password), ssh.KeyboardInteractive(answerPassword(t.Password))}
	}
	link, channels, requests, err := ssh.NewClientConn(conn, t.Host, config)
	if err != nil {
		_ = conn.Close()
		if trusted && signInRefused(err) {
			err = fileError("auth_failed")
		}
		return nil, fileFault(ctx, err, "protocol_error")
	}
	client := ssh.NewClient(link, channels, requests)
	files, err := sftp.NewClient(client)
	if err != nil {
		_ = client.Close()
		return nil, fileFault(ctx, err, "protocol_error")
	}
	return &sftpFiles{conn: conn, ssh: client, client: files}, nil
}

// signInRefused recognizes the library's text and the disconnect servers send
// after too many tries (RFC 4253, reasons 2 and 14); neither has a type.
func signInRefused(err error) bool {
	text := err.Error()
	return strings.Contains(text, "unable to authenticate") || strings.Contains(text, "disconnect, reason 2:") || strings.Contains(text, "disconnect, reason 14:")
}

func plainFingerprint(value string) string {
	return strings.TrimRight(strings.TrimPrefix(strings.TrimSpace(value), "SHA256:"), "=")
}

// answerPassword answers one hidden question once. Other questions (one-time
// codes, a new password) must not receive the password.
func answerPassword(password string) ssh.KeyboardInteractiveChallenge {
	answered := false
	return func(_, _ string, questions []string, echos []bool) ([]string, error) {
		if len(questions) == 0 {
			return nil, nil
		}
		if answered || len(questions) != 1 || echos[0] {
			return nil, errors.New("unexpected question")
		}
		answered = true
		return []string{password}, nil
	}
}

func (f *sftpFiles) List(ctx context.Context, value string) ([]fileEntry, error) {
	folder, err := cleanFilePath(value)
	if err != nil {
		return nil, err
	}
	defer closeOnDone(ctx, f.conn)()
	f.conn.left.Store(fileByteLimit)
	items, err := f.client.ReadDirContext(ctx, folder)
	if err != nil {
		// Servers answer a file only with a general failure.
		if info, failed := f.client.Stat(folder); failed == nil && !info.IsDir() {
			return nil, fileError("not_found")
		}
		return nil, sftpFault(ctx, err)
	}
	if len(items) > fileReadLimit {
		items = items[:fileReadLimit]
	}
	entries := make([]fileEntry, 0, len(items))
	links := 0
	for _, item := range items {
		entry := sftpEntry(item)
		// The list describes a link itself; the page wants what it points to.
		// Each one costs a round trip, hence the limit.
		if item.Mode()&os.ModeSymlink != 0 && links < 200 && fileName(entry.Name) {
			links++
			if info, err := f.client.Stat(path.Join(folder, entry.Name)); err == nil {
				entry = sftpEntry(info)
				entry.Name = item.Name()
			}
		}
		entries = append(entries, entry)
	}
	if ctx.Err() != nil {
		return nil, fileError("timeout")
	}
	return finishList(entries), nil
}

func (f *sftpFiles) Stat(ctx context.Context, value string) (fileEntry, error) {
	name, err := cleanFilePath(value)
	if err != nil {
		return fileEntry{}, err
	}
	defer closeOnDone(ctx, f.conn)()
	f.conn.left.Store(fileByteLimit)
	info, err := f.client.Stat(name)
	if err != nil {
		return fileEntry{}, sftpFault(ctx, err)
	}
	entry := sftpEntry(info)
	entry.Name = path.Base(name)
	return tidyEntry(entry), nil
}

func (f *sftpFiles) Close() error {
	// Closing the connection first keeps a silent server from delaying this.
	_ = f.conn.Close()
	_ = f.client.Close()
	_ = f.ssh.Close()
	return nil
}

func sftpEntry(info os.FileInfo) fileEntry {
	entry := fileEntry{Name: info.Name(), Dir: info.IsDir(), Bytes: info.Size(), Modified: info.ModTime()}
	if entry.Modified.Unix() == 0 {
		entry.Modified = time.Time{}
	}
	return entry
}

func sftpFault(ctx context.Context, err error) error {
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return fileFault(ctx, err, "connect_failed")
	}
	return fileFault(ctx, err, "protocol_error")
}

// budgetConn stops a server that sends without end: the library reads a whole
// folder before it returns.
type budgetConn struct {
	net.Conn
	left atomic.Int64
}

func (c *budgetConn) Read(data []byte) (int, error) {
	if c.left.Load() <= 0 {
		_ = c.Conn.Close()
		return 0, fileError("protocol_error")
	}
	n, err := c.Conn.Read(data)
	c.left.Add(int64(-n))
	return n, err
}
