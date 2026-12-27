package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	frpclient "github.com/fatedier/frp/client"
	frpserver "github.com/fatedier/frp/server"
)

// A shared service is reached through a real relay and the gateway: only that
// proves remote access, and withdrawing the share cuts it, open streams included.
func TestSharedServiceThroughRelay(t *testing.T) {
	hold := make(chan struct{})
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "media\n")
		if r.URL.Path == "/stream" {
			w.(http.Flusher).Flush()
			select {
			case <-hold:
			case <-r.Context().Done():
			}
		}
	}))
	defer media.Close()
	defer close(hold)
	address, _ := url.Parse(media.URL)
	number, _ := strconv.Atoi(address.Port())

	control, remote := freePort(t), freePort(t)
	config, err := frpServerConfig([]byte(fmt.Sprintf(`{"bindAddr":"127.0.0.1","proxyBindAddr":"127.0.0.1","bindPort":%d,"auth":{"method":"token","token":"t"}}`, control)))
	if err != nil {
		t.Fatal(err)
	}
	relay, err := frpserver.NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	relayCtx, stopRelay := context.WithCancel(context.Background())
	go relay.Run(relayCtx)
	defer func() { relay.Close(); stopRelay() }()

	profile, node, targets := platformFixture()
	profile["services"].([]any)[0].(obj)["remotePort"] = remote
	targets[0].Host, targets[0].Port = "127.0.0.1", number
	private := false
	targets[0].Shared = &private
	p := editableService(t, targets[0])
	defer p.gateway.routed(nil)

	common, _, err := frpClientConfig([]byte(fmt.Sprintf(`{"serverAddr":"127.0.0.1","serverPort":%d,"user":"c","loginFailExit":false,"auth":{"method":"token","token":"t"},"proxies":[]}`, control)))
	if err != nil {
		t.Fatal(err)
	}
	client, err := frpclient.NewService(frpclient.ServiceOptions{Common: common})
	if err != nil {
		t.Fatal(err)
	}
	clientCtx, stopClient := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = client.Run(clientCtx) }()
	defer func() { stopClient(); <-stopped }()
	// apply does what applyProfile does once the transport is up.
	apply := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		plan, _, _, err := platformPlan(profile, node, p.gateway.routed(p.state.Targets))
		if err != nil {
			t.Fatal(err)
		}
		_, proxies, err := frpClientConfig(plan.FRP)
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); client.UpdateAllConfigurer(proxies, nil) != nil; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("frpc did not accept the services")
			}
		}
		return len(proxies)
	}
	app := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	outside := "http://127.0.0.1:" + strconv.Itoa(remote)
	read := func() string {
		response, err := app.Get(outside)
		if err != nil {
			return ""
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return strings.TrimSpace(string(body))
	}

	if apply() != 0 || read() != "" {
		t.Fatal("a service that was not shared is reachable")
	}
	if err := p.share("local-key", true); err != nil {
		t.Fatal(err)
	}
	if apply() != 1 {
		t.Fatal("the shared service was not published")
	}
	if target, _ := p.target("local-key"); target.Remote != nil {
		t.Fatal("sharing alone counted as remote access")
	}
	waitFor(t, "remote read", func() bool { return read() == "media" })
	waitFor(t, "evidence of the remote read", func() bool { target, _ := p.target("local-key"); return target.Remote != nil })

	stream, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(remote))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	_, _ = io.WriteString(stream, "GET /stream HTTP/1.1\r\nHost: media\r\n\r\n")
	reader := bufio.NewReader(stream)
	_ = stream.SetReadDeadline(time.Now().Add(5 * time.Second))
	for line := ""; !strings.Contains(line, "media"); {
		if line, err = reader.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.share("local-key", false); err != nil {
		t.Fatal(err)
	}
	if apply() != 0 {
		t.Fatal("the withdrawn service is still published")
	}
	_ = stream.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err = io.Copy(io.Discard, reader); err != nil {
		if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
			t.Fatal("an open stream survived the end of sharing")
		}
	}
	if target, _ := p.target("local-key"); read() != "" || target.Remote != nil {
		t.Fatal("still reachable or still shown as verified")
	}
}
