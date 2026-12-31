# OpenPlayX Connector

仓库：[openplayx/openplayx-connector](https://github.com/openplayx/openplayx-connector)。程序名、系统服务及配置目录统一使用 `openplayx-connector`，主配置文件为 `connector.json`。Jenkins 发布在检查和打包通过后使用`v主版本.次版本.补丁版本` tag，首次 `v0.1.0`，之后自动递增补丁号。

[English](README.md) | 简体中文

[![License: GPL v3+](https://img.shields.io/badge/license-GPLv3%2B-blue.svg)](COPYING)

[OpenPlayX](https://github.com/openplayx/openplayx) 远程访问的家庭端服务，运行在家里常开的设备上：一个 Go 程序，内含 Web 配置管理、**sing-box 1.12.12**（本机 SOCKS5 → VLESS + TLS）和 **frpc 0.65.0**。它把你明确配置的家庭服务（Jellyfin、Emby、SMB 等）注册到 VPS 上的 [openplayx-relay](https://github.com/openplayx/openplayx-relay)，让 App 在外面也能访问。

- **单个二进制**：sing-box 与 frp 以 Go 库的形式编译进来，版本固定在 `src/go.mod` / `src/go.sum`。运行时不需要 Python，也不下载上游二进制。
- **没有直连模式**：frpc 只通过本机 SOCKS5 连接 Relay，无论家庭所在地区，都不提供绕过 sing-box 的直连。代理不可用时不会改成直连。
- **只转发明确配置的服务**：不开放整个家庭网段或 NAS 管理端口。
- **Web 配置管理**：在家庭局域网内直接用 IP 打开，带管理员登录、草稿校验、保存/应用分离、备份与恢复。

支持 Windows、macOS、Linux 和 FreeBSD，也支持 NAS 等 Docker 主机：

| 主机 | 安装方式 | 验证情况 |
|---|---|---|
| Windows、macOS | 桌面安装包（见下文） | 已发布 |
| 带 systemd 的 Linux（Debian、Ubuntu、树莓派系统、Armbian 等） | `sudo ./openplayx-connector install --platform` | 已在容器中测试安装、更新和回滚 |
| OpenWrt 及衍生系统 | 以 root 执行同一命令，配置保存在 `/etc/openplayx-connector` | 已用 24.10 和开发版根文件系统测试；每个已安装版本约需 40 MB 空间 |
| Alpine（OpenRC）、SysV init 发行版 | 同一命令 | 已在容器中测试 |
| FreeBSD | 同一命令（rc.d 服务） | 仅编译通过，未在 FreeBSD 上运行 |
| Docker 主机、威联通、TrueNAS、绿联、飞牛 | [容器镜像](deploy/docker/README.md) | 镜像已测试，NAS 系统未实测 |
| 群晖 DSM 7 | Container Manager，或用 `scripts/package-synology.py` 生成 `.spk` | 脚本只在 DSM 之外测试过 |
| Unraid、Home Assistant | [模板](deploy/unraid/openplayx-connector.xml)、[加载项](deploy/home-assistant/openplayx_connector) | 未在真实系统上测试 |

Linux 架构：amd64、arm64、armv7、armv6、armv5、386、riscv64、loong64、mips、mipsle、mips64、mips64le。OpenWrt 执行 `sysupgrade` 后需重新运行 `install`：配置会保留，程序不会。Windows 完整安装仍需在 Windows 实机验收，构建节点会运行 x64 链路与桌面鉴权测试。

## 管理页

新装的 Connector 会打开首次设置：设置本机管理密码（至少 8 个字符），用 OpenPlayX App 绑定 Space，发现或添加家里的服务，检测连接，选择要共享的服务，最后在 App 里实际打开一次。设置密码之后的每一步都可以稍后再做。

- **概览**：现在需要处理什么，以及每个服务的三项独立状态：本地可用、已共享到 Space、App 已实际访问。
- **服务**：安装、发现、添加、检测、共享、停用或删除服务，并可限制 App 能调用 MCP 服务的哪些工具。
- **协同关系**：搜索服务对应哪个下载服务，下载完成的文件在哪个播放目录。只有在播放目录里找到同一个文件且大小一致，才算映射已验证。搜索到下载的关联目前只保存在本机。
- **诊断**：分五步检查一个服务（本地服务、登录、Relay、Space、App 访问），并给出修复建议。可复制的报告不含名称、地址和凭据。
- **设置**：Space、管理密码、随系统启动、服务环境。

本地检测通过不等于外网可用。只有这个服务的数据真的经 Relay 传到 App，才会显示远程已验证。

### 由 Connector 安装的服务

**服务 → 发现** 可以一次确认就装好家里的服务：Jellyfin、qBittorrent、Prowlarr、yt-dlp，也可以把前三个作为“家庭媒体中心”一起安装。不需要填写地址、端口或密码，只需确认媒体文件夹。服务作为 Connector 的子进程直接在这台设备上运行，不需要 Docker。

- 安装包来自各软件的官方发布。版本、大小和 SHA-256 固定在 [`src/native_packages.json`](src/native_packages.json) 中，不一致就拒绝安装。用 `scripts/update-native-packages.py` 更新。
- 端口和密码自动生成，保存在私有状态目录中。服务默认只能在本机打开，需要逐个允许后，家庭网络中的其他设备才能访问。
- 安装不等于共享。Prowlarr 还需要你自己添加资源站，请只使用你有权使用的来源。
- 更新前会备份设置，新版本无法启动时自动恢复。卸载不会删除媒体和下载文件；设置默认保留，除非你选择一并删除。
- 已经在别处运行的服务从 **外部服务** 连接，Connector 不会更新、停止或删除它们。

| 主机 | 可以安装 |
|---|---|
| Linux amd64、arm64（glibc）、容器镜像 | 全部四个 |
| Alpine（musl）、其他 Linux 架构 | 取决于各软件的官方发布，页面会说明缺少什么 |
| macOS、Windows | Jellyfin、Prowlarr、yt-dlp（qBittorrent 没有对应的服务端版本） |
| FreeBSD | 不支持安装，可以连接已有服务 |

媒体文件夹默认是用户目录下的 `OpenPlayX/Media`（macOS、Windows）、`/srv/openplayx/media`（Linux 系统服务）或 `/media`（容器），可用 `OPENPLAYX_CONNECTOR_MEDIA_DIR` 修改默认值。systemd 单元只允许写入 `/srv`、`/mnt` 和 `/media`；其他位置需要在 drop-in 中添加 `ReadWritePaths=`。

### 共享需要单独确认

添加服务只会保存在本机。点「共享」才会发布到已绑定的 Space；「撤回共享」会立即断开现有连接，配置保留。1.0.1 及更早版本保存的服务，升级后保持共享。解绑 Space 后，或首次使用另一个服务环境时，服务配置会保留，但需要重新选择要共享哪些。

### Jackett、Prowlarr 与 MCP 工具

Jackett 和 Prowlarr 本身不是 MCP 服务。Connector 把它们转成 MCP 服务提供给 App，只有 `search` 和 `list_indexers` 两个只读工具，API 密钥只留在本机。搜索结果没有 info hash 时，Connector 可能向公开索引器获取磁力链接，Prowlarr 可能把它记为一次抓取。

为 MCP 服务保存工具选择后，未选中的工具以及以后新出现的工具都会被拒绝。这只对 HTTP 有效：使用 HTTPS 时 Connector 看不到调用内容，无法限制。

## 桌面安装（Windows / macOS）

- **Windows**：运行安装器 EXE（当前用户安装，无需管理员权限），从开始菜单打开 **OpenPlayX Connector**。也提供免安装 ZIP，解压后打开 `OpenPlayX Connector.exe`。可在安装时选择创建桌面快捷方式或登录后自动启动；自动启动不会打开浏览器。
- **macOS**：打开通用 DMG，将 **OpenPlayX Connector.app** 拖到“应用程序”，再打开应用；同一包支持 Intel 和 Apple Silicon。绑定 CI 的 Developer ID 资料时会签名并公证；本地无签名资料的构建仅为 ad-hoc 签名预览。
- 启动后自动打开简洁页面，查看运行状态和共享服务，或进入完整管理页。关闭浏览器会继续后台运行；再次打开应用回到页面。停止时使用页面中的“退出 Connector”。升级或卸载前先退出。
- 预注册时，直接在简洁页点击“导入注册文件”选择下载的 JSON，无需终端命令；也可在完整管理页通过配对码绑定。
- 配置独立存放：Windows `%APPDATA%\openplayx-connector`；macOS `~/Library/Application Support/openplayx-connector`。卸载程序保留配置。

桌面 CLI：`openplayx-connector desktop [--enroll FILE] [--config-dir DIR] [--no-browser]`。Windows/macOS 无参数启动等同桌面模式；显式 `serve` 保持前台运行。Linux 默认仍是 `serve`，不自动打开浏览器。桌面管理入口仅监听自动分配的回环端口，避免与已有服务冲突。一次性浏览器登录凭据通过私有状态传递，不进入 HTTP URL、日志或 Referer，重复启动不会创建第二个桌面实例。

## 构建

需要 Go 1.26+。Go 源码、模块文件和内嵌的 Web 页面（`src/web/`）都在 `src/` 下；网络核心与 Relay 共享设计；桌面入口和简洁页由 Connector 提供。

页面使用 `src/web/ui/` 中的 OpenPlayX 共享 UI 套件（Basecoat 加 OpenPlayX 主题）。它同步自 `openplayx/web` 仓库的 `ui/`，请在那里修改，不要直接改这里；副本被改动时 `go test` 会失败。

```bash
scripts/package-macos.sh               # 通用 DMG（macOS）
# Windows：scripts/package-windows.ps1（需要 Go 和 Inno Setup 6.3+）
scripts/build.sh                       # dist/openplayx-connector-linux-{amd64,arm64} + SHA256SUMS
(cd src && go test -tags http2legacy ./...)             # 单元测试 + 进程内端到端测试
```

## 平台模式（API 管理的 Relay）

当前平台节点（例如 `syd1`）使用此模式，不能使用旧的 `pair` 配置代替账号绑定。
Linux/systemd 安装：

```sh
sudo ./openplayx-connector install
sudo mkdir -p /etc/systemd/system/openplayx-connector.service.d
printf '[Service]\nEnvironment=OPENPLAYX_CONNECTOR_PLATFORM=1\n' | sudo tee /etc/systemd/system/openplayx-connector.service.d/platform.conf >/dev/null
sudo systemctl daemon-reload
sudo systemctl restart openplayx-connector
```

管理页 `http://<VM 局域网 IP>:9080`，本机首次凭据位于
`/var/lib/openplayx-connector/bootstrap-token`，有效 15 分钟；首次登录后设置本机管理员密码。
前台运行可用 `serve --platform --config-dir <目录>`。
管理页生成配对码后，在 `https://openplayx.com/account/connector` 用手机相同账号确认。
平台账号密码只提交给第一方 HTTPS API，不提交给 VM 管理页。
绑定后机器凭据保存在私有 `platform.json`（0600），不返回到管理页面。
Relay 节点自动选择：Connector 测量本机到各启用节点的 TCP 连接耗时，使用最快的可达节点；
节点仍在列表中且可达时保持不变，被移除或连续 3 次探测失败（每 30 秒一次）时自动切换。
当前节点上报给平台，App 跟随该节点，不再提供手动选择。本地服务填写名称、类型、目标 IP 和端口（例如
Jellyfin `127.0.0.1:18096`、SMB `127.0.0.1:445`）。只支持显式服务映射；目标限回环和私网地址。
点「发现服务」会在几秒内检查家庭服务的常用端口，边扫描边显示结果；高级扫描可自选端口范围（1–65535 约需 1–3 分钟）。两者都先发现在线主机（NetBIOS、ARP、TCP 探测）
和自报服务（SSDP/DLNA、Plex GDM、Jellyfin/Emby UDP 7359、mDNS），再扫描本机和所在私网 /24 网段的 TCP 端口；
高级扫描还会对相同 UDP 范围做 QUIC 探测。最后逐个识别开放端口的协议：SMB、NFS、FTP/FTPES、隐式 FTPS、SSH/SFTP、HTTP、HTTPS、
HTTP/3、WebDAV、DLNA、Jellyfin、Emby、Plex 和 MCP 服务（向 `/mcp`、`/api/mcp` 发送 initialize 请求）。结果点「使用」填入表单；FTP、DLNA 和 UDP 结果只展示、不能映射。确认共享前不会发布任何服务。
平台自动分配远程端口，服务注册幂等重试；本地目标地址不上传到 API。
配置完成后在 `https://openplayx.com/account/` 查看同步结果；同账号的手机、平板无需逐台授权，刷新平台配置后可访问自己的启用服务。

服务更新通过 frpc 动态重载，不重建 sing-box / frpc 连接；节点、凭据变化可能重建传输。
平台刷新失败保留现有路由；明确身份撤销时停止传输；当前节点被移除或不可达时切换到延迟最低的可达节点。
frpc 明确加载系统 CA 文件并验证节点主机名，不使用跳过 TLS 验证的默认行为。
请仅在可信局域网或通过 SSH 隧道访问本机管理页，不做公网端口映射。

### 在网页预注册

也可以不用配对码：在 `https://openplayx.com/account/connectors` 点击「预注册 Connector」，填写名称并选择平台，
下载对应安装包和一次性注册文件（`openplayx-connector-enrollment.json`，7 天有效，只显示一次）。安装并启动后即自动连上：

```sh
# Linux（systemd）：写入平台模式 drop-in 并导入注册文件
tar xzf openplayx-connector-<版本>-linux-<架构>-<sha>.tar.gz
sudo ./openplayx-connector-<版本>-linux-<架构>/openplayx-connector install --enroll openplayx-connector-enrollment.json
# macOS / FreeBSD / 其他：前台运行
./openplayx-connector serve --enroll openplayx-connector-enrollment.json --config-dir "$HOME/.openplayx-connector"
```

`--enroll` 隐含平台模式。程序校验文件（签发 API、有效期、令牌格式）后复制到私有状态目录，导入 `platform.json` 并删除文件；
令牌只作为一次性绑定凭据使用。未领取的预注册占用 Connector 配额，直到被领取、过期或在网页上取消。
已取消或过期的注册文件会在本机清除，之后可改用配对码绑定。

## 快速开始：安装

从 Relay 管理员取得 `openplayx-relay pair` 生成的整个 **connector/** 目录（含 connector.json、私有 secrets.json 和受控 TLS 资产），不要接收 relay/ 或 app.json。

将目录内容放到 `/var/lib/openplayx-connector/`（目录 0700、文件 0600），然后：

```bash
sudo ./openplayx-connector install
# 在 http://Home局域网IP:9080 登录（首次使用 /var/lib/openplayx-connector/bootstrap-token），
# 在 frpc.proxies 中填写实际 NAS 目标并保存，再点击“应用”；或保存后在本机执行：
sudo openplayx-connector apply
sudo openplayx-connector status
```

`install` 创建系统账户 `openplayx-connector`，把二进制复制到 `/opt/openplayx-connector/releases/<时间戳>/` 并切换 `current`，链接 `/usr/local/bin/openplayx-connector`，写入 `openplayx-connector.service`（参考 `deploy/openplayx-connector.service`）。服务以该账户运行，管理页在组件尚未应用时即可编辑和保存。`frpc.proxies` 即服务注册：`remotePort` 必须在 Relay 的 `frps.allowPorts` 内，否则 frps 拒绝该 proxy。常用映射示例见 [examples/proxies.json](examples/proxies.json)（`connector.json` 的 `frpc.proxies` 字段）。

应用时先启动 sing-box，确认其回环 SOCKS5 握手成功后才启动 frpc；frpc 固定使用 TCP + `transport.proxyURL`，验证 frps TLS 证书和身份，并持续重试连接。组件为 `active` 只代表本地入口正常，上游链路和服务可达性仍需验收。

重复安装/更新使用既有配置，不生成或覆盖凭据；不要在命令行参数或日志里打印 UUID、token。VPS frp token 不是媒体服务密码，媒体服务自身的认证须保留。

## 配置

当前为 `schemaVersion: 2`：网络层用 sing-box 字段（`singBox.inbound` / `singBox.outbound`），注册层用 frp 字段（`frpc`）。旧格式（`homeId`、`services`、`grants.json`）不再读取，也不提供自动导入。权威配置为 `connector.json`，实际 UUID/token 仅存于私有 `secrets.json`。配置结构、启动、权限与验证说明见 [docs/configuration.zh-CN.md](docs/configuration.zh-CN.md)。

## Web 配置管理

页面分为“传输链路”和“可用服务”两部分，默认展示已保存配置，展开对应区域可修改。Connector 管理实际服务映射；Relay 管理允许注册的端口范围与身份访问权限。证书、日志和管理入口收在链路维护选项中。修改后在页面顶部保存，再应用已保存配置。

### 家庭局域网直接访问

默认在浏览器访问 `http://<Home机器的局域网IP>:9080`，例如 `http://192.168.1.10:9080`，无需 SSH 转发。管理页监听 `0.0.0.0:9080`，保留管理员/15 分钟初始化凭据认证与 CSRF 校验，HTTP 层只接受回环或家庭私有网段来源、到达本机局域网接口的请求。本机 IP 自动识别，额外 DNS 名称仍通过 allowedHosts 配置；不使用任意 Host 白名单。

已有 `connector.json` 的显式回环监听不会被升级静默覆盖。需要局域网访问时执行：

```bash
sudo ./openplayx-connector install --enable-lan
```

该命令把已有回环配置保存为新的局域网访问修订并重启服务（组件按已应用修订一并重启）；媒体代理与家庭映射不改变。已有自定义配置目录时加 `--config-dir /实际目录`。主机防火墙需要允许家庭网段访问 TCP 9080，不要在路由器上做公网端口映射。

没有使用 systemd 的手动部署，可先执行 `openplayx-connector enable-lan --config-dir /实际目录`，然后重新启动 `serve` 进程。配置损坏时仍使用回环恢复入口，不会把未知配置公开到局域网。

## 维护

```bash
sudo systemctl stop|start|restart openplayx-connector
sudo openplayx-connector status
sudo openplayx-connector check            # 用内置 sing-box/frpc 校验已保存配置
sudo ./openplayx-connector update         # 安装新构建的二进制；启动失败自动恢复原版本
sudo openplayx-connector rollback         # 切回上一个已安装二进制
sudo openplayx-connector uninstall        # 删除 systemd 服务，保留配置与 releases
```

上游升级需要修改 `src/go.mod` 后重新构建并审核，程序不会自行查询或下载新版本。配置的回退在 Web 管理页使用“恢复上一份配置”再应用。

不安装系统服务也可前台运行或生成配置：

```bash
./openplayx-connector serve  --config-dir /path/to/state
./openplayx-connector render --config-dir /path/to/state --output generated   # 输出含凭据
```

部署拓扑、故障排查和验证边界见 [docs/operations.zh-CN.md](docs/operations.zh-CN.md)。

## 参与贡献

欢迎提 issue 和 PR，见 [CONTRIBUTING.md](CONTRIBUTING.md)（英文）。安全问题请按 [SECURITY.md](SECURITY.md)（英文）私下报告。

## 声明

本项目用于远程访问你自己家里的服务。只映射你有权访问的服务，并遵守你所在地区关于网络和加密通信的法律。不保证任何网络环境（包括跨境线路）下的可用性。

## 上游与许可证

sing-box 以 GPL-3.0-or-later 授权（另有命名限制），本程序静态链接 sing-box，因此本仓库源码及分发的二进制整体按 **GPL-3.0-or-later** 提供，许可证全文见 [COPYING](COPYING)。frp 为 Apache-2.0；用于浏览文件服务的 go-smb2 和 pkg/sftp 为 BSD-2-Clause。Jellyfin、FFmpeg、qBittorrent、Prowlarr、yt-dlp、Deno 和 QuickJS 不包含在本程序内，只在你选择安装时从各自的官方发布下载，适用它们各自的许可证。分发二进制时须同时提供对应源码。上游源码：[sing-box v1.12.12](https://github.com/SagerNet/sing-box/tree/v1.12.12)、[frp v0.65.0](https://github.com/fatedier/frp/tree/v0.65.0)。

平台模式的服务新增、名称/类型/本地目标编辑、启停和删除都在本机管理页完成。配置仅存在私有 platform.json，由 Connector 用机器身份同步云端元数据；本地 IP、端口不会上传，服务密码只以 Space 密钥加密后上传。注册请求先冻结并持久化正文，响应丢失后可幂等重试；删除标记在断网后保留，先停止本地映射，再重试清理云端。Connector 未绑定时也可新增、编辑和删除服务，选择共享的服务会在绑定后注册。云端用户中心不能修改服务。

### App 来源自动发现

Connector 发布的服务会自动出现在同账号 App 的来源页。用户在 App 首次使用时选择目录，
无需再次指定 remote access。各设备保留自己的目录范围。
服务编辑器可配置 HTTP/HTTPS、基础路径及 HTTPS 服务的真实 TLS 域名。
明确启用“让同账号设备优先通过局域网连接”后，同步局域网 HTTPS 地址和可信证书
SHA-256 指纹；入口路径须与服务基础路径一致。指纹应从受信服务配置取得。
此元数据不包含实际转发目标配置。SMB 当前仍仅远程，安全本地通道单独实施。

编辑器中的常用软件预置会填好类型和默认端口。每个服务会显示用途（搜索、下载、观看、其他）：媒体服务器和文件共享用于观看；MCP 服务由 Connector 查询用途（先看 initialize 结果中的 `_meta["openplayx.com/categories"]`，没有则按工具名推断），也可以手动选择。对于负责下载的 MCP 服务，还可以选择下载完成后在哪个 SMB、WebDAV 或 SFTP 服务的哪个文件夹里观看（SMB 从共享名开始填写）。请把下载目录放在已共享的目录里，这样 App 能直接播放下载完成的文件。平台 API 支持后，这两项会自动同步。

服务编辑器还可填写媒体账号（用户名、密码，SMB 另有域；Plex 只填 X-Plex-Token，MCP 服务只填 Bearer Token，都按密码方式同步），结构与 App 来源同步一致。服务类型与 App 支持远程访问的类型一致：SMB、SFTP、WebDAV、Jellyfin、Emby、Plex、MCP（App 把 MCP 服务加入 AI → 外部能力；基础路径填 MCP 端点，如 `/mcp`）。SFTP 可以使用 22 端口，SSH 不会作为普通 TCP 服务发布。FTP 被动模式需要额外的数据端口，因此不提供。
用户名和域明文同步；密码只在经 Space 密钥端到端加密后同步，格式与 App 来源密码相同，
API 只保存、无法解密。Connector 获得 Space 密钥的方式与手机配对一致：绑定二维码（`v=2`）
携带 X25519 公钥，批准的 App 用它封装 Space 密钥。已绑定的 Connector 在「设置 → 密码同步 →
授权密码同步」生成二维码，由 App 扫码，或把二维码下方的配对链接复制到 App。只输入配对码可以绑定，但不会传递密钥。
明文密码和 Space 密钥只保存在 Connector 私有的 0600 `platform.json`，本机管理页不回显已保存密码。

## 桌面常驻入口（macOS / Windows / Linux）

macOS 应用常驻顶部菜单栏，Windows 常驻系统托盘；支持 StatusNotifier/AppIndicator 的 Linux 桌面也提供托盘图标。菜单显示绑定与传输状态、版本，并提供打开管理页、查看日志、登录时启动和退出 Connector。关闭网页会保留后台服务；从菜单或网页退出会停止服务和常驻图标。重复打开不会创建第二个服务或托盘。登录时启动默认关闭，启用后不自动打开浏览器。

Linux 解压对应架构的包后，运行 `sh deploy/desktop/install-linux.sh`，即可安装当前用户的应用菜单入口；菜单支持打开与退出。直接运行 `./openplayx-connector desktop` 也可启动桌面模式。GNOME 可能需要安装或启用 AppIndicator 扩展；没有托盘宿主时会给出提示，仍可使用网页和应用菜单的退出动作。无桌面的 NAS/服务器继续使用 `serve` 或 systemd，不依赖桌面会话或 GTK。卸载桌面入口使用同一脚本的 `--uninstall`，保留配置与账号绑定。

本机控制命令：`openplayx-connector desktop --action status|open|stop`，可附加 `--config-dir DIR`。`--no-browser` 保留托盘但不打开网页；`--no-tray` 仅启动后台服务，供原生 macOS 外壳或显式无托盘运行使用。

## 空间统一授权

设备加入 Space 后会自动获得空间内托管 Relay 媒体服务的访问权，每台设备使用独立凭据；撤销设备会同时收回同步与网络访问权限。空间管理员负责批准加入和管理 Connector。已有账号资源需显式确认后迁入空间。请先更新 Relay 和 Connector，再发布 API 与 App；空间节点策略使用 schemaVersion 2，旧账号策略保留版本 1。手动导入的自建连接继续独立保留。

## 解绑与重新绑定

在本机管理页「设置 → 平台账号」点击「解绑 Connector」并确认。Connector 会请求中心撤销自己的机器凭据、Relay 凭据和已发布服务，停止本机远程通道，清除本机绑定及节点缓存。本地服务地址、名称和启停设置会保留；但不再共享；重新绑定 Space 后，由你选择要共享哪些服务。解绑会中断通过本 Connector 进行的远程播放，不修改 NAS 上的文件或 SMB 账号。

中心需先支持 `POST /v1/remote-access/connector/unbind`，再更新 Connector。中心不可用或不支持该接口时会报错并保留绑定，不能仅清除本地状态后声称云端解绑完成。旧凭据已被撤销而返回 401 时，可以继续清理本机绑定，以处理解绑响应丢失后的重试。

## 使用匿名 Space 扫码绑定

在 Connector 管理页输入设备名称并生成配对码，然后在手机 App「设置 → 同步空间 → 绑定 Connector」扫描网页二维码、粘贴二维码下方的配对链接，或输入十位配对码。App 从中心读取 Connector 名称，显示目标 Space 和配对码；由当前空间管理员核对并确认后，Connector 自动领取机器身份，并发布你选择共享的服务。此流程不需要邮箱。二维码只包含短期配对码，不含机器领取证明、会话或恢复密钥。成员设备不能批准绑定。网页的邮箱确认链接保留为另一个入口。

## 线上与开发者测试环境

本机管理页「设置 → 服务环境」可选择「线上环境」（`https://api.openplayx.com`）或「开发者测试环境」（`https://api-local.openplayx.com`）。切换会停止当前本机 Relay 通道，并在当前进程立即生效；本机管理密码不变。原环境的云端绑定不会被撤销，切回后自动读取原来的配置。

旧的 `platform.json` 保留为线上环境，测试环境使用 `platform-test.json`，选择记录保存在 `platform-environment.json`。每套配置分别保存机器凭据、空间归属、服务注册、节点和配置版本，文件保持私有权限。首次进入另一环境时只复制本地服务地址、名称和启停设置作为草稿，重新生成本地标识，不复制凭据、待批准配对或云端服务 ID。这些草稿不会自动共享，需要在该环境中重新选择。

测试环境配对请使用 App 中的测试服务器（api-local），切换 App 后按提示重启，再用该测试 Space 的管理员设备扫码确认。配对二维码只携带短期配对码，不会自动更改手机环境。测试环境不显示线上邮箱确认链接。预注册文件须明确填写测试 API 地址；线上或未标注来源的旧文件不会在测试环境领取。解绑只作用于当前环境。

浏览器写操作携带页面所见的环境标识；其他标签页已切换环境时，旧页面的解绑、服务更新等操作会被拒绝，刷新后才可继续。
