<p align="center"><img src="resources/icon.svg" width="104" alt="Radio Desktop 标志"></p>
<h1 align="center">Radio Desktop</h1>
<p align="center">在桌面上，收听网络电台与播客，支持离线音频与实时字幕。</p>
<p align="center">
  <a href="LICENSE"><img alt="GPL v3 许可证" src="https://img.shields.io/badge/license-GPL--3.0-blue"></a>
  <img alt="macOS、Linux 和 Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey">
  <img alt="Go 和 React" src="https://img.shields.io/badge/built_with-Go%20%2B%20React-00ADD8">
</p>
<p align="center"><a href="README.md">English</a> · 简体中文</p>

在一个轻量桌面应用中浏览全球网络电台、订阅并离线下载播客、查看本地实时字幕与沉浸视图，并可通过系统托盘、深链、命令行或 MCP 在后台控制播放。Radio Desktop 是 [radio-cli](https://github.com/hmgle/radio-cli) 的 GUI 姊妹项目，采用 Go、React 和 [MyGo](https://github.com/egoist/mygo)，日常收听使用系统 WebView 播放音频，无需安装外部播放器、mpv 或 FFmpeg。

![Linux 浅色主题的电台列表](docs/images/stations-zh-CN.png)

## 功能

- **网络电台与本地目录**：同步 [Radio Browser](https://www.radio-browser.info/) 目录到本地 SQLite，离线快速按名称、国家/地区、语言、标签、码率筛选或随机抽样（单次最多 50 台）；支持收藏、最近播放（保留已下架电台）、自定义电台、直链试听以及实时 ICY 曲名与封面。
- **播客与离线收听**：支持 Apple Podcasts 分类聚合搜索、19 个分类榜单与随机发现；支持 RSS/Atom（流式解析超大源并自动回退 Apple 目录）、Apple 链接或官网订阅；提供收件箱、继续收听、稍后收听、历史与队列；支持 HTTP Range 断点续传下载与本地回环离线播放、存储上限治理与一键清理，以及 0.5x–3.0x 倍速、章节、时间戳书签、按节目独立设置和 OPML 2.0 导入导出。
- **实时字幕、沉浸模式与桌面字幕**：支持 RSS `<podcast:transcript>`、本地 `.vtt`/`.srt` 导入导出，以及通过独立原生 `sherpa-onnx` + Silero VAD 工作进程按需运行的本地渐进式转写（内置 MP3、AAC-LC 等解码，无需 Python/`uv`）；提供悬浮实时字幕条（`C`）、窗口内大字号沉浸模式（`Z`，支持全屏与可选屏幕常亮）以及独立置顶鼠标穿透桌面字幕窗口。
- **桌面集成、深链与后台控制**：支持系统托盘、媒体键、Now Playing、睡眠定时器（含本集结束）及 `radiodesktop://` 分享深链（含私网 SSRF 拦截与未知主机确认）。在 **Linux 与 macOS** 上可通过 `radio-desktop ctl` / `radioctl` 无焦点后台控播、订阅 NDJSON 状态流与检索本地库，并通过 stdio `radio-desktop mcp` 搭配内置 [Agent Skills](docs/agent-skills.zh-CN.md)（`skills/radio-desktop-*`）接入 AI Agent。（*Windows 本地控制 IPC 传输暂未支持。*）
- **网络代理、更新与个性设置**：支持自动跟随系统、手动 HTTP/HTTPS/SOCKS5 代理或直连（覆盖目录、播放、封面与元数据，应用后重启生效）；中英文界面、浅色/深色/跟随系统主题、键盘导航，以及面向可写目录安装的 Ed25519 签名应用内更新。

MP3、AAC、HLS 的支持取决于系统 WebView 和编解码器。HLS 优先使用系统支持，否则尝试内置 hls.js；手动代理与直连模式在支持时优先使用 hls.js。部分电台可能失效或有地区限制。代理配置与平台限制见[网络代理说明](docs/user-guide.zh-CN.md#网络代理)。

<details>
<summary>更多截图：播客与实时字幕、设置界面</summary>

![Linux 中文播客收听库、离线播放与实时字幕条](docs/images/podcasts-zh-CN.png)

![Linux 中文设置界面](docs/images/settings-zh-CN.png)

截图来自 Linux 桌面应用，原生窗口控件因平台而异。见[截图说明](docs/images/README.md)。
</details>

## 安装与启动

从 [GitHub Releases](https://github.com/hmgle/radio-desktop/releases/latest) 下载对应平台的安装包。macOS 提供磁盘映像，Linux 提供 `.deb`、`.rpm`，或 tarball 与单独的 `install.sh`，Windows x64 提供未签名的 `.exe` 安装包与 `install.ps1`。源码构建方法如下。

预编译安装包支持 **Linux x86_64**、**macOS Apple Silicon（arm64）与 Intel（x86_64）** 和 **Windows x64**。macOS 用户按芯片选择：Apple Silicon 下载 `radio-desktop-<版本>-arm64.dmg`，Intel 下载 `radio-desktop-<版本>-amd64.dmg`。其他架构可从源码构建。Windows 运行 `radio-desktop-setup-<版本>-amd64.exe`，图形界面播放和安装仍需实机验证。

每个版本随附对应源码、签名更新清单（`update-*.json`）/差分包及 `SHA256SUMS`。将校验文件与需要的安装包下载到同一目录：Linux 可运行 `sha256sum --ignore-missing --check SHA256SUMS`；macOS 使用 `shasum -a 256 <文件>`；Windows 使用 `Get-FileHash <文件> -Algorithm SHA256`，后两者需与校验文件中的对应条目比较。可写目录安装（macOS `.app`、Windows 每用户安装、Linux `install.sh` 用户目录安装）支持通过应用菜单「检查更新…」或「设置 → 软件更新」进行签名应用内自动更新；系统包管理器安装（`.deb` / `.rpm`）继续通过包管理器更新。

**macOS 首次启动**　将 `radio-desktop.app` 拖入「应用程序」。未使用 Developer ID 签名、未经 Apple 公证的版本（包括 0.7.0）首次打开时，可能提示「Apple 无法检查其是否包含恶意软件」。仅在信任来源且 DMG 校验值一致时，才按 [Apple 的说明](https://support.apple.com/zh-cn/102445)，在尝试打开后前往「系统设置 → 隐私与安全性 → 仍要打开」。如果校验值不符，或系统明确报告恶意软件或文件损坏，请停止安装。也可按下文从源码构建。

Linux 用户目录安装（支持应用内自动更新）需同时下载 `install.sh` 和对应 tarball，审阅脚本后运行 `sh ./install.sh ./radio-desktop-0.7.0-linux-amd64.tar.gz`。Debian/Ubuntu 用户可运行 `sudo apt install ./radio-desktop_0.7.0_amd64.deb`，Fedora/RHEL 系发行版可运行 `sudo dnf install ./radio-desktop-0.7.0-1.x86_64.rpm`。

安装 **Go 1.27.3 或更新版本**及 **Bun 1.4.2**（与 CI 一致），在项目检出目录执行：

```sh
bun install --frozen-lockfile
bun run dev
```

Windows 需要 [Microsoft Edge WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/)；若缺失，请安装 Evergreen Runtime。应用安装包不内置此运行库。

macOS 需要 Xcode Command Line Tools（`xcode-select --install`）。Linux 先安装运行库：

```sh
# Debian / Ubuntu
sudo apt install libwebkit2gtk-4.1-0 libgtk-3-0 libpulse0
# Fedora
sudo dnf install webkit2gtk4.1 gtk3 pulseaudio-libs
```

生成桌面安装包：

```sh
bun run build
```

产物位于 `build/<平台>-<架构>/`。macOS 生成 `.app` 和 `.dmg`，Linux 生成可执行文件、`.deb`、`.rpm`、tarball、`PKGBUILD` 和单独的 `install.sh`，Windows 生成可执行文件和 NSIS `.exe` 安装包（配置 `MYGO_UPDATER_PRIVATE_KEY` 时还会生成签名更新清单、差分包与 `install.ps1`）；Windows 未安装 NSIS 时，MyGo 会自动下载。建议在目标系统构建。详见[开发指南](docs/development.md)（英文）。

## 开始收听

1. 等待首次目录加载，或点击侧栏的「更新目录」。
2. 搜索、筛选并点击电台播放，点击爱心收藏。
3. 「播放链接」可以临时试听 MP3/AAC/HLS 直链，「添加电台」可长期保存；切换到侧栏「播客」分区即可发现、订阅、排队、离线下载并查看实时字幕。
4. 在「设置」中调整语言、主题、启动/关闭行为、字幕、存储上限与网络代理。默认关闭窗口后隐藏到托盘继续播放；通过托盘或应用菜单中的「退出」结束程序。

## 文档导航

- [用户指南](docs/user-guide.zh-CN.md)（[English](docs/user-guide.md)）— 电台、播客、首次本地转写、[HE-AAC/Opus/HLS 转写 FFmpeg 配置](docs/user-guide.zh-CN.md#为播客转写配置-ffmpeg)、沉浸模式与桌面字幕、深链、快捷键、离线存储与备份、网络代理及常见问题。
- [Agent Skills 使用指南](docs/agent-skills.zh-CN.md)（[English](docs/agent-skills.md)）— 通过 `radio-desktop mcp`、`radio-desktop ctl` 与内置 [Agent Skills](skills/README.md) 接入 AI Agent（Linux / macOS）。
- [开发与架构指南](docs/development.md)（英文）— 详细[专题架构图](docs/development.md#architecture)、[模块地图](docs/development.md#source-map)、检查命令与打包说明。
- [更新日志](CHANGELOG.md) · [贡献指南](CONTRIBUTING.md)（英文）

## 架构

```mermaid
flowchart LR
  MainUI["主窗口\nReact / Zustand + WebView Audio / hls.js"]
  Overlay["桌面悬浮字幕\n（独立窗口）"]
  Service["Go 应用服务\n目录 · 播客 · 网络 · ICY · 本地控制"]
  Storage[("本地数据\nSQLite v5 · 离线音频 · 字幕缓存 · 模型")]
  Worker["独立语音 Worker\n(sherpa-onnx + Silero VAD)"]
  Net["外部网络服务\nRadio Browser · 音频流 · RSS / Apple · 更新"]
  Desktop["桌面与系统集成\n托盘 · 媒体键 · Now Playing · radiodesktop://"]
  Control["后台控制（Linux / macOS）\nctl / radioctl · mcp · Agent Skills"]

  MainUI <-->|MyGo IPC / 控播桥接 / Fetch 与本地 Range| Service
  MainUI -->|WebView 直连音频流| Net
  Service -->|转发字幕帧| Overlay
  Service <--> Storage
  Service <--> Worker
  Service <--> Net
  Service <--> Desktop
  Control -->|用户私有 Unix IPC| Service
```

电台目录、收藏、历史、播客元数据与偏好保存在本地 SQLite v5（`radio.db`），离线播客音频、字幕缓存与可选语音模型则分目录存放于磁盘。缓存浏览与**已下载播客单集**支持离线使用；收听直播电台、未下载播客、同步目录及上报点击（目录电台起播时向 Radio Browser 上报一次）需要网络连接。隐私与备份见[网络与本地数据](docs/user-guide.zh-CN.md#网络与本地数据)，播放网络路径、转写字幕管线及外部控制与深链专题图见[开发指南架构章节](docs/development.md#architecture)。

## 参与贡献

欢迎问题反馈、翻译和聚焦的 Pull Request。请先阅读[贡献指南](CONTRIBUTING.md)（英文）；历史变更见[更新日志](CHANGELOG.md)。

## 许可证与致谢

项目原创代码与文档采用 **GPL-3.0-only**，完整条款见 [LICENSE](LICENSE)。Copyright © 2026 hmgle and Radio Desktop contributors。

第三方组件与素材保留各自许可证，见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。电台台标、曲目封面和广播内容属于各自权利人，不受应用许可证授权。

感谢 [Radio Browser](https://www.radio-browser.info/)、[MyGo](https://github.com/egoist/mygo)、[radio-cli](https://github.com/hmgle/radio-cli) 和 [mygo-cloudmusic](https://github.com/egoist/mygo-cloudmusic) 提供目录服务、框架与设计参考。
