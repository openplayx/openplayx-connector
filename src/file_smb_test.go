package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/cloudsoda/go-smb2"
)

type fakeShares struct {
	asked []string
	err   error
}

func (f *fakeShares) shares(context.Context) ([]string, error) {
	return []string{"movie", "C$", "print$", "Anime"}, f.err
}
func (f *fakeShares) list(_ context.Context, share, folder string) ([]fileEntry, error) {
	f.asked = append(f.asked, share+":"+folder)
	return []fileEntry{{Name: "."}, {Name: ".."}, {Name: "a.mkv", Bytes: 7}, {Name: "sub", Dir: true}}, f.err
}
func (f *fakeShares) stat(_ context.Context, share, name string) (fileEntry, error) {
	f.asked = append(f.asked, share+":"+name)
	return fileEntry{Name: "a.mkv", Bytes: 7}, f.err
}
func (f *fakeShares) close() error { return nil }

func TestSMBPaths(t *testing.T) {
	fake := &fakeShares{}
	files := &smbFiles{fake}
	entries, err := files.List(t.Context(), "/")
	if err != nil || strings.Join(fileNames(entries), " ") != "Anime/ movie/" {
		t.Fatal(entries, err)
	}
	if entries, err = files.List(t.Context(), "/movie"); err != nil || strings.Join(fileNames(entries), " ") != "sub/ a.mkv" {
		t.Fatal(entries, err)
	}
	_, _ = files.List(t.Context(), "/movie/a/../b/")
	_, _ = files.List(t.Context(), "/movie/../../other/x")
	if entry, err := files.Stat(t.Context(), "/movie/a.mkv"); err != nil || entry.Bytes != 7 {
		t.Fatal(entry, err)
	}
	if got := strings.Join(fake.asked, " "); got != "movie: movie:b other:x movie:a.mkv" {
		t.Fatal(got)
	}
	if root, err := files.Stat(t.Context(), "/"); err != nil || !root.Dir {
		t.Fatal(root, err)
	}
	if share, err := files.Stat(t.Context(), "/movie"); err != nil || share.Name != "movie" {
		t.Fatal(share, err)
	}
	_, err = files.Stat(t.Context(), `/movie/..\..\x`)
	wantCode(t, err, "not_found")
}

func TestSMBErrors(t *testing.T) {
	path := func(err error) error { return &os.PathError{Op: "open", Path: "private", Err: err} }
	for _, test := range []struct {
		err  error
		want string
	}{
		{&smb2.ResponseError{Code: 0xC000006D}, "auth_failed"},
		{&smb2.ResponseError{Code: 0xC0000072}, "auth_failed"},
		{path(os.ErrPermission), "access_denied"},
		{path(os.ErrNotExist), "not_found"},
		{&smb2.ResponseError{Code: 0xC00000CC}, "not_found"},
		{path(&smb2.ResponseError{Code: 0xC0000103}), "not_found"},
		{&smb2.ResponseError{Code: 0xC0000001}, "protocol_error"},
		{&smb2.InvalidResponseError{Message: "server text"}, "protocol_error"},
		{path(&smb2.TransportError{Err: io.EOF}), "connect_failed"},
		{&smb2.TransportError{Err: os.ErrDeadlineExceeded}, "timeout"},
	} {
		files := &smbFiles{&fakeShares{err: test.err}}
		_, err := files.Stat(t.Context(), "/movie/x")
		wantCode(t, err, test.want)
		_, err = files.List(t.Context(), "/")
		wantCode(t, err, test.want)
		_, err = files.List(t.Context(), "/movie")
		wantCode(t, err, test.want)
	}
}

// Read-only look at a real server: OPENPLAYX_SMB_TEST=host, no account.
func TestSMBRealGuest(t *testing.T) {
	host := os.Getenv("OPENPLAYX_SMB_TEST")
	if host == "" {
		t.Skip("no server given")
	}
	files, err := openFiles(fileContext(t), platformTarget{Type: "smb", Host: host, Port: 445})
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	entries, err := files.List(fileContext(t), "/")
	t.Log(fileNames(entries), err)
	for _, entry := range entries {
		inside, err := files.List(fileContext(t), "/"+entry.Name)
		t.Log(entry.Name, len(inside), err)
	}
}
