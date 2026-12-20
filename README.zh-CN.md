<p align="center"><img src="resources/icon.svg" width="104" alt="Radio Desktop 标志"></p>
<h1 align="center">Radio Desktop</h1>
<p align="center">在桌面上，收听世界各地的网络电台与播客。</p>
<p align="center">
  <a href="LICENSE"><img alt="GPL v3 许可证" src="https://img.shields.io/badge/license-GPL--3.0-blue"></a>
  <img alt="macOS、Linux 和 Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey">
  <img alt="Go 和 React" src="https://img.shields.io/badge/built_with-Go%20%2B%20React-00ADD8">
</p>
<p align="center"><a href="README.md">English</a> · 简体中文</p>

Radio Desktop 是 [radio-cli](https://github.com/hmgle/radio-cli) 的 GUI 姊妹项目，采用 Go、React 和 [MyGo](https://github.com/egoist/mygo)，使用系统 WebView 播放音频。日常收听无需安装外部播放器、mpv 或 FFmpeg。

![Linux 浅色主题的电台列表](docs/images/stations-zh-CN.png)

## 功能

- **本地电台目录**：同步 [Radio Browser](https://www.radio-browser.info/) 目录到 SQLite，先获取热门电台，再后台同步完整目录。支持名称、国家/地区、语言、标签搜索，以及码率筛选和多种排序；随机排序单次最多 50 台，点击「换一批」重新抽样。
- **内置播客与本地实时字幕**：支持 Apple Podcasts 分类聚合搜索（按最佳结果、节目、频道、单集分区展示，支持横向滚轮/箭头翻页与频道下钻）、19 个分类榜单、地区切换与随机发现；支持 RSS/Atom（流式解析超大源）、Apple 链接或播客官网自动发现并预览订阅；提供收件箱、继续收听、稍后收听、历史与队列视图；支持离线断点续传下载、章节、时间戳书签、VTT/SRT 同步字幕（支持 RSS、本地导入/导出，以及应用内按需一键安装的原生 `sherpa-onnx` + Silero VAD 渐进式实时语音字幕，无需 Python/`uv`，内置 MP3、AAC-LC 等常见格式的解码器，配悬浮字幕条与全文搜索）、0.5x–3.0x 倍速、按节目跳过片头片尾与自动清理、本集结束休眠以及 OPML 2.0 导入导出。
- **个人收藏**：收藏、最近播放、自定义电台及直接播放流链接；收藏和历史中保留已下架电台。
- **曲目信息**：显示电台提供的 ICY 曲名、封面和电台详情；切流重置旧信息，暂停断开元数据连接。
- **桌面集成、后台控制、MCP 与 Agent Skills**：支持系统托盘、媒体播放/暂停键与 Now Playing；支持通过 `radio-desktop ctl` / `radioctl` 在后台不抢占焦点地控制播放、订阅 NDJSON 状态流及查询本地库，并通过 `radio-desktop mcp` 为 AI Agent 提供默认只读（可按需开启播放/库写入）的 stdio MCP 工具，配套仓库内置的 [Agent Skills](docs/agent-skills.zh-CN.md)（`skills/radio-desktop-*`）补齐安全行为规范、播客字幕总结与库编排能力。
- **深链与分享链接**：支持注册、打开与复制 `radiodesktop://` 电台、自定义流、播客节目与带时间戳的单集链接，内置私网/本机 SSRF 拦截与未知外部源主机确认。
- **桌面悬浮字幕与沉浸模式**：复用本地字幕管线提供窗口内大字号沉浸模式（Zen Mode，快捷键 `Z`、全屏与可选屏幕常亮）以及独立置顶桌面悬浮字幕窗口（手动开关并记忆状态、样式定制、鼠标穿透锁定与可选全局快捷键）。
- **收听体验**：音量记忆、淡入淡出、启动恢复、睡眠定时器。
- **网络代理**：自动跟随系统、手动 HTTP/HTTPS/SOCKS5 代理或直连，覆盖目录、播放、封面和曲目信息；应用更改后重启生效。
- **个性设置**：中英文界面、浅色/深色/跟随系统主题、键盘导航与可关闭的播放动效。

MP3、AAC、HLS 的支持取决于系统 WebView 和编解码器。HLS 优先使用系统支持，否则尝试内置 hls.js；手动代理与直连模式在支持时优先使用 hls.js。部分电台可能失效或有地区限制。代理配置与平台限制见[网络代理说明](docs/user-guide.zh-CN.md#网络代理)。

<details>
<summary>设置界面</summary>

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
3. 「播放链接」可以临时试听 MP3/AAC/HLS 直链，「添加电台」可长期保存；切换到侧栏「播客」分区即可发现、订阅、排队并离线下载播客节目。
4. 在「设置」中调整语言、主题、启动和关闭行为。默认关闭窗口后隐藏到托盘继续播放；通过托盘或应用菜单中的「退出」结束程序。

[用户指南](docs/user-guide.zh-CN.md)介绍快捷键、备份、网络行为与故障排查，也提供[英文版](docs/user-guide.md)。

如需在本地转写 HE-AAC、Opus 或 HLS 格式的单集，请参阅[为播客转写配置 FFmpeg](docs/user-guide.zh-CN.md#为播客转写配置-ffmpeg)。

如需通过 MCP、CLI 与内置 [Agent Skills](skills/README.md) 将 Radio Desktop 接入 AI Agent，请参阅 [Agent Skills 使用指南](docs/agent-skills.zh-CN.md)（[English](docs/agent-skills.md)）。

## 架构

```mermaid
flowchart LR
  UI[React 界面] <-->|MyGo 类型化 IPC| Service[Go 应用服务]
  UI --> Player[WebView audio / hls.js]
  Service <--> DB[(SQLite 目录与偏好)]
  Service <--> Directory[Radio Browser API]
  Service --> ICY[ICY 元数据连接]
  Player --> Streams[电台音频流]
  ICY --> Streams
  Service --> Desktop[托盘 / 媒体键 / Now Playing]
```

搜索、收藏、历史保存在本地。收听需要网络；目录电台成功起播时会向 Radio Browser 上报一次点击。电台和封面提供方会收到相应请求。详见[网络与本地数据](docs/user-guide.zh-CN.md#网络与本地数据)。

## 参与贡献

欢迎问题反馈、翻译和聚焦的 Pull Request。请先阅读[贡献指南](CONTRIBUTING.md)（英文）；历史变更见[更新日志](CHANGELOG.md)。

## 许可证与致谢

项目原创代码与文档采用 **GPL-3.0-only**，完整条款见 [LICENSE](LICENSE)。Copyright © 2026 hmgle and Radio Desktop contributors。

第三方组件与素材保留各自许可证，见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。电台台标、曲目封面和广播内容属于各自权利人，不受应用许可证授权。

感谢 [Radio Browser](https://www.radio-browser.info/)、[MyGo](https://github.com/egoist/mygo)、[radio-cli](https://github.com/hmgle/radio-cli) 和 [mygo-cloudmusic](https://github.com/egoist/mygo-cloudmusic) 提供目录服务、框架与设计参考。
