package main

// Which product answered. Only public pages are read: no credentials, no
// cookies, and never a page that can contain an API key (Prowlarr's
// /initialize.json returns one when its login is turned off).
import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// quickPorts are the default ports of the services the catalog offers.
var quickPorts = func() []int {
	ports := []int{9117, 9696, 8096, 8920, 32400, 445, 139, 22, 5005, 5006, 80, 443, 8080, 8443}
	for p := 18780; p <= 18820; p++ { // OpenPlayX MCP servers
		ports = append(ports, p)
	}
	return ports
}()

// webPorts are the quick ports that usually serve HTTP or HTTPS.
var webPorts = func() map[int]bool {
	ports := map[int]bool{}
	for _, p := range quickPorts {
		ports[p] = !containsInt([]int{22, 139, 445}, p)
	}
	return ports
}()

var (
	prowlarrPage = regexp.MustCompile(`(?i)<meta name="description" content="Prowlarr"|<title>\s*(Login - )?Prowlarr\s*</title>`)
	basicRealm   = regexp.MustCompile(`(?i)realm="([^"]*)"`)
)

func authRealm(resp *http.Response) string {
	if match := basicRealm.FindStringSubmatch(resp.Header.Get("WWW-Authenticate")); match != nil {
		return cleanLine(match[1])
	}
	return ""
}

// identifyIndexer recognises Jackett and Prowlarr from the root page and the
// redirects it makes on the same server. basePath is set when the software
// runs below a path prefix.
func identifyIndexer(ctx context.Context, base string, page *http.Response, body []byte) (software, basePath string) {
	origin, err := url.Parse(base)
	if err != nil {
		return "", ""
	}
	path := "/"
	for hop := 0; page != nil; hop++ {
		if page.StatusCode == http.StatusOK && prowlarrPage.Match(body) || page.StatusCode == http.StatusUnauthorized && authRealm(page) == "Prowlarr" {
			return "prowlarr", strings.TrimRight(strings.TrimSuffix(path, "/login"), "/")
		}
		if page.StatusCode < 300 || page.StatusCode > 399 || hop == 3 {
			return "", ""
		}
		next, err := origin.Parse(path)
		if err == nil {
			next, err = next.Parse(page.Header.Get("Location"))
		}
		if err != nil || next.Scheme != origin.Scheme || next.Host != origin.Host {
			return "", ""
		}
		path = next.Path
		if prefix, _, ok := strings.Cut(path, "/UI/"); ok {
			// Jackett's own Torznab path refuses a request without a key.
			resp, raw := scanRequest(ctx, "GET", base+prefix+"/api/v2.0/indexers/all/results/torznab/api?t=caps")
			if resp != nil && strings.Contains(string(raw), "<error code=") {
				return "jackett", prefix
			}
			return "", ""
		}
		page, body = scanRequest(ctx, "GET", next.String())
	}
	return "", ""
}

// mcpSoftware names an MCP server from its own name, or, for yt-dlp whose
// challenge has no name, from its public readiness report.
func mcpSoftware(ctx context.Context, base, name string) string {
	switch name = strings.ToLower(name); {
	case strings.Contains(name, "qbittorrent"), name == "openplayx-bittorrent", name == "bittorrent-server":
		return "qbittorrent"
	case strings.Contains(name, "yt-dlp"):
		return "yt-dlp"
	case name == "":
		var ready struct {
			Checks map[string]any `json:"checks"`
		}
		if resp, raw := scanRequest(ctx, "GET", base+"/readyz"); resp != nil && json.Unmarshal(raw, &ready) == nil {
			if _, ok := ready.Checks["yt_dlp"]; ok {
				return "yt-dlp"
			}
		}
	}
	return "custom-mcp"
}

// resultSoftware is the catalog id of a result, or "" for an unknown service.
func resultSoftware(r scanResult) string {
	if r.Software != "" {
		return r.Software
	}
	switch r.Type {
	case "jellyfin", "emby", "plex", "smb", "webdav", "sftp":
		return r.Type
	case "mcp":
		return "custom-mcp"
	}
	return ""
}
