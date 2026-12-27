package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/webdav"
)

func contextAfter(t *testing.T, delay time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(t.Context(), delay)
}

func davPort(t *testing.T, server *httptest.Server) int {
	t.Helper()
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func davTarget(t *testing.T, server *httptest.Server, base, user, password string) platformTarget {
	return platformTarget{Type: "webdav", Host: "127.0.0.1", Port: davPort(t, server), Username: user, Password: password,
		SourceDescriptor: obj{"application": map[string]any{"scheme": "http", "basePath": base}}}
}

func davHandler(t *testing.T, prefix, user, password string) http.Handler {
	t.Helper()
	files := webdav.NewMemFS()
	for _, folder := range []string{"/media", "/media/Säson 1 #2"} {
		if err := files.Mkdir(t.Context(), folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{"/media/100% a&b?.mkv": "12345", "/media/2.txt": "", "/outside.txt": "x"} {
		file, err := files.OpenFile(t.Context(), name, 0x202, 0o644)
		if err != nil {
			t.Fatal(name, err)
		}
		_, _ = io.WriteString(file, text)
		file.Close()
	}
	dav := &webdav.Handler{Prefix: prefix, FileSystem: files, LockSystem: webdav.NewMemLS()}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" && r.Method != "HEAD" {
			t.Errorf("unexpected %s", r.Method)
		}
		if name, given, _ := r.BasicAuth(); user != "" && (name != user || given != password) {
			w.Header().Set("WWW-Authenticate", `Basic realm="files, and more"`)
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		dav.ServeHTTP(w, r)
	})
}

func TestWebDAVFiles(t *testing.T) {
	server := httptest.NewServer(davHandler(t, "/dav root", "media", "secret"))
	defer server.Close()
	files, err := openFiles(fileContext(t), davTarget(t, server, "/dav%20root/", "media", "secret"))
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	entries, err := files.List(fileContext(t), "/media")
	if err != nil || strings.Join(fileNames(entries), "|") != "Säson 1 #2/|2.txt|100% a&b?.mkv" || entries[2].Bytes != 5 || entries[2].Modified.IsZero() {
		t.Fatal(entries, err)
	}
	if entries, err = files.List(fileContext(t), "/media/Säson 1 #2"); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	if entries, err = files.List(fileContext(t), "/../.."); err != nil || strings.Join(fileNames(entries), "|") != "media/|outside.txt" {
		t.Fatal(entries, err)
	}
	entry, err := files.Stat(fileContext(t), "/media/100% a&b?.mkv")
	if err != nil || entry.Bytes != 5 || entry.Name != "100% a&b?.mkv" {
		t.Fatal(entry, err)
	}
	if entry, err = files.Stat(fileContext(t), "/media"); err != nil || !entry.Dir {
		t.Fatal(entry, err)
	}
	_, err = files.Stat(fileContext(t), "/media/none")
	wantCode(t, err, "not_found")
	_, err = files.List(fileContext(t), "/media/2.txt")
	wantCode(t, err, "not_found")
	_, err = openFiles(fileContext(t), davTarget(t, server, "/dav%20root", "media", "wrong"))
	wantCode(t, err, "auth_failed")
	_, err = openFiles(fileContext(t), davTarget(t, server, "/dav%20root", "", ""))
	wantCode(t, err, "auth_failed")
}

// Example of RFC 7616 section 3.9.1.
func TestDigestAnswer(t *testing.T) {
	header := `Digest realm="http-auth@example.org", qop="auth, auth-int", algorithm=%s, nonce="7ypf/xlj9XXwfDPEoM4URrv/xwf94BcCAzFZH4GiTo0v", opaque="FQhe/qaU925kfnzjCev0ciny7QMkPqMAFRtzCUYo5tdS"`
	for algorithm, want := range map[string]string{
		"MD5":     "8ca523f5e9506fed4657c9700eebdbec",
		"SHA-256": "753927fa0e85d155564e2e272a28d1802ca10daf4496794697cf8db5856cb6c1",
	} {
		basic, challenge := parseChallenges([]string{`Basic realm="a, b", ` + fmt.Sprintf(header, algorithm)})
		if !basic || challenge.realm != "http-auth@example.org" || !challenge.qop {
			t.Fatal(basic, challenge)
		}
		answer := challenge.answer("Mufasa", "Circle of Life", "GET", "/dir/index.html", "f2/wE4q74E6zIJEtWaHKaf5wv/H5QzzpXusqGemxURZJ", 1)
		if !strings.Contains(answer, `response="`+want+`"`) {
			t.Fatal(answer)
		}
	}
	// The stronger of two, in either order.
	first, second := fmt.Sprintf(header, "MD5"), fmt.Sprintf(header, "SHA-256")
	for _, headers := range [][]string{{first, second}, {second, first}, {"Negotiate", first + ", " + second}} {
		if _, challenge := parseChallenges(headers); challenge.algorithm != "SHA-256" {
			t.Fatal(challenge)
		}
	}
}

func TestWebDAVDigest(t *testing.T) {
	inner := davHandler(t, "", "", "")
	var nonce atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent := r.Header.Get("Authorization")
		if strings.HasPrefix(sent, "Basic") {
			t.Error("sent the password in the clear")
		}
		current := fmt.Sprintf("n%d", nonce.Load())
		challenge := digestChallenge{realm: "r", nonce: current, qop: true}
		_, given, _ := strings.Cut(sent, `cnonce="`)
		client, _, _ := strings.Cut(given, `"`)
		_, given, _ = strings.Cut(sent, "nc=")
		number, _, _ := strings.Cut(given, ",")
		count, _ := strconv.ParseInt(number, 16, 32)
		if sent == "" || sent != challenge.answer("u", "p", r.Method, r.URL.RequestURI(), client, int(count)) {
			w.Header().Add("WWW-Authenticate", `Digest realm="r", qop="auth", nonce="`+current+`"`)
			w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	defer server.Close()
	files, err := openFiles(fileContext(t), davTarget(t, server, "", "u", "p"))
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	nonce.Add(1)
	if entries, err := files.List(fileContext(t), "/media"); err != nil || len(entries) != 3 {
		t.Fatal(entries, err)
	}
	_, err = openFiles(fileContext(t), davTarget(t, server, "", "u", "wrong"))
	wantCode(t, err, "auth_failed")
}

func TestWebDAVRedirects(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer other.Close()
	inner := davHandler(t, "/new", "u", "p")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/new/media":
			// As a server behind a proxy does: its own idea of the address.
			http.Redirect(w, r, "http://internal.invalid/new/media/", http.StatusMovedPermanently)
		case strings.HasPrefix(r.URL.Path, "/old"):
			http.Redirect(w, r, "/new"+strings.TrimPrefix(r.URL.Path, "/old"), http.StatusTemporaryRedirect)
		case strings.HasPrefix(r.URL.Path, "/away"):
			http.Redirect(w, r, other.URL+"/dav/", http.StatusTemporaryRedirect)
		case strings.HasPrefix(r.URL.Path, "/loop"):
			http.Redirect(w, r, "/loop", http.StatusFound)
		default:
			inner.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	for _, base := range []string{"/new", "/old"} {
		files, err := openFiles(fileContext(t), davTarget(t, server, base, "u", "p"))
		if err != nil {
			t.Fatal(base, err)
		}
		if entries, err := files.List(fileContext(t), "/media"); err != nil || len(entries) != 3 {
			t.Fatal(base, entries, err)
		}
		if entry, err := files.Stat(fileContext(t), "/media"); err != nil || !entry.Dir {
			t.Fatal(base, entry, err)
		}
		files.Close()
	}
	for _, base := range []string{"/away", "/loop"} {
		_, err := openFiles(fileContext(t), davTarget(t, server, base, "u", "p"))
		wantCode(t, err, "protocol_error")
	}
	if leaked.Load() != 0 {
		t.Fatal("followed a redirect to another server")
	}
}

func TestWebDAVHrefs(t *testing.T) {
	reply := func(items ...string) string {
		text := `<?xml version="1.0"?><multistatus xmlns="DAV:" xmlns:o="x"><o:note>n</o:note>`
		for _, item := range items {
			kind, length := "", "<getcontentlength>3</getcontentlength>"
			if strings.HasSuffix(item, "/") {
				kind, length = "<collection/>", ""
			}
			text += "<response><href> " + item + " </href><propstat><prop><resourcetype>" + kind + "</resourcetype>" + length +
				"</prop><status>HTTP/1.1 200 OK</status></propstat><propstat><prop><getcontentlength>9</getcontentlength></prop><status>HTTP/1.1 404 Not Found</status></propstat></response>"
		}
		return text + "</multistatus>"
	}
	for name, items := range map[string][]string{
		"paths":           {"/dav/a%20b/", "/dav/a%20b/x%2Cy.mkv", "/dav/a%20b/s/"},
		"addresses":       {"http://other:81/dav/a%20b/", "http://other:81/dav/a%20b/x,y.mkv", "http://other:81/dav/a%20b/s/"},
		"not encoded":     {"/dav/a b/", "/dav/a b/x,y.mkv", "/dav/a b/s/"},
		"other base":      {"/internal/a%20b/", "/internal/a%20b/x,y.mkv", "/internal/a%20b/s/"},
		"bare names":      {"x,y.mkv", "s/"},
		"without folder":  {"/dav/a%20b/x,y.mkv", "/dav/a%20b/s/"},
		"foreign entries": {"/dav/a%20b/", "/dav/a%20b/x,y.mkv", "/dav/a%20b/s/", "/etc/passwd", "/dav/a%20b/s/deep", "/dav/a%20b/..%2Fup"},
	} {
		found, err := parseMultistatus(strings.NewReader(reply(items...)))
		if err != nil {
			t.Fatal(name, err)
		}
		found.address = &url.URL{Path: "/dav/a b/"}
		entries, err := found.children()
		if entries = finishList(entries); err != nil || strings.Join(fileNames(entries), "|") != "s/|x,y.mkv" || entries[1].Bytes != 3 {
			t.Fatal(name, entries, err)
		}
	}
	for _, text := range []string{"", "<html></html>", "<multistatus/>", `<multistatus xmlns="DAV:"><response>`} {
		_, err := parseMultistatus(strings.NewReader(text))
		wantCode(t, err, "protocol_error")
	}
}

func TestWebDAVErrors(t *testing.T) {
	status := http.StatusOK
	body := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" {
			w.Header().Set("Content-Length", "123")
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	for code, want := range map[int]string{200: "protocol_error", 207: "protocol_error", 401: "auth_failed", 403: "access_denied", 404: "not_found", 405: "protocol_error", 500: "protocol_error"} {
		status = code
		_, err := openFiles(fileContext(t), davTarget(t, server, "", "", ""))
		wantCode(t, err, want)
	}
	// A size the server leaves out of the properties comes from HEAD.
	status, body = 207, `<multistatus xmlns="DAV:"><response><href>/f</href><propstat><prop><resourcetype/></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`
	files, err := openFiles(fileContext(t), davTarget(t, server, "", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := files.Stat(fileContext(t), "/f"); err != nil || entry.Bytes != 123 {
		t.Fatal(entry, err)
	}
	body = `<multistatus xmlns="DAV:"><response><href>/f</href><status>HTTP/1.1 404 Not Found</status></response></multistatus>`
	_, err = files.Stat(fileContext(t), "/f")
	wantCode(t, err, "not_found")

	secure := httptest.NewTLSServer(davHandler(t, "", "", ""))
	defer secure.Close()
	target := davTarget(t, secure, "", "", "")
	target.SourceDescriptor = obj{"application": map[string]any{"scheme": "https", "tlsServerName": "example.com"}}
	_, err = openFiles(fileContext(t), target)
	wantCode(t, err, "tls_failed")
	target.Port = davPort(t, server)
	_, err = openFiles(fileContext(t), target)
	wantCode(t, err, "tls_failed")
}
