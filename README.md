<p align="center">
  <img src="resources/icon.svg" width="104" alt="Radio Desktop logo">
</p>
<h1 align="center">Radio Desktop</h1>
<p align="center">Internet radio and podcasts, at home on your desktop.</p>
<p align="center">
  <a href="LICENSE"><img alt="License: GPL v3" src="https://img.shields.io/badge/license-GPL--3.0-blue"></a>
  <img alt="Platforms: macOS, Linux and Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey">
  <img alt="Go and React" src="https://img.shields.io/badge/built_with-Go%20%2B%20React-00ADD8">
</p>
<p align="center">English · <a href="README.zh-CN.md">简体中文</a></p>

Browse stations around the world, find a favorite, and keep listening from the system tray. Radio Desktop is the GUI sibling of [radio-cli](https://github.com/hmgle/radio-cli), built with Go, React, and [MyGo](https://github.com/egoist/mygo). It uses your system WebView for audio: no external player, mpv, or FFmpeg installation is required for everyday listening.

![Radio Desktop station browser in the light theme on Linux](docs/images/stations-light.png)

## Features

- **A local radio catalog.** Search the [Radio Browser](https://www.radio-browser.info/) directory by station name, country, language, or tag. Filter by bitrate and sort by popularity, votes, name, bitrate, or randomly (one sample of up to 50, replaced with Shuffle). A small initial catalog is followed by a full background sync.
- **Built-in podcasts & live subtitles.** Discover shows, channels, and episodes via categorized Apple Podcasts search (Top Results, Shows, Channels, and Episodes with horizontal scrollable shelves), 19 regional category charts, or random picks; subscribe via RSS/Atom (with streaming parsing for large feeds), Apple URLs, or podcast homepages; organize episodes across Inbox, Continue, Saved, History, and Queue; download episodes for offline Range playback; use chapters, timestamped bookmarks, timed VTT/SRT subtitles (RSS, local import/export, or optional on-device progressive ASR via an in-app native `sherpa-onnx` + Silero VAD worker that decodes common formats such as MP3 and AAC-LC without Python or `uv`, plus a floating live subtitle bar and searchable transcript panel), playback speed (0.5x–3.0x), per-show skip/cleanup settings, sleep at end of episode, and OPML 2.0 import/export.
- **Your own collection.** Favorites, recently played stations, custom stations, and quick playback of a stream URL. Delisted favorites and history remain accessible.
- **Live track information.** ICY titles and artwork when supplied by the broadcaster, plus an expanded station details view. Metadata follows stream changes and disconnects while paused.
- **Desktop controls, CLI, MCP & Agent Skills.** System tray, media play/pause keys, and Now Playing integration where supported; control playback, subscribe to NDJSON status updates, and query your local library in the background via `radio-desktop ctl` / `radioctl` without stealing window focus; expose read-only (or opt-in playback/library) tools to AI agents over stdio with `radio-desktop mcp`, paired with built-in [Agent Skills](docs/agent-skills.md) (`skills/radio-desktop-*`) for safe playback guards, podcast transcript summaries, and library curation.
- **Deep links & shareable links.** Open and copy `radiodesktop://` links for radio stations, custom streams, podcast shows, and timestamped podcast episodes, with private-network SSRF guards and explicit host confirmation for unknown external sources.
- **Desktop captions & Zen mode.** View synced podcast transcripts in a distraction-free in-app Zen mode (`Z` / fullscreen / optional keep-display-awake) or an always-on-top desktop caption overlay with remembered visibility, style presets, click-through lock, and optional global shortcuts.
- **Comfortable listening.** Volume memory, playback fades, startup restore options, and a sleep timer.
- **Network proxy settings.** Automatic system proxy, a manual HTTP/HTTPS/SOCKS5 proxy, or direct connections for the catalog, playback, artwork, and track information. Restart after applying a change.
- **Make it yours.** English and Simplified Chinese, light/dark/system themes, keyboard navigation, and optional playback animations.

MP3, AAC, and HLS playback depends on the system WebView and installed codecs. HLS uses native support when available, with bundled hls.js as a fallback; Manual and Direct proxy modes prefer hls.js when supported. Some stations may be unavailable or restricted in your region. See [network proxies](docs/user-guide.md#network-proxies) for configuration and platform limits.

<details>
<summary>Settings</summary>

![Radio Desktop settings in English on Linux](docs/images/settings.png)

Screenshots show the Linux desktop application; native controls vary by platform. See [screenshot notes](docs/images/README.md).
</details>

## Get started

Download a package for your platform from [GitHub Releases](https://github.com/hmgle/radio-desktop/releases/latest). macOS packages are disk images. Linux offers `.deb`, `.rpm`, or a tarball plus a separate `install.sh`; Windows x64 offers unsigned `.exe` installers and `install.ps1`. To build from source, follow the steps below.

Prebuilt packages support **Linux x86_64**, **macOS Apple Silicon (arm64) and Intel (x86_64)**, and **Windows x64**. On macOS, choose `radio-desktop-<version>-arm64.dmg` for Apple Silicon or `radio-desktop-<version>-amd64.dmg` for Intel. Other architectures can build from source. On Windows, run `radio-desktop-setup-<version>-amd64.exe`. Windows GUI playback and installation still need validation on a real machine.

Each release includes a matching source archive, signed update manifests (`update-*.json`) and deltas, and `SHA256SUMS`. Download the checksum file and the packages you need into one directory, then verify the matching entries before installation (`sha256sum --ignore-missing --check SHA256SUMS` on Linux, or `shasum -a 256 <file>` on macOS). On Windows, compare `Get-FileHash <file> -Algorithm SHA256` with the corresponding checksum. Writable installations (macOS app bundles, Windows per-user installs, and Linux `install.sh` user installs) support signed in-app updates via **Check for Updates…** or **Settings → Software updates**; system package installs (`.deb` / `.rpm`) update via your package manager.

**First launch on macOS.** Drag `radio-desktop.app` to Applications. For releases without Developer ID signing and Apple notarization (including 0.7.0), Gatekeeper may say “Apple cannot check it for malicious software.” Only if you trust the source and the DMG checksum matches, follow [Apple’s instructions](https://support.apple.com/en-us/102445) under **System Settings → Privacy & Security → Open Anyway** after the first launch attempt. If the checksum differs or macOS reports malware or damage, stop. You can also build from source below.

For a Linux user-level installation (supports in-app updates), download both `install.sh` and the matching tarball, review the script, then run `sh ./install.sh ./radio-desktop-0.7.0-linux-amd64.tar.gz`. Debian/Ubuntu users can install the `.deb` with `sudo apt install ./radio-desktop_0.7.0_amd64.deb`, and Fedora/RHEL-based distributions can install the `.rpm` with `sudo dnf install ./radio-desktop-0.7.0-1.x86_64.rpm`.

Build from source using **Go 1.27.3 or newer** and **Bun 1.4.2** (the version used in CI):

```sh
bun install --frozen-lockfile
bun run dev
```

Windows requires the [Microsoft Edge WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/); install the Evergreen Runtime if it is missing. The app installer does not bundle it.

Run these commands from a checkout of this repository. On macOS, install Xcode Command Line Tools (`xcode-select --install`). On Linux, install the runtime libraries first:

```sh
# Debian / Ubuntu
sudo apt install libwebkit2gtk-4.1-0 libgtk-3-0 libpulse0
# Fedora
sudo dnf install webkit2gtk4.1 gtk3 pulseaudio-libs
```

To produce a desktop package:

```sh
bun run build
```

Output goes into `build/<platform>-<architecture>/`. macOS builds produce an `.app` and `.dmg`; Linux builds produce an executable, `.deb`, `.rpm`, tarball, `PKGBUILD`, and a separate `install.sh`; Windows builds produce an executable and an NSIS `.exe` installer (plus `install.ps1` and signed update manifests/archives when `MYGO_UPDATER_PRIVATE_KEY` is provided). MyGo downloads NSIS on Windows if it is not installed. Build on the target OS for the simplest setup. See the [development guide](docs/development.md) for checks and packaging details.

## Start listening

1. Wait for the initial catalog, or select **Update catalog** in the sidebar.
2. Search or filter the list, then click a station to play. Use the heart to save a favorite.
3. Open **Play URL** to try a direct MP3/AAC/HLS stream, **Add station** to save one, or switch to **Podcasts** in the sidebar to discover, subscribe, queue, and download shows.
4. Open **Settings** to choose a language, theme, startup behavior, and close behavior. Closing the window hides it to the tray by default; use **Quit** in the tray or app menu to exit.

See the [user guide](docs/user-guide.md) ([中文](docs/user-guide.zh-CN.md)) for shortcuts, backup instructions, network behavior, and troubleshooting.

For local transcription of HE-AAC, Opus, or HLS episodes, see [when to configure FFmpeg](docs/user-guide.md#ffmpeg-for-podcast-transcription).

To connect Radio Desktop to AI agents via MCP, CLI, and built-in [Agent Skills](skills/README.md), see the [Agent Skills guide](docs/agent-skills.md) ([中文](docs/agent-skills.zh-CN.md)).

## How it works

```mermaid
flowchart LR
  UI[React interface] <-->|Typed MyGo IPC| Service[Go application service]
  UI --> Player[WebView audio / hls.js]
  Service <--> DB[(Local SQLite catalog and preferences)]
  Service <--> Directory[Radio Browser API]
  Service --> ICY[ICY metadata connection]
  Player --> Streams[Station streams]
  ICY --> Streams
  Service --> Desktop[Tray / media controls / Now Playing]
```

Search, favorites, and history are stored locally. Listening needs an internet connection; Radio Browser receives a station click report when a directory station starts playing. Stream and artwork providers receive the requests needed for playback. See [network and local data](docs/user-guide.md#network-and-local-data).

## Contributing

Bug reports, translations, and focused pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) for setup, tests, and reporting guidance. Existing changes are recorded in the [changelog](CHANGELOG.md) (Chinese).

## License and credits

Radio Desktop's original code and documentation are licensed under **GPL-3.0-only**. See [LICENSE](LICENSE). Copyright © 2026 hmgle and Radio Desktop contributors.

Third-party components and artwork retain their own licenses; see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). Station logos, track artwork, and broadcasts belong to their respective owners and are not covered by the application license.

Thanks to [Radio Browser](https://www.radio-browser.info/) for the station directory, [MyGo](https://github.com/egoist/mygo) for the desktop framework, [radio-cli](https://github.com/hmgle/radio-cli) for catalog and playback ideas, and [mygo-cloudmusic](https://github.com/egoist/mygo-cloudmusic) for desktop integration patterns.
