package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type sftpServer struct {
	port        int
	fingerprint string
	// Sign-in attempts that carried a password.
	passwords atomic.Int32
	handlers  sftp.Handlers
}

func startSFTP(t *testing.T, user, password string, interactive bool) *sftpServer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	server := &sftpServer{fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), handlers: sftp.InMemHandler()}
	config := &ssh.ServerConfig{}
	check := func(meta ssh.ConnMetadata, given string) (*ssh.Permissions, error) {
		server.passwords.Add(1)
		if meta.User() != user || given != password {
			return nil, errors.New("refused for " + given)
		}
		return nil, nil
	}
	if interactive {
		config.KeyboardInteractiveCallback = func(meta ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			answers, err := ask("", "", []string{"Password: "}, []bool{false})
			if err != nil || len(answers) != 1 {
				return nil, errors.New("no answer")
			}
			return check(meta, answers[0])
		}
	} else {
		config.PasswordCallback = func(meta ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) { return check(meta, string(given)) }
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	server.port = listener.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go server.serve(conn, config)
		}
	}()
	return server
}

func (s *sftpServer) serve(conn net.Conn, config *ssh.ServerConfig) {
	defer conn.Close()
	_, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	for offered := range channels {
		channel, requests, err := offered.Accept()
		if err != nil {
			return
		}
		go func() {
			for request := range requests {
				_ = request.Reply(request.Type == "subsystem", nil)
			}
		}()
		go func() {
			defer channel.Close()
			_ = sftp.NewRequestServer(channel, s.handlers).Serve()
		}()
	}
}

func (s *sftpServer) target(user, password string) platformTarget {
	return platformTarget{Type: "sftp", Host: "127.0.0.1", Port: s.port, Username: user, Password: password, HostKey: s.fingerprint}
}

func TestSFTPFiles(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		server := startSFTP(t, "media", "secret", interactive)
		opened, err := openFiles(fileContext(t), server.target("media", "secret"))
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		client := opened.(*sftpFiles).client
		for _, folder := range []string{"/films", "/films/sub"} {
			if err := client.Mkdir(folder); err != nil {
				t.Fatal(err)
			}
		}
		file, err := client.Create("/films/E10 #1.mkv")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, "0123456789"); err != nil {
			t.Fatal(err)
		}
		file.Close()
		if file, err = client.Create("/films/e2.mkv"); err != nil {
			t.Fatal(err)
		}
		file.Close()
		if err := client.Symlink("/films/sub", "/films/link"); err != nil {
			t.Fatal(err)
		}
		entries, err := opened.List(fileContext(t), "/films/../../films/")
		if err != nil || strings.Join(fileNames(entries), "|") != "link/|sub/|e2.mkv|E10 #1.mkv" || entries[3].Bytes != 10 {
			t.Fatal(entries, err)
		}
		entry, err := opened.Stat(fileContext(t), "/films/E10 #1.mkv")
		if err != nil || entry.Bytes != 10 || entry.Dir || entry.Name != "E10 #1.mkv" {
			t.Fatal(entry, err)
		}
		if root, err := opened.Stat(fileContext(t), "/"); err != nil || !root.Dir {
			t.Fatal(root, err)
		}
		_, err = opened.Stat(fileContext(t), "/films/none.mkv")
		wantCode(t, err, "not_found")
		_, err = opened.List(fileContext(t), "/none")
		wantCode(t, err, "not_found")
		_, err = opened.List(fileContext(t), "/films/e2.mkv")
		wantCode(t, err, "not_found")
	}
}

func TestSFTPSignIn(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		server := startSFTP(t, "media", "secret", interactive)
		_, err := openFiles(fileContext(t), server.target("media", "wrong"))
		wantCode(t, err, "auth_failed")
		_, err = openFiles(fileContext(t), server.target("", ""))
		wantCode(t, err, "auth_failed")

		before := server.passwords.Load()
		var key *hostKeyError
		target := server.target("media", "secret")
		target.HostKey = ""
		if _, err = openFiles(fileContext(t), target); !errors.As(err, &key) || key.Code != "host_key_unknown" || key.Fingerprint != server.fingerprint {
			t.Fatal(err)
		}
		target.HostKey = "SHA256:AAAA"
		if _, err = openFiles(fileContext(t), target); !errors.As(err, &key) || key.Code != "host_key_changed" || key.Fingerprint != server.fingerprint {
			t.Fatal(err)
		}
		if server.passwords.Load() != before {
			t.Fatal("the password was sent to a server that is not confirmed")
		}
	}
}

func TestSFTPInteractiveAnswersOnce(t *testing.T) {
	answer := answerPassword("secret")
	if _, err := answer("", "", []string{"Name:"}, []bool{true}); err == nil {
		t.Fatal("answered a visible question")
	}
	if _, err := answer("", "", []string{"New:", "Again:"}, []bool{false, false}); err == nil {
		t.Fatal("answered two questions")
	}
	if got, err := answer("", "", []string{"Password:"}, []bool{false}); err != nil || got[0] != "secret" {
		t.Fatal(got, err)
	}
	if _, err := answer("", "", []string{"Code:"}, []bool{false}); err == nil {
		t.Fatal("answered twice")
	}
}

type slowLister struct{ release chan struct{} }

func (l slowLister) Filelist(*sftp.Request) (sftp.ListerAt, error) {
	<-l.release
	return nil, io.EOF
}

func TestSFTPListDeadline(t *testing.T) {
	server := startSFTP(t, "u", "p", false)
	release := make(chan struct{})
	defer close(release)
	server.handlers.FileList = slowLister{release}
	files, err := openFiles(fileContext(t), server.target("u", "p"))
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	ctx, cancel := contextAfter(t, 100*time.Millisecond)
	defer cancel()
	_, err = files.List(ctx, "/")
	wantCode(t, err, "timeout")
	_, err = files.Stat(fileContext(t), "/")
	wantCode(t, err, "connect_failed")
}

func TestBudgetConn(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	go func() {
		for {
			if _, err := far.Write(make([]byte, 100)); err != nil {
				return
			}
		}
	}()
	conn := &budgetConn{Conn: near}
	conn.left.Store(250)
	n, err := io.Copy(io.Discard, conn)
	wantCode(t, err, "protocol_error")
	if n != 300 {
		t.Fatal(n)
	}
}
