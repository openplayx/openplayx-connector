# OpenPlayX Connector

Repository: [openplayx/openplayx-connector](https://github.com/openplayx/openplayx-connector). Jenkins releases use `vMAJOR.MINOR.PATCH` tags starting at `v0.1.0`, automatically incrementing PATCH after checks and packaging pass.

English | [简体中文](README.zh-CN.md)

[![License: GPL v3+](https://img.shields.io/badge/license-GPLv3%2B-blue.svg)](COPYING)

The home side of [OpenPlayX](https://github.com/openplayx/openplayx) remote
access, running on an always-on device at home: one Go program with a web
configuration manager, **sing-box 1.12.12** (local SOCKS5 → VLESS + TLS) and
**frpc 0.65.0**. It registers the home services you configure explicitly
(Jellyfin, Emby, SMB, …) with [openplayx-relay](https://github.com/openplayx/openplayx-relay)
on a VPS, so the app can reach them from outside.

- **One binary**: sing-box and frp are compiled in as Go libraries, pinned in
  `src/go.mod` / `src/go.sum`. No Python at runtime, no upstream binaries
  downloaded.
- **No direct mode**: frpc reaches the Relay only through the local SOCKS5
  proxy, wherever the home is. There is no way around sing-box, and the program
  never falls back to a direct connection when the proxy is down.
- **Only explicitly configured services** are forwarded; never a whole home
  network or a NAS admin port.
- **Web configuration**, opened directly by IP inside the home network, with
  admin login, draft validation, separate save and apply, backups and recovery.

Connector supports Windows, macOS, Linux and FreeBSD, plus NAS and other Docker hosts:

| Host | How to install | Status |
|---|---|---|
| Windows, macOS | Desktop installer (below) | Released |
| Linux with systemd (Debian, Ubuntu, Raspberry Pi OS, Armbian, …) | `sudo ./openplayx-connector install --platform` | Install, update, rollback tested in a container |
| OpenWrt and derivatives | Same command as root; state is kept in `/etc/openplayx-connector` | Tested with 24.10 and snapshot root file systems; needs about 40 MB free per installed version |
| Alpine (OpenRC), SysV init distributions | Same command | Tested in a container |
| FreeBSD | Same command (rc.d service) | Compiled, not yet run on FreeBSD |
| Any Docker host, QNAP, TrueNAS, UGREEN, fnOS | [Container image](deploy/docker/README.md) | Image tested; NAS systems not yet |
| Synology DSM 7 | Container Manager, or a `.spk` built with `scripts/package-synology.py` | Scripts tested outside DSM only |
| Unraid, Home Assistant | [Template](deploy/unraid/openplayx-connector.xml), [add-on](deploy/home-assistant/openplayx_connector) | Not yet tested on the real systems |

Linux builds: amd64, arm64, armv7, armv6, armv5, 386, riscv64, loong64, mips, mipsle, mips64, mips64le. After an OpenWrt `sysupgrade` run `install` again: settings are kept, the program is not. Windows installation and full transport acceptance still require the Windows build node.

## The manager

On a new Connector the manager opens a guided setup: set the local admin password (at least 8 characters), link a Space with the OpenPlayX app, find or add a home service, check it, choose what to share, and open it once in the app. Every step after the password can be done later.

- **Overview**: what needs attention, and three separate facts per service: works locally, shared with the Space, really opened from the app.
- **Services**: install, discover, add, check, share, disable or delete a service, and limit which tools of an MCP server the app may call.
- **Relations**: which download service belongs to a search service, and which watch folder holds finished downloads. The mapping counts as verified only after a finished file was found there with the same size. The link from search to download is stored on this Connector only.
- **Diagnosis**: checks one service in five steps (service, sign-in, relay, Space, app) and suggests what to fix. The report you can copy contains no names, addresses or credentials.
- **Settings**: Space, password, start with the system, server environment.

A local check never counts as remote access. A service is shown as verified remotely only after data of that service went through the Relay to an app.

### Installed services

**Services → Discover** installs home services with one confirmation: Jellyfin, qBittorrent, Prowlarr and yt-dlp, or the first three together as a home media center. There are no addresses, ports or passwords to fill in; the only choice is the media folder. The services run directly on this device as child processes of the Connector, without Docker.

- Packages come from the official releases. Version, size and SHA-256 are pinned in [`src/native_packages.json`](src/native_packages.json); anything else is refused. `scripts/update-native-packages.py` updates the pins.
- Ports and credentials are generated and kept in the private state directory. The services can be opened on this device only until you allow the home network, one by one.
- Installing shares nothing. Prowlarr still needs indexers, which you add yourself: use only sources you are entitled to use.
- An update keeps a copy of the settings and goes back when the new version does not start. Uninstalling never deletes media or downloads, and keeps the settings unless you choose to delete them.
- Services that already run elsewhere are connected under **External**. The Connector never updates, stops or removes those.

| Host | Can be installed |
|---|---|
| Linux amd64, arm64 (glibc), container image | All four |
| Alpine (musl), other Linux architectures | What the publishers offer; the page shows what is missing |
| macOS, Windows | Jellyfin, Prowlarr, yt-dlp (qBittorrent has no server build there) |
| FreeBSD | None; connect existing services |

The media folder defaults to `OpenPlayX/Media` in the home folder (macOS, Windows), `/srv/openplayx/media` (Linux service) or `/media` (container). `OPENPLAYX_CONNECTOR_MEDIA_DIR` sets another default. The systemd unit may write to `/srv`, `/mnt` and `/media` only; for other places add `ReadWritePaths=` in a drop-in.

### Sharing is a separate decision

Adding a service saves it on this Connector only. **Share** publishes it to the linked Space; **stop sharing** closes open connections at once and keeps the settings. Services saved by version 1.0.1 or earlier stay shared after the update. After unlinking a Space, or when another server environment is used for the first time, services are kept but not shared until you choose them again.

### Jackett, Prowlarr and MCP tools

Jackett and Prowlarr are not MCP servers. The Connector offers them to the app as an MCP service with two read-only tools, `search` and `list_indexers`. Their API key stays on this Connector. When a result has no info hash, the Connector may ask a public indexer for its magnet link, which Prowlarr can list as a grab.

Once you save a tool selection for an MCP server, tools that are not selected, and tools that appear later, are refused. This works over HTTP only: with HTTPS the Connector cannot see the calls, so it cannot limit them.

## Desktop installation

- **Windows:** run the per-user EXE installer, then open **OpenPlayX Connector** from the Start menu. No administrator rights are required. A portable ZIP is also available; extract it and run `OpenPlayX Connector.exe`. Desktop shortcuts and background startup at sign-in are optional; startup does not open a browser.
- **macOS:** open the universal DMG, drag **OpenPlayX Connector.app** to Applications, then open it. One package supports Intel and Apple Silicon. CI uses the existing Developer ID bundle for signing and notarization when bound. A local build without signing material is an ad-hoc signed preview.
- The compact page shows local connection state and shared services and links to the full manager. Closing the tab keeps Connector running. Reopen the app to return, or choose **Quit Connector** to stop it. Quit before updating or uninstalling.
- Import a pre-registration JSON file directly on the compact page, or pair through the full manager.
- Configuration remains separate: `%APPDATA%\openplayx-connector` on Windows and `~/Library/Application Support/openplayx-connector` on macOS. Uninstalling preserves it.

CLI: `openplayx-connector desktop [--enroll FILE] [--config-dir DIR] [--no-browser]`. On Windows/macOS, no arguments selects desktop mode; explicit `serve` stays in the foreground. Linux still defaults to `serve`. Desktop management uses an automatically assigned loopback port to avoid interfering with an existing service. A private, one-use browser credential never enters HTTP URLs, logs or referrers. Reopening reuses the running desktop instance.

## Build

Requires Go 1.26+. The Go sources, module files and the embedded web page
(`src/web/`) are under `src/`. The network core follows the Relay design; Connector additionally provides the desktop entry point and compact page.

The pages use the shared OpenPlayX UI kit in `src/web/ui/` (Basecoat plus the
OpenPlayX theme). It is a synced copy of `ui/` in the `openplayx/web`
repository; edit it there, not here. `go test` fails if the copy is modified.

```bash
scripts/package-macos.sh               # universal DMG (macOS)
# On Windows: scripts/package-windows.ps1 (Go + Inno Setup 6.3+)
scripts/build.sh                       # dist/openplayx-connector-linux-{amd64,arm64} + SHA256SUMS
(cd src && go test -tags http2legacy ./...)             # unit tests + in-process end-to-end tests
```

## Platform-managed Relay nodes

For API-managed nodes such as `syd1`, install the systemd service, then set
`OPENPLAYX_CONNECTOR_PLATFORM=1` in its systemd environment and restart it.
Alternatively run `serve --platform --config-dir <directory>`.
The LAN manager provides one-time enrollment and explicit local service mappings.
**Discover services** checks the common ports of home services in a few seconds and shows results while it runs.
The advanced scan covers a port range you choose (about 1–3 minutes for ports 1–65535). Both find live hosts
(NetBIOS, ARP, a short TCP sweep) and self-announcing services (SSDP/DLNA, Plex GDM, Jellyfin/Emby UDP 7359,
mDNS), and connect-scan loopback and the attached private /24 networks. The advanced scan also sweeps the same
UDP range for QUIC. Open ports are fingerprinted: SMB, NFS, FTP/FTPES, implicit FTPS, SSH/SFTP, HTTP,
HTTPS, HTTP/3, WebDAV, DLNA, Jellyfin, Emby, Plex and MCP servers (an initialize request to `/mcp` and `/api/mcp`). "Use" fills the service form; FTP, DLNA and UDP results
are shown but cannot be mapped. Nothing is shared until you choose to share it.
The Relay node is chosen automatically: the Connector measures TCP connect time to
every enabled node and uses the fastest reachable one. It stays on that node while it
remains listed and reachable, and switches when the node is removed or fails three
probes in a row (checked every 30 s). It reports its current node to the platform,
and devices follow that node; there is no manual node selection. Approve enrollment with the same phone account at
`https://openplayx.com/account/connector`; view synchronized services at
`https://openplayx.com/account/`. All signed-in devices of the same account can access its enabled services without per-device grants.
Account passwords stay on the first-party HTTPS origin; the Connector stores only
its scoped machine identity and local targets in a private 0600 state file.
See [the platform installation steps](README.zh-CN.md#平台模式api-管理的-relay).

### Pre-registration from the account page

Instead of a pairing code, you can pre-register a Connector at
`https://openplayx.com/account/connectors` ("Pre-register Connector"): choose a
name and platform, then download the matching package and the one-time
enrollment file (`openplayx-connector-enrollment.json`, valid for 7 days, shown
only once). Install and start, and it connects without further steps:

```sh
# Linux with systemd (writes the platform drop-in and imports the file)
tar xzf openplayx-connector-<version>-linux-<arch>-<sha>.tar.gz
sudo ./openplayx-connector-<version>-linux-<arch>/openplayx-connector install --enroll openplayx-connector-enrollment.json
# macOS / FreeBSD / others, foreground
./openplayx-connector serve --enroll openplayx-connector-enrollment.json --config-dir "$HOME/.openplayx-connector"
```

`--enroll` implies platform mode. The file is validated (issuing API origin,
expiry, token format), copied into the private state directory, imported into
`platform.json` and deleted; the token is then used once as the binding proof.
An unclaimed pre-registration reserves Connector quota until it is claimed,
expires or is cancelled on the account page. A cancelled or expired file is
cleared locally so a pairing code can be used instead.

## Quick start: install

Get the whole **connector/** directory produced by `openplayx-relay pair` from the
Relay administrator (connector.json, the private secrets.json and the managed TLS
assets). Do not accept relay/ or app.json.

Put its contents into `/var/lib/openplayx-connector/` (directory 0700, files 0600),
then:

```bash
sudo ./openplayx-connector install
# Log in at http://<home LAN IP>:9080 (first time: /var/lib/openplayx-connector/bootstrap-token),
# enter the real NAS targets in frpc.proxies, save and click Apply; or after saving, run locally:
sudo openplayx-connector apply
sudo openplayx-connector status
```

`install` creates the system account `openplayx-connector`, copies the binary to
`/opt/openplayx-connector/releases/<timestamp>/` and switches `current`, links
`/usr/local/bin/openplayx-connector`, and writes `openplayx-connector.service` (see
`deploy/openplayx-connector.service`). The service runs as that account; the admin
page can edit and save before any components are applied. `frpc.proxies` is
the service registration: each `remotePort` must be inside the Relay's
`frps.allowPorts`, otherwise frps rejects that proxy. Common mappings are in
[examples/proxies.json](examples/proxies.json) (the `frpc.proxies` field of
`connector.json`).

On apply, sing-box starts first; frpc starts only after a successful SOCKS5
handshake on loopback. frpc always uses TCP + `transport.proxyURL`, verifies the
frps TLS certificate and identity, and keeps retrying. A component showing
`active` only means the local entry point works; the upstream link and the
reachability of services still need checking.

Reinstalling or updating keeps the existing configuration and never creates or
overwrites credentials. Do not print UUIDs or tokens in command-line arguments
or logs. The VPS frp token is not a media service password: keep the media
services' own authentication.

## Configuration

The current format is `schemaVersion: 2`: sing-box fields for the network layer
(`singBox.inbound` / `singBox.outbound`) and frp fields for the registration
layer (`frpc`). The old format (`homeId`, `services`, `grants.json`) is no
longer read and not imported automatically. The authoritative configuration is
`connector.json`; the real UUIDs and tokens are only in the private `secrets.json`.
Structure, startup, permissions and verification are described in
[docs/configuration.md](docs/configuration.md).

## Web configuration

The page has two parts, **transport link** and **available services**. It shows
the saved configuration; expand a section to edit it. The Connector manages the
actual service mappings; the Relay manages the registrable port range and
identity permissions. Certificates, logs and admin access are under the link
maintenance options. Save at the top of the page, then apply the saved
configuration.

### Direct access from the home network

By default, open `http://<home machine's LAN IP>:9080` in a browser, for example
`http://192.168.1.10:9080`; no SSH forwarding needed. The admin page listens on
`0.0.0.0:9080` and keeps admin / 15-minute bootstrap credential authentication
and CSRF checks. At the HTTP layer it accepts only requests from loopback or
private home networks that arrive on a local LAN interface. Local IPs are
detected automatically; extra DNS names go into allowedHosts. There is no
wildcard Host allowlist.

An explicit loopback listener in an existing `connector.json` is not silently
replaced by an upgrade. To enable LAN access:

```bash
sudo ./openplayx-connector install --enable-lan
```

This saves the existing loopback configuration as a new LAN-access revision and
restarts the service (components restart with the applied revision); media
proxying and home mappings do not change. Add `--config-dir /actual/dir` for a
custom config directory. The host firewall must allow TCP 9080 from the home
network; do not forward the port on the router.

For manual deployments without systemd, run
`openplayx-connector enable-lan --config-dir /actual/dir`, then restart the `serve`
process. With a damaged configuration the program still uses the loopback
recovery entry and never exposes an unknown configuration to the LAN.

## Maintenance

```bash
sudo systemctl stop|start|restart openplayx-connector
sudo openplayx-connector status
sudo openplayx-connector check            # validate the saved configuration with the built-in sing-box/frpc
sudo ./openplayx-connector update         # install a newly built binary; restores the old one if startup fails
sudo openplayx-connector rollback         # switch back to the previously installed binary
sudo openplayx-connector uninstall        # remove the systemd service, keep configuration and releases
```

Upgrading upstream means changing `src/go.mod`, rebuilding and reviewing; the
program never looks for or downloads new versions itself. To roll back
configuration, use **restore previous configuration** on the web page and apply.

Run in the foreground or generate configuration without installing a service:

```bash
./openplayx-connector serve  --config-dir /path/to/state
./openplayx-connector render --config-dir /path/to/state --output generated   # output contains credentials
```

Topology, troubleshooting and the limits of what the tests prove:
[docs/operations.md](docs/operations.md).

## Contributing

Issues and pull requests are welcome, see [CONTRIBUTING.md](CONTRIBUTING.md).
Report security problems privately as described in [SECURITY.md](SECURITY.md).

## Disclaimer

This project is for reaching your own services at home. Map only services you
are entitled to access, and follow the laws on networking and encrypted
communication where you live. Availability on any network, including
cross-border links, is not guaranteed.

## Upstream and license

sing-box is licensed under GPL-3.0-or-later (with additional naming
restrictions). This program links sing-box statically, so the source in this
repository and the distributed binaries are provided as a whole under
**GPL-3.0-or-later**; the full text is in [COPYING](COPYING). frp is
Apache-2.0; go-smb2 and pkg/sftp, used to browse file services, are BSD-2-Clause. Jellyfin, FFmpeg, qBittorrent, Prowlarr, yt-dlp, Deno and QuickJS are not part of this program: they are downloaded from their official releases when you choose to install them, under their own licenses. When distributing binaries, provide the corresponding source.
Upstream sources: [sing-box v1.12.12](https://github.com/SagerNet/sing-box/tree/v1.12.12),
[frp v0.65.0](https://github.com/fatedier/frp/tree/v0.65.0).

Platform-mode services are managed on this Connector: add, edit name/type/local target, disable and delete in the LAN manager. Desired state is persisted privately and reconciled using the scoped machine identity; target addresses and ports never leave the machine, and media passwords leave it only encrypted with the Space key. Frozen registration requests preserve idempotency after uncertain responses; deletion tombstones survive outages and stop local forwarding immediately. Services can be added, edited and deleted before the Connector is bound; shared services register once it is bound. The cloud user page is read-only for service configuration.

### App source discovery

Services published by this Connector appear automatically on same-account App
Sources pages. Chosen folders remain on each App device.
The service editor can publish HTTP/HTTPS protocol and base-path metadata.
For HTTPS, set the real TLS server name. Optional LAN preference explicitly
shares a LAN HTTPS URL and a trusted certificate SHA-256 fingerprint with
same-account devices; the path must match the service base path. Obtain the
fingerprint from a trusted server configuration, not an unknown LAN response.
Forwarding targets are not included in this metadata.
SMB currently remains remote-only; its secure LAN transport is a separate phase.

Presets in the editor fill in the type and default port of common software. Each service shows what it is used for
(search, download, watch, other): media servers and file shares are for watching, and an MCP server is asked for its
purpose (`_meta["openplayx.com/categories"]` in the initialize result, otherwise its tool names). You can choose it
yourself instead. For an MCP download service, also choose the SMB, WebDAV or SFTP service and folder where finished
files can be watched (for SMB start with the share name). Keep the download folder inside a folder you already share:
the app then plays finished files directly. Both settings sync once the platform API supports them.

The service editor also takes the media account (username, password, and a
domain for SMB; for Plex only its X-Plex-Token and for an MCP server only its bearer token, both synced like a password), in the same shape App source sync uses. Service types match what the app can reach remotely: SMB, SFTP, WebDAV, Jellyfin, Emby, Plex and MCP (the app adds an MCP service to AI → External capabilities; its base path is the MCP endpoint, e.g. `/mcp`). SFTP may use port 22; SSH is never published as a plain TCP service. FTP is not offered because its passive data connections need extra ports. The username and
domain sync in the clear. The password syncs only when end-to-end encrypted
with the Space key, using the App's own source-secret format, so the API
stores it but cannot read it. The Connector gets the Space key the way a
paired phone does: the binding QR code (`v=2`) carries an X25519 public key,
and the approving App seals the Space key to it. An already bound Connector
uses Settings → Password sync → Authorize password sync, then the App scans
that QR code or takes the pairing link copied from below it. A typed pairing
code binds without sharing the key. The
Connector keeps the plaintext password and the Space key in its private
0600 `platform.json`, and the local manager never shows a saved password.

## Desktop presence (macOS / Windows / Linux)

The macOS app stays in the menu bar; Windows uses the notification area. Linux desktops with StatusNotifier/AppIndicator support get a tray icon. The menu shows account/transport state and version, and offers Open management page, Show logs, Start at login, and Quit Connector. Closing the browser keeps the service running; quitting from the menu or web page stops the service and removes its icon. Reopening does not create a duplicate service or tray. Login startup is opt-in and does not open the browser.

On Linux, extract the matching architecture archive and run `sh deploy/desktop/install-linux.sh` to add a per-user application launcher with Open and Quit actions. You can also run `./openplayx-connector desktop` directly. GNOME may require an AppIndicator extension; an unavailable tray host produces an explanatory notice, and the web page and launcher Quit action remain available. Headless NAS/server deployments keep using `serve` or systemd without a desktop session or GTK. Use the install script's `--uninstall` option to remove desktop integration while preserving configuration and account binding.

Local controls: `openplayx-connector desktop --action status|open|stop`, with optional `--config-dir DIR`. `--no-browser` keeps the tray without opening a page; `--no-tray` starts only the service, for the native macOS shell or explicit trayless operation.

## Space access

Joining a Space now automatically authorizes that device to use the Space’s managed Relay media services. Devices have separate credentials; revocation withdraws sync and network access together. Space administrators manage pairing and Connectors. Existing account-owned services require an explicit, confirmed migration. Deploy the updated Relay and Connector before the API and App; Space node policies use schema version 2, while legacy account policies remain version 1. Custom imported connections remain separate.

## Unbind and pair again

In the local manager, open Settings → Platform account and choose **Unbind Connector**. After confirmation, the Connector revokes its cloud credentials and published services, stops its local Relay transport, and clears the binding and node cache. Local service addresses, names, and enabled states are kept, but no longer shared: after linking a Space again you choose which services to share. Remote playback through this Connector is interrupted; NAS files and SMB accounts are unaffected.

Deploy support for `POST /v1/remote-access/connector/unbind` in the control API before upgrading the Connector. Network errors and unsupported endpoints leave the binding intact and report failure. A 401 permits local cleanup when a previous successful revocation response was lost.

## Pair with an anonymous Space

Create a pairing code in the Connector manager. In the mobile app, open Settings → Sync space → Bind a Connector and scan the webpage QR code, paste the pairing link shown below it, or enter its ten-character code. The app looks up the Connector name and asks a Space administrator to confirm the target Space and pairing code. The Connector then claims its machine identity and publishes the services you chose to share. No email is required. The QR contains only the short-lived approval code, never machine proof, sessions, or recovery keys. Space members cannot approve bindings; the email confirmation link remains an alternative.

## Production and developer test environments

In the local manager, open Settings → Server environment and choose Production (`https://api.openplayx.com`) or Developer test environment (`https://api-local.openplayx.com`). Switching stops the current local Relay transport and takes effect immediately. The local manager password stays the same. The previous cloud binding is retained and restored when switching back.

Legacy `platform.json` remains the production profile; `platform-test.json` stores the test profile and `platform-environment.json` stores the selection. Credentials, ownership, registrations, nodes and revision counters are isolated. The first visit to another environment copies only local service settings as unbound drafts with fresh local IDs. Tokens, pending proofs and cloud service IDs are never copied. These drafts are not shared until you choose them in that environment.

For test pairing, select the api-local server in the app and restart as prompted, then scan with an administrator of the test Space. The QR contains only an approval code and never changes the app environment. Production email approvals are hidden in test mode. Test enrollment files must explicitly name the test API; production and origin-less legacy enrollment files are refused. Unbinding affects only the active environment.

Browser writes include their observed environment; a stale tab cannot unbind or modify services after another tab switches environments. Refresh before continuing.
