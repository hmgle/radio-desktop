<p align="center">
  <img src="resources/icon.svg" width="104" alt="Radio Desktop logo">
</p>
<h1 align="center">Radio Desktop</h1>
<p align="center">Internet radio, podcasts, offline audio, and live captions on your desktop.</p>
<p align="center">
  <a href="LICENSE"><img alt="License: GPL v3" src="https://img.shields.io/badge/license-GPL--3.0-blue"></a>
  <img alt="Platforms: macOS, Linux and Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-238636">
  <img alt="Go and React" src="https://img.shields.io/badge/built_with-Go%20%2B%20React-00ADD8">
</p>
<p align="center">English · <a href="README.zh-CN.md">简体中文</a></p>

Browse global radio stations, follow and download podcasts for offline listening, read synced on-device captions or Zen mode transcripts, and control playback from the tray, deep links, CLI, or MCP. Radio Desktop is the GUI sibling of [radio-cli](https://github.com/hmgle/radio-cli), built with Go, React, and [MyGo](https://github.com/egoist/mygo). Everyday listening uses your system WebView for audio—no external player, mpv, or FFmpeg installation is required.

![Radio Desktop station browser in the light theme on Linux](docs/images/stations-light.png)

## Features

- **Internet radio, timeshift & recording.** Sync the [Radio Browser](https://www.radio-browser.info/) directory into local SQLite for fast offline search and filtering by name, country, language, tag, bitrate, or random 50-station shuffle. Keep favorites, listening history (preserving delisted stations), custom stations, remote extended M3U playlist subscriptions with daily auto-refresh, direct stream URL previews, and live ICY track titles and artwork. Opt into **live radio timeshift** (`30–120 s` on-demand memory buffer, `-15s`/`+15s`/Back-to-live) and **live radio recording** (record from now, pre-roll `15/30/60 s` or current listen point, or save up to the last `30 s` heard as a clip; crash-safe M4A via FFmpeg with pure-Go WAV fallback, automatic startup recovery, and a dedicated **Recordings** library reusing playback progress, bookmarks, transcription, and offline translation).
- **Podcasts & offline listening.** Discover shows, channels, and episodes via categorized Apple Podcasts search, 19 regional Top 200 category charts (with progressive scroll loading, rank range jump, hide-subscribed filter, and scroll/focus restoration), or single-shuffle random picks; subscribe via RSS/Atom (streaming parser with Apple directory fallback), Apple URLs, or podcast homepages; organize across Inbox, Continue, Saved, History, and Queue; download episodes with HTTP Range resume for offline local playback, storage quotas, and one-click cleanup; use 0.5x–3.0x speed, chapters, timestamped bookmarks, per-show rules, and OPML 2.0 import/export.
- **Live subtitles, offline bilingual translation, Zen mode & desktop captions.** Follow RSS `<podcast:transcript>`, imported `.vtt`/`.srt` files, optional on-device progressive transcription for podcasts and local audio, or **delayed synchronized live radio captions** (configurable 4–20 s buffer so on-device ASR finishes before audio plays, with built-in native MP3/ICY decoding and optional FFmpeg fallback for AAC/HLS/Opus) via an isolated native `sherpa-onnx` + Silero VAD worker (no Python or `uv`). Translate podcast, local audio, and live radio captions completely offline (English ↔ Simplified Chinese) via a bundled native Rust worker (`fxtranslate 0.5.0`) and on-demand Mozilla Firefox Translations `base-memory` models (MPL-2.0, full vocabulary, dual SHA-256 verification) with original, bilingual, or translated-only views and exports. Read captions with optional SenseVoice word-level highlighting in the floating live bar (`C`), full transcript (Episode Details), distraction-free in-app Zen mode (`Z` with fullscreen and optional keep-display-awake), or an independent always-on-top click-through desktop caption overlay.
- **Local audio playback.** Import local audio files (MP3, M4A, WAV, OGG, FLAC, Opus) in **Local Audio** to play directly from disk (read-only; original files are never modified, deleted, or counted against podcast download cleanup) while reusing resume progress, bookmarks, playback speed, sleep timer, local transcription, and offline bilingual captions.
- **Desktop, deep links & background control.** Integrate with the system tray, media keys, Now Playing, sleep timer (including End of episode), and `radiodesktop://` shareable deep links (with private-network SSRF guards and unknown-host confirmation). On **Linux and macOS**, control playback, stream NDJSON status, query your library without stealing focus via `radio-desktop ctl` / `radioctl`, and connect AI agents via stdio `radio-desktop mcp` paired with built-in [Agent Skills](docs/agent-skills.md) (`skills/radio-desktop-*`). *(Windows local control IPC transport is not yet supported.)*
- **Network proxies, updates & customization.** Automatic system proxy, manual HTTP/HTTPS/SOCKS5 proxy, or direct mode across catalog, playback, artwork, and metadata (restart after changing); English and Simplified Chinese UI; light/dark/system themes; keyboard navigation; and Ed25519-signed in-app updates for writable installs.

MP3, AAC, and HLS playback depends on the system WebView and installed codecs. HLS uses native support when available, with bundled hls.js as a fallback; Manual and Direct proxy modes prefer hls.js when supported. Some stations may be unavailable or restricted in your region. See [network proxies](docs/user-guide.md#network-proxies) for configuration and platform limits.

<details>
<summary>More screenshots: Podcasts & live subtitles, Settings</summary>

![Radio Desktop podcast library with offline audio and live subtitle bar in English on Linux](docs/images/podcasts-light.png)

![Radio Desktop settings in English on Linux](docs/images/settings.png)

Screenshots show the Linux desktop application; native controls vary by platform. See [screenshot notes](docs/images/README.md).
</details>

## Install

For everyday use, download a prebuilt package from [GitHub Releases](https://github.com/hmgle/radio-desktop/releases/latest) — **no Go, Bun, or developer tools are needed**. Prebuilt packages cover **macOS (Apple Silicon & Intel)**, **Linux x86_64**, and **Windows x64**; other architectures can [build from source](#build-from-source-optional).

- **macOS:** Download `radio-desktop-<version>-arm64.dmg` (Apple Silicon) or `radio-desktop-<version>-amd64.dmg` (Intel) and drag `radio-desktop.app` to **Applications**.
  - **First launch:** For releases without Developer ID signing and Apple notarization, Gatekeeper may say “Apple cannot check it for malicious software.” Only if you trust the source and the DMG checksum matches, follow [Apple’s instructions](https://support.apple.com/en-us/102445) under **System Settings → Privacy & Security → Open Anyway** after the first launch attempt. If the checksum differs or macOS reports malware or damage, stop.
- **Linux (x86_64):** Set `version` to the downloaded release number without the leading `v` before running these commands.
  - **Debian / Ubuntu (`.deb`):** `sudo apt install ./radio-desktop_${version}_amd64.deb` (updates via your package manager; dependencies are installed automatically).
  - **Fedora / RHEL (`.rpm`):** `sudo dnf install ./radio-desktop-${version}-1.x86_64.rpm` (updates via your package manager; dependencies are installed automatically).
  - **User-level install (supports in-app updates):** Download both `install.sh` and the matching tarball, review the script, then run `sh ./install.sh ./radio-desktop-${version}-linux-amd64.tar.gz`. Make sure the runtime libraries are installed first:
    ```sh
    # Debian / Ubuntu
    sudo apt install libwebkit2gtk-4.1-0 libgtk-3-0 libpulse0
    # Fedora
    sudo dnf install webkit2gtk4.1 gtk3 pulseaudio-libs
    ```
- **Windows (x64):** Run the unsigned `radio-desktop-setup-<version>-amd64.exe` installer (or use `install.ps1`). Windows GUI playback and installation still need validation on a real machine.
  - **Runtime requirement:** Windows requires the [Microsoft Edge WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/) (Evergreen Runtime). The app installer does not bundle it.

**Checksum verification & updates.** Each release includes `SHA256SUMS`, a matching source archive, and signed update manifests (`update-*.json`) and deltas. Put `SHA256SUMS` and your downloaded package in the same directory and verify before installing (`sha256sum --ignore-missing --check SHA256SUMS` on Linux, `shasum -a 256 <file>` on macOS, or `Get-FileHash <file> -Algorithm SHA256` on Windows). Writable installations (macOS `.app`, Windows per-user installs, and Linux `install.sh` user installs) support signed in-app updates via **Check for Updates…** or **Settings → About → Software updates**; system package installs (`.deb` / `.rpm`) update through your package manager.

## Start listening

1. Wait for the initial catalog, or select **Update catalog** in the sidebar.
2. Search or filter the list, then click a station to play. Use the heart to save a favorite.
3. Open **Play URL** to try a direct MP3/AAC/HLS stream, **Add station** to save one, **Subscriptions** under **Radio** to follow remote extended M3U playlists, or switch to **Podcasts** in the sidebar to discover, subscribe, queue, download, and caption shows.
4. Open **Settings** to choose a language, theme, startup/close behavior, subtitles, storage cap, and proxy. Closing the window hides it to the tray by default; use **Quit** in the tray or app menu to exit.

## Documentation

- [User guide](docs/user-guide.md) ([简体中文](docs/user-guide.zh-CN.md)) — radio, podcasts, first-time transcription setup, [FFmpeg for HE-AAC/Opus/HLS](docs/user-guide.md#ffmpeg-for-podcast-transcription), Zen mode & desktop captions, deep links, shortcuts, offline storage/backup, network proxies, and troubleshooting.
- [Agent Skills guide](docs/agent-skills.md) ([简体中文](docs/agent-skills.zh-CN.md)) — connecting AI agents via `radio-desktop mcp`, `radio-desktop ctl`, and built-in [Agent Skills](skills/README.md) (Linux and macOS).
- [Development guide](docs/development.md) — detailed [architecture diagrams](docs/development.md#architecture), [source map](docs/development.md#source-map), checks, and packaging.
- [Changelog](CHANGELOG.md) (Chinese) · [Contributing](CONTRIBUTING.md)

## How it works

```mermaid
flowchart LR
  MainUI["Main Window\nReact / Zustand + WebView Audio / hls.js"]
  Overlay["Desktop Caption Overlay\n(independent window)"]
  Service["Go Application Service\nCatalog · Podcasts · Network · ICY · Control"]
  Storage[("Local Data\nSQLite · Offline Audio · Cache · Models")]
  Worker["Isolated Workers\nsherpa-onnx (ASR) · fxtranslate (Translation)"]
  Net["External Services\nRadio Browser · Streams · RSS / Apple · Updates"]
  Desktop["OS Integration\nTray · Media Keys · Now Playing · radiodesktop://"]
  Control["Background Control (Linux / macOS)\nctl / radioctl · mcp · Agent Skills"]

  MainUI <-->|MyGo IPC / Control Bridge / Fetch & Range| Service
  MainUI -->|Direct WebView Audio| Net
  Service -->|Caption frames| Overlay
  Service <--> Storage
  Service <--> Worker
  Service <--> Net
  Service <--> Desktop
  Control -->|Per-user Unix IPC| Service
```

Catalog data, favorites, history, podcast metadata, and preferences live locally in SQLite (`radio.db`), while offline podcast audio, cached transcripts, and optional speech models are stored as separate files. Cached browsing and **downloaded podcast episodes** work offline; live radio streams, un-downloaded podcasts, directory sync, and click reports (sent to Radio Browser when a directory station starts playing) require an internet connection. See [network and local data](docs/user-guide.md#network-and-local-data) for privacy and backup details, and the [architecture guide](docs/development.md#architecture) for detailed media/network, transcription/caption, and control/deep-link flows.

## Build from source (optional)

Only needed if you want to develop, run from a checkout, or package for another architecture.

- **Build tools:** **Go 1.27.3 or newer**, **Bun 1.5.0** (matching CI), and **Rust / Cargo** (to build the bundled offline translation worker; set `RADIO_SKIP_TRANSLATE_WORKER=1` to skip it during Go/UI-only development).
- **Platform prerequisites:** Xcode Command Line Tools on macOS (`xcode-select --install`), the WebKitGTK / GTK 3 / libpulse runtime libraries listed above on Linux, and WebView2 Runtime on Windows (MyGo downloads NSIS automatically when packaging on Windows).

From a checkout of this repository:

```sh
bun install --frozen-lockfile
bun run dev
```

To build a desktop package:

```sh
bun run build
```

Output goes into `build/<platform>-<architecture>/`. macOS builds produce an `.app` and `.dmg`; Linux builds produce an executable, `.deb`, `.rpm`, tarball, `PKGBUILD`, and a separate `install.sh`; Windows builds produce an executable and an NSIS `.exe` installer (plus `install.ps1` and signed update manifests/archives when `MYGO_UPDATER_PRIVATE_KEY` is provided). Build on the target OS for the simplest setup. See the [development guide](docs/development.md) for checks and packaging details.

## Contributing

Bug reports, translations, and focused pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) for setup, tests, and reporting guidance. Existing changes are recorded in the [changelog](CHANGELOG.md) (Chinese).

## License and credits

Radio Desktop's original code and documentation are licensed under **GPL-3.0-only**. See [LICENSE](LICENSE). Copyright © 2026 hmgle and Radio Desktop contributors.

Third-party components and artwork retain their own licenses; see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). Station logos, track artwork, and broadcasts belong to their respective owners and are not covered by the application license.

Thanks to [Radio Browser](https://www.radio-browser.info/) for the station directory, [MyGo](https://github.com/egoist/mygo) for the desktop framework, [radio-cli](https://github.com/hmgle/radio-cli) for catalog and playback ideas, and [mygo-cloudmusic](https://github.com/egoist/mygo-cloudmusic) for desktop integration patterns.
