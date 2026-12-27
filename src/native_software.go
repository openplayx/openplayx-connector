package main

// What is different about each installable service: its programs, settings,
// first-run setup, and how the Connector reaches it afterwards.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

type nativeSoftware struct {
	id, name string
	// folder is where the service keeps its files below the media folder; "."
	// is that folder itself, and "" means that it needs none.
	folder string
	// page is true for a service with its own web page.
	page bool
	// ports in the order they are chosen, with the preferred number.
	ports []nativePort
	// libraries a Linux system must have; ffmpeg: a program musl systems must
	// bring, because the packaged one needs glibc.
	libraries []string
	ffmpeg    bool
	// supported is nil if the packages alone decide.
	supported func() bool
	// configure writes the settings before every start.
	configure func(r nativeRun) error
	processes func(r nativeRun) []nativeProcess
	// setup completes the first run through the service's own API. It must be
	// safe to repeat.
	setup  func(ctx context.Context, r nativeRun) error
	target func(s nativeService) platformTarget
}

type nativePort struct {
	name      string
	preferred int
}

// nativeRun is one installed version of a service with its folders.
type nativeRun struct {
	nativeService
	app, data, logs string
	packages        map[string]string // package name → program
}

func (r nativeRun) bind() string {
	if r.LAN {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

const (
	nativeUser    = "openplayx"     // administrator of the installed services
	nativeAppUser = "openplayx-app" // what Jellyfin offers to the Space
)

var nativeOrder = []string{"jellyfin", "qbittorrent", "prowlarr", "yt-dlp"}

// The bundle offered as one step.
var nativeBundle = []string{"jellyfin", "qbittorrent", "prowlarr"}

var nativeSoftwareByID map[string]nativeSoftware

func init() {
	nativeSoftwareByID = map[string]nativeSoftware{
		"jellyfin":    jellyfinSoftware,
		"qbittorrent": qbittorrentSoftware,
		"prowlarr":    prowlarrSoftware,
		"yt-dlp":      ytdlpSoftware,
	}
}

// The .NET programs run without ICU, which small systems do not have.
var dotnetEnvironment = []string{"DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1", "DOTNET_SYSTEM_GLOBALIZATION_PREDEFINED_CULTURES_ONLY=false", "DOTNET_CLI_TELEMETRY_OPTOUT=1"}

func xmlText(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

// setXML replaces simple elements of a settings file and keeps the others.
// Missing ones are added before the closing tag of root.
func setXML(document, root string, values [][2]string) string {
	for _, value := range values {
		element := "<" + value[0] + ">" + value[1] + "</" + value[0] + ">"
		pattern := regexp.MustCompile(`(?s)<` + value[0] + `\s*/>|<` + value[0] + `>.*?</` + value[0] + `>`)
		if pattern.MatchString(document) {
			document = pattern.ReplaceAllLiteralString(document, element)
		} else {
			document = strings.Replace(document, "</"+root+">", "  "+element+"\n</"+root+">", 1)
		}
	}
	return document
}

func updateXML(path, empty, root string, values [][2]string) error {
	document := empty
	if raw, err := os.ReadFile(path); err == nil && strings.Contains(string(raw), "</"+root+">") {
		document = string(raw)
	}
	return atomicBytes(path, []byte(setXML(document, root, values)))
}

func call(ctx context.Context, method, address string, header http.Header, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return nil, err
	}
	for name, values := range header {
		request.Header[name] = values
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := loopbackClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err == nil && (response.StatusCode < 200 || response.StatusCode > 299) {
		err = fmt.Errorf("%s %s answered %d", method, request.URL.Path, response.StatusCode)
	}
	if err != nil {
		return nil, err
	}
	return raw, nil
}

/* ---- Jellyfin ---- */

var jellyfinSoftware = nativeSoftware{
	id: "jellyfin", name: "Jellyfin", folder: ".", page: true, ports: []nativePort{{"web", 8096}},
	libraries: []string{"libstdc++.so.6", "libfontconfig.so.1"}, ffmpeg: true,
	configure: func(r nativeRun) error {
		address := ""
		if !r.LAN {
			address = "<string>127.0.0.1</string>"
		}
		port := fmt.Sprint(r.Ports["web"])
		return updateXML(filepath.Join(r.data, "config", "network.xml"),
			"<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<NetworkConfiguration xmlns:xsi=\"http://www.w3.org/2001/XMLSchema-instance\" xmlns:xsd=\"http://www.w3.org/2001/XMLSchema\">\n</NetworkConfiguration>\n",
			"NetworkConfiguration", [][2]string{{"InternalHttpPort", port}, {"PublicHttpPort", port}, {"EnableHttps", "false"}, {"AutoDiscovery", "false"}, {"EnableUPnP", "false"}, {"LocalNetworkAddresses", address}})
	},
	processes: func(r nativeRun) []nativeProcess {
		args := []string{"--datadir", filepath.Join(r.data, "server"), "--configdir", filepath.Join(r.data, "config"), "--cachedir", filepath.Join(filepath.Dir(r.data), "cache"), "--logdir", filepath.Join(r.logs, "jellyfin")}
		if ffmpeg := r.packages["ffmpeg"]; ffmpeg != "" {
			args = append(args, "--ffmpeg", ffmpeg)
		}
		return []nativeProcess{{name: "jellyfin", path: r.packages["jellyfin"], args: args, env: dotnetEnvironment,
			// While it starts, a temporary server already answers other addresses.
			ready: answers(r.Ports["web"], "/Users/Public", 200)}}
	},
	setup: setupJellyfin,
	target: func(s nativeService) platformTarget {
		// Apps get an account that can only play; the administrator stays here.
		return platformTarget{Type: "jellyfin", Port: s.Ports["web"], Username: nativeAppUser, Password: s.Token}
	},
}

func setupJellyfin(ctx context.Context, r nativeRun) error {
	base := loopbackURL(r.Ports["web"], "")
	client := `MediaBrowser Client="OpenPlayX Connector", Device="Connector", DeviceId="openplayx-connector-setup", Version="1"`
	header := http.Header{"Authorization": {client}}
	raw, err := call(ctx, "GET", base+"/System/Info/Public", header, nil)
	if err != nil {
		return err
	}
	var info struct{ StartupWizardCompleted bool }
	if json.Unmarshal(raw, &info) != nil {
		return errors.New("setup_failed")
	}
	language, country, library := "en", "US", "Media"
	if strings.HasPrefix(r.Locale, "zh") {
		language, country, library = "zh", "CN", "\u5a92\u4f53" // the word for media
	}
	if !info.StartupWizardCompleted {
		// Reading the first user creates it.
		if _, err = call(ctx, "GET", base+"/Startup/User", header, nil); err != nil {
			return err
		}
		for _, step := range []struct {
			path string
			body obj
		}{
			{"/Startup/Configuration", obj{"ServerName": "OpenPlayX", "UICulture": r.Locale, "MetadataCountryCode": country, "PreferredMetadataLanguage": language}},
			{"/Startup/User", obj{"Name": r.Username, "Password": r.Password}},
			{"/Startup/RemoteAccess", obj{"EnableRemoteAccess": true, "EnableAutomaticPortMapping": false}},
			{"/Startup/Complete", nil},
		} {
			var body any
			if step.body != nil {
				body = step.body
			}
			if _, err = call(ctx, "POST", base+step.path, header, body); err != nil {
				return err
			}
		}
	}
	raw, err = call(ctx, "POST", base+"/Users/AuthenticateByName", header, obj{"Username": r.Username, "Pw": r.Password})
	if err != nil {
		return err
	}
	var session struct{ AccessToken string }
	if json.Unmarshal(raw, &session) != nil || session.AccessToken == "" || strings.ContainsAny(session.AccessToken, "\"\r\n") {
		return errors.New("setup_failed")
	}
	header = http.Header{"Authorization": {client + `, Token="` + session.AccessToken + `"`}}
	defer func() { _, _ = call(ctx, "POST", base+"/Sessions/Logout", header, nil) }()
	raw, err = call(ctx, "GET", base+"/Users", header, nil)
	if err != nil {
		return err
	}
	var users []struct{ Name string }
	if json.Unmarshal(raw, &users) != nil {
		return errors.New("setup_failed")
	}
	if !slices.ContainsFunc(users, func(user struct{ Name string }) bool { return user.Name == nativeAppUser }) {
		if _, err = call(ctx, "POST", base+"/Users/New", header, obj{"Name": nativeAppUser, "Password": r.Token}); err != nil {
			return err
		}
	}
	raw, err = call(ctx, "GET", base+"/Library/VirtualFolders", header, nil)
	if err != nil {
		return err
	}
	var folders []struct {
		Name      string
		Locations []string
	}
	if json.Unmarshal(raw, &folders) != nil {
		return errors.New("setup_failed")
	}
	names := map[string]bool{}
	for _, folder := range folders {
		names[folder.Name] = true
		for _, location := range folder.Locations {
			if filepath.Clean(location) == filepath.Clean(r.Folder) {
				return nil
			}
		}
	}
	for name, i := library, 2; ; i++ {
		if !names[name] {
			library = name
			break
		}
		name = fmt.Sprint(library, " ", i)
	}
	_, err = call(ctx, "POST", base+"/Library/VirtualFolders?refreshLibrary=true&name="+url.QueryEscape(library), header,
		obj{"LibraryOptions": obj{"EnableRealtimeMonitor": true, "EnableInternetProviders": true, "PathInfos": []any{obj{"Path": r.Folder}}}})
	return err
}

/* ---- Prowlarr ---- */

var prowlarrSoftware = nativeSoftware{
	id: "prowlarr", name: "Prowlarr", page: true, ports: []nativePort{{"web", 9696}}, libraries: []string{"libstdc++.so.6"},
	configure: func(r nativeRun) error {
		bind := "127.0.0.1"
		if r.LAN {
			bind = "*"
		}
		return updateXML(filepath.Join(r.data, "config.xml"), "<Config>\n</Config>\n", "Config", [][2]string{{"BindAddress", bind}, {"Port", fmt.Sprint(r.Ports["web"])}, {"EnableSsl", "False"},
			{"LaunchBrowser", "False"}, {"ApiKey", xmlText(r.Token)}, {"AuthenticationMethod", "Forms"}, {"AuthenticationRequired", "Enabled"}, {"UpdateAutomatically", "False"}, {"AnalyticsEnabled", "False"}})
	},
	processes: func(r nativeRun) []nativeProcess {
		return []nativeProcess{{name: "prowlarr", path: r.packages["prowlarr"], args: []string{"-nobrowser", "-data=" + r.data}, env: dotnetEnvironment, ready: answers(r.Ports["web"], "/ping", 200)}}
	},
	setup: func(ctx context.Context, r nativeRun) error {
		address, header := loopbackURL(r.Ports["web"], "/api/v1/config/host"), http.Header{"X-Api-Key": {r.Token}}
		raw, err := call(ctx, "GET", address, header, nil)
		if err != nil {
			return err
		}
		value, err := decodeJSON(raw)
		settings, ok := value.(obj)
		if err != nil || !ok {
			return errors.New("setup_failed")
		}
		if settings["username"] == r.Username {
			return nil
		}
		settings["username"], settings["password"], settings["passwordConfirmation"] = r.Username, r.Password, r.Password
		_, err = call(ctx, "PUT", address+"/"+fmt.Sprint(settings["id"]), header, settings)
		return err
	},
	target: func(s nativeService) platformTarget {
		return platformTarget{Type: "mcp", Port: s.Ports["web"], Password: s.Token}
	},
}

/* ---- The OpenPlayX download services, which are part of this program ---- */

func ownProcess(name, config string, env []string, ready func(context.Context) error) nativeProcess {
	executable, _ := os.Executable()
	return nativeProcess{name: name, path: executable, args: []string{"service-run", name, config}, env: env, ready: ready}
}

func mcpDescriptor(path string) obj {
	return obj{"schemaVersion": 1, "kind": "mcp", "application": obj{"scheme": "http", "basePath": path}}
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// serviceRunners are the services "service-run" can start.
var serviceRunners = map[string]func(ctx context.Context, directory string) error{}

func cmdServiceRun(args []string) error {
	if len(args) != 2 || serviceRunners[args[0]] == nil {
		return errors.New("internal command")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serviceRunners[args[0]](ctx, args[1])
}

// quoteINI writes a value the way Qt reads it back unchanged.
func quoteINI(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}

var qbittorrentSoftware = nativeSoftware{
	id: "qbittorrent", name: "qBittorrent", folder: "downloads", page: true,
	ports:     []nativePort{{"web", 18780}, {"engine", 18781}, {"peer", 46881}},
	supported: func() bool { return serviceRunners["qbittorrent"] != nil },
	configure: configureQBittorrent,
	processes: func(r nativeRun) []nativeProcess {
		return []nativeProcess{
			{name: "engine", path: r.packages["qbittorrent-nox"], args: []string{"--profile=" + r.data, "--confirm-legal-notice"}, ready: answers(r.Ports["engine"], "/api/v2/app/version", 200, 403)},
			ownProcess("qbittorrent", r.data, nil, answers(r.Ports["web"], "/api/readyz", 200)),
		}
	},
	target: func(s nativeService) platformTarget {
		return platformTarget{Type: "mcp", Port: s.Ports["web"], Password: s.Token, SourceDescriptor: mcpDescriptor("/api/mcp")}
	},
}

const qbittorrentConfig = `[LegalNotice]
Accepted=true

[AutoRun]
enabled=false
OnTorrentAdded\Enabled=false

[BitTorrent]
Session\DefaultSavePath=%[1]s
Session\TempPath=%[2]s
Session\TempPathEnabled=true
Session\Port=%[3]d
Session\QueueingSystemEnabled=true
Session\MaxActiveDownloads=500
Session\MaxActiveTorrents=500
Session\MaxActiveUploads=500
Session\Preallocation=false
Session\AddExtensionToIncompleteFiles=false

[Network]
PortForwardingEnabled=false

[Preferences]
Connection\UPnP=false
WebUI\Enabled=true
WebUI\Address=127.0.0.1
WebUI\Port=%[4]d
WebUI\Username=%[5]s
WebUI\Password_PBKDF2=%[6]s
WebUI\LocalHostAuth=true
WebUI\AuthSubnetWhitelistEnabled=false
WebUI\CSRFProtection=true
WebUI\ClickjackingProtection=true
WebUI\HostHeaderValidation=true
WebUI\MaxAuthenticationFailCount=0
WebUI\ServerDomains="localhost;127.0.0.1"
WebUI\UseUPnP=false
WebUI\HTTPS\Enabled=false
`

// configureQBittorrent also writes the settings of the MCP server in front of
// the engine. Only that server is reachable from outside; see its repository
// (mcp-qbittorrent) for what it protects.
func configureQBittorrent(r nativeRun) error {
	files := r.Folder
	unfinished := filepath.Join(files, "downloading")
	if err := hideFromLibrary(unfinished); err != nil {
		return err
	}
	hash, err := enginePasswordHash(r.Password)
	if err != nil {
		return err
	}
	text := fmt.Sprintf(qbittorrentConfig, quoteINI(filepath.Join(files, "other")), quoteINI(unfinished), r.Ports["peer"], r.Ports["engine"], r.Username, quoteINI(hash))
	if err := atomicBytes(filepath.Join(r.data, "qBittorrent", "config", "qBittorrent.conf"), []byte(text)); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(r.data, "secrets.json"), obj{"api_tokens": []any{obj{"caller": "openplayx", "token_sha256": tokenHash(r.Token)}},
		"engine": obj{"username": r.Username, "password": r.Password}}); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(r.data, "config.json"), obj{
		"listen": fmt.Sprintf("%s:%d", r.bind(), r.Ports["web"]), "secrets_file": "secrets.json", "public_name": "qBittorrent",
		"engine":        obj{"url": loopbackURL(r.Ports["engine"], ""), "supported_versions": []any{"v" + r.Version}, "min_webapi_version": "2.11.0", "timeout_seconds": 10},
		"download_root": files, "destinations": []any{obj{"ref": "default", "name": "Downloads", "sub_path": "finished"}},
		"limits":  obj{"max_task_bytes": int64(1) << 40, "min_free_bytes": int64(2) << 30, "max_upload_rate": 2 << 20},
		"seeding": obj{"ratio_limit": 1, "seeding_time_minutes": 1440}, "files": obj{"content_access": true},
		"webui": obj{"enabled": true, "login_failures_per_client": 5},
	})
}

var ytdlpSoftware = nativeSoftware{
	id: "yt-dlp", name: "yt-dlp", folder: "downloads/yt-dlp", ports: []nativePort{{"web", 18800}}, ffmpeg: true,
	supported: func() bool { return serviceRunners["yt-dlp"] != nil },
	configure: func(r nativeRun) error {
		if err := hideFromLibrary(filepath.Join(r.Folder, ".incomplete")); err != nil {
			return err
		}
		if err := atomicWrite(filepath.Join(r.data, "secrets.json"), obj{"tokens": []any{obj{"name": "openplayx", "token_sha256": tokenHash(r.Token), "scopes": []any{"read", "download"}}}}); err != nil {
			return err
		}
		return atomicWrite(filepath.Join(r.data, "config.json"), obj{"schema_version": 1, "server": obj{"host": r.bind(), "port": r.Ports["web"]},
			"storage": obj{"database": filepath.Join(r.data, "jobs.sqlite3"), "download_root": r.Folder, "cache_dir": filepath.Join(filepath.Dir(r.data), "cache")},
			"limits":  obj{"min_free_bytes": int64(2) << 30}})
	},
	processes: func(r nativeRun) []nativeProcess {
		folders := []string{}
		for _, name := range []string{"yt-dlp", "deno", "ffmpeg"} {
			if program := r.packages[name]; program != "" {
				folders = append(folders, filepath.Dir(program))
			}
		}
		cache := filepath.Join(filepath.Dir(r.data), "cache")
		env := []string{"YTDLP_BIN=" + r.packages["yt-dlp"], "DENO_DIR=" + filepath.Join(cache, "deno"), "XDG_CACHE_HOME=" + cache, "DENO_NO_UPDATE_CHECK=1",
			"PATH=" + strings.Join(append(folders, os.Getenv("PATH")), string(os.PathListSeparator))}
		if program := r.packages["qjs"]; program != "" {
			env = append(env, "YTDLP_JS_RUNTIME=quickjs:"+program)
		}
		return []nativeProcess{ownProcess("yt-dlp", r.data, env, answers(r.Ports["web"], "/readyz", 200))}
	},
	target: func(s nativeService) platformTarget {
		return platformTarget{Type: "mcp", Port: s.Ports["web"], Password: s.Token, SourceDescriptor: mcpDescriptor("/mcp")}
	},
}

// hideFromLibrary makes a folder for unfinished files that media servers skip.
func hideFromLibrary(directory string) error {
	if err := makeMediaFolder(directory); err != nil {
		return err
	}
	marker := filepath.Join(directory, ".ignore")
	if exists(marker) {
		return nil
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		return diskError(err, "folder_not_writable")
	}
	return os.Chmod(marker, 0o644)
}
