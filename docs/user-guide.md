# User guide

[简体中文](user-guide.zh-CN.md) · [Back to README](../README.md)

## Browse and listen

On first launch, Radio Desktop downloads a small popular-station catalog, then syncs the full Radio Browser directory in the background. The station count changes as the directory changes. Use **Update catalog** to retry if the first download fails. Once cached, you can browse the catalog without a network connection; audio playback still requires one.

Search matches names, countries, languages, and tags. Combine it with country, language, tag, and minimum bitrate filters. Dropdowns have their own search fields. Use **Reset** or **Clear search and filters** to remove restrictions. Scroll to load more stations.

Random sorting shows one sample of up to 50 matching stations;
select **Shuffle** to replace it. Random samples do not load additional pages.
Recently played always uses recency order.

The country dropdown accepts code, catalog-name, or Simplified Chinese-name
prefixes, including a single character. For example, `中` finds locally available
entries such as China and the Central African Republic; `中国` narrows the list
further. Common short names `香港` and `澳门` also match Hong Kong and Macao,
including single-character prefixes `香` and `澳`. Select a result to apply its
country code. Chinese-name matching works
in either interface language. In the Chinese interface, candidates and the
selected filter show Chinese names with codes, such as `中国 (CN)`; switching
languages updates both. The English interface uses catalog names, as does the
Chinese interface for unrecognized codes. Station counts and saved station
metadata retain their original values. Language and tag dropdowns match their
catalog-value prefixes.

Click a station to play it. The bottom bar has play/pause, stop, favorite, and volume controls. Click the artwork or station information to expand station details. Track titles and artwork appear only when the broadcaster supplies compatible metadata; missing artwork does not mean playback has failed.

Switching streams or reconnecting clears the previous song and cover immediately. The station name and logo remain until fresh metadata arrives; new track text and artwork fade in briefly (unless reduced motion is enabled).
Pausing disconnects the metadata connection too; resuming opens a fresh one.

**Play URL** previews an HTTP(S) stream without saving it. Use a direct audio or HLS URL, rather than a station's website. **Add station** saves a name, stream URL, and optional homepage to **My stations**. Temporary URL previews cannot be favorited; save them as a custom station first. Deleting a custom station removes its saved entry.

## Podcasts

Use the **Podcasts** section in the sidebar to browse **Subscriptions**, **Discover**, **Library**, **Queue**, and **Downloads**:

- **Discover & subscribe:** Search Apple Podcasts with categorized results (**Top Results**, **Shows**, **Channels**, and **Episodes** — scroll horizontally with mouse wheel or arrows on the top shelves, expand to a full grid, or open a channel to browse its shows), switch regions, browse 19 category charts, or try **Surprise me**. You can subscribe directly from show cards with the **+** button, play episodes directly from search results, or open an unsubscribed show page to browse and audition episodes without subscribing (ephemeral playback supports scrubbing, skip, speed, sleep timer, show notes, and chapters without recording history or progress; search episodes from already-subscribed shows automatically play their local library entry when reliably matched). When a show's direct RSS feed is unavailable or restricted, browsing, previewing, subscribing, and refreshing automatically fall back to the Apple Podcasts directory (up to Apple's 200-episode directory cap). Use **Add podcast** to preview, audition, and subscribe to an RSS 2.0/Atom feed, Apple Podcasts URL, or podcast website (single-feed webpages are auto-discovered). **Import OPML** and **Export OPML** let you migrate subscriptions in OPML 2.0 format.
- **Library & queue:** Track new releases in **Inbox** (with **Dismiss**), resume in **Continue**, bookmark episodes in **Saved**, browse **History**, or filter **All episodes** with batch played/unplayed actions. Use **Add to queue** or **Play next** to line up episodes; enable **Auto-play next** to advance automatically when an episode finishes.
- **Playback, chapters, bookmarks & live subtitles:** Podcast playback supports scrubbing, skip back/forward, speed control (0.5x–3.0x), and per-show settings (speed, sort order, skip intro/outro, completion threshold, auto-download, and auto-cleanup). Click the player bar to open episode details with **Show notes**, **Chapters** (Podcasting 2.0 JSON / Podlove), timestamped **Bookmarks**, and searchable **Subtitles** (RSS `<podcast:transcript>`, local `.vtt`/`.srt` import & export, or optional on-device progressive transcription via **Settings → Subtitles & Speech Recognition**). Use the **CC** toggle in the player bar to show a live caption strip that follows playback and lets you start or stop local transcription. The app can download the local speech runtime and models on demand without Python or `uv`.
- **Offline downloads:** Download episodes for offline playback with Range resume and automatic audio verification. Completed offline files are played locally through an authenticated loopback server. Unsubscribing keeps local progress, bookmarks, and downloaded files.

### FFmpeg for podcast transcription

Everyday listening works without FFmpeg. Transcription uses a separate audio decoder with built-in support for common formats including MP3, AAC-LC, WAV, Ogg Vorbis, and FLAC. If transcription works, you can ignore **Optional · Unavailable** next to FFmpeg in Settings.

**If an episode plays but transcription fails**, look for “Optional FFmpeg fallback is unavailable or failed” in the error message. Two `.m4a` files can use different audio codecs. If the error details include `SBR (HE-AAC)`, the episode uses HE-AAC. Transcribing HE-AAC, Opus, or HLS streams requires FFmpeg. The speech runtime and model downloads do not include FFmpeg. You can keep your installed model.

1. If needed, get FFmpeg for your platform from the [FFmpeg download page](https://ffmpeg.org/download.html). On Windows, choose a build under **Windows EXE Files**, extract it, and locate `ffmpeg.exe` in the `bin` folder.
2. Open **Settings → Subtitles & Speech Recognition → Advanced paths & mirror**. Enter the full path to the **ffmpeg executable**, such as `C:\ffmpeg\bin\ffmpeg.exe`, and select **Apply**. If the app can already find FFmpeg on your `PATH`, leave the default value `ffmpeg`.
3. Select **Re-check**. Once FFmpeg shows **Optional · Ready**, return to the episode and start transcription again. If you still see `executable file not found`, check that the path includes the executable filename.

## Favorites, history, and settings

Stations removed from the latest directory remain visible in Favorites and
Recently played with a **Delisted** badge. You can still try playing them,
remove their favorite mark, or remove all of a station's listening records
using the × control in Recently played. Removing history does not stop playback.
Language and tag filters still match delisted stations in those lists. Country,
language, and tag counts reflect the selected station list.

Use the heart beside a station or in the player bar to toggle favorites. **Recently played** keeps up to 1,000 listening records. In Settings, **Clear listening history** removes these records after confirmation; favorites, custom stations, and current playback remain.

Failed actions show a message for four seconds, with error details and a retry
when available. Hovering, focusing, or expanding the details keeps it visible.
You can dismiss it without interrupting playback or closing the current dialog.
An automatic catalog sync failure waits until the current action message closes.

Settings persist locally. Network proxy changes require fully quitting and reopening the app; other settings apply immediately:

| Setting | Behavior |
| --- | --- |
| Interface language | English, Simplified Chinese, or system language; also updates menus and tray |
| Color theme | Light, dark, or system |
| Playback animation | Enabled by default; disable to reduce CPU use |
| On startup | Start fresh, restore selection (default), or restore and play; volume is always remembered |
| Update interval | Check catalog age at startup; default 7 days; 0 disables automatic updates, except the initial catalog download |
| Closing the window | Hide and keep playing (default), or quit |
| Network proxy | Automatic (default), manual proxy, or direct; restart after applying changes |
| Podcasts | Default region, refresh interval, default playback speed, auto-play next in queue, download folder, and OPML import/export |
| Subtitles & Speech Recognition | Optional in-app native `sherpa-onnx` runtime and model setup, FFmpeg path, model & language selection, threads, max VAD segment duration (2–8 s), custom mirror, live subtitle bar toggle, and subtitle font size (12–24 px) & cross-platform font presets (System, Serif, Monospace) |
| Storage & Cache | Real-time disk usage breakdown across offline podcast audio, speech models/runtime, and subtitle cache; configurable offline audio storage cap with oldest-played auto-eviction (protecting unplayed downloads); one-click cleanup for played episodes, incomplete/stale audio cache, subtitle cache (with confirmation), and all offline audio (protecting active playback and transcription) |
| Software updates | Check for updates manually, toggle daily background checks and automatic download/install (for writable installs) |

The sleep timer stops playback at the deadline, including after switching stations. During active podcast playback, **End of episode** stops playback when the current episode finishes (taking precedence over queue auto-next). It resets when you quit the app.

Closing a window usually leaves playback running. Use the tray to reopen it, control playback, or quit. If the desktop has no usable tray, the app quits on close. Media key and Now Playing availability varies by platform and desktop environment.

After the system wakes or the network returns, an active or connecting station retries with the usual delay and candidate URL limits. Recovery signals do not restart paused, stopped, or failed playback. If retries are exhausted, click Play to try again; a network connection does not guarantee that a station is reachable.

## Keyboard shortcuts

Use **Cmd** on macOS and **Ctrl** on Linux and Windows.

| Shortcut | Action |
| --- | --- |
| Space | Play/pause in the station view, outside interactive controls |
| ↑ / ↓, Enter | Select a station, then play the selection |
| Cmd/Ctrl+F | Focus the active search box (dismissing station/episode details or Settings) |
| Alt+← / Alt+→ | Skip backward or forward during podcast playback |
| `[` / `]` | Decrease or increase podcast playback speed by 0.25x |
| Cmd/Ctrl+N | Add a custom station |
| Cmd/Ctrl+L | Play a URL |
| Cmd/Ctrl+, | Open Settings |
| Esc | Close a dialog, station details, or Settings |

Filter dropdowns support arrow keys, Home/End, Enter, and Esc. Shortcuts can be intercepted by the OS or desktop environment.

## Network and local data

No Radio Desktop account is required. The app stores the catalog, favorites, custom stations, listening history, volume, and preferences in a local SQLite database, `radio.db`:

| Platform | Default directory |
| --- | --- |
| macOS | `~/Library/Application Support/radio-desktop/` |
| Linux | `${XDG_CONFIG_HOME:-~/.config}/radio-desktop/` |
| Windows | `%APPDATA%\radio-desktop\` |

**Upgrading to 0.6.5 or later** automatically migrates the database to schema v5 on first launch. Versions 0.6.4 and earlier cannot open it. To keep the option to downgrade, back up the data directory before upgrading. Restoring this backup will discard changes made after the backup.

To back up or restore, **quit the app completely** and copy the entire directory, including any `radio.db-wal` and `radio.db-shm` files that remain (and the `podcasts/` offline audio subfolder if desired). Hiding the window is not quitting. Podcast subscriptions can also be exported and imported via OPML 2.0.

Network connections include Radio Browser server discovery and catalog downloads, a Radio Browser click report when a directory station starts playing, station audio streams, an extra ICY metadata connection where applicable, station/track artwork requests, Apple Podcasts search/charts requests when browsing Discover, podcast RSS/Atom feed refreshes and enclosure/chapter/transcript downloads, and GitHub Releases update checks/downloads (when automatic updates are enabled or checked manually). HLS resources loaded by hls.js are requested through the Go backend. Those services can see your IP address and their requested resources. Browsing cached radio stations and local podcast libraries is offline. Some streams use unencrypted HTTP.

Station data is maintained by Radio Browser contributors; availability, metadata accuracy, and broadcast rights are controlled by the relevant providers.

Writable installations (macOS `.app` bundles, Windows per-user installs, and Linux `install.sh` user installs under `~/.local/`) can check for and install signed updates directly from the application menu (**Check for Updates…**) or **Settings → Software updates**. Update requests follow your configured network proxy and verify Ed25519 signatures before replacing the app. System package installations (such as Linux `.deb` or `.rpm` in `/opt`) update through your package manager instead, or you can manually quit and install a newer package for the same platform and architecture from [GitHub Releases](https://github.com/hmgle/radio-desktop/releases/latest). Normal upgrades keep the data directory above; back it up first if needed.

### Network proxies

Choose a mode in **Settings → Network** and select **Apply**. **Fully quit and reopen the app after changing it**; closing the window may only hide it to the tray. Automatic is the default, and unrestricted connections need no configuration.

| Mode | Behavior |
| --- | --- |
| Automatic | Follow system proxy settings; Go requests give explicit proxy environment variables precedence |
| Manual proxy | Use the specified proxy for the catalog, playback, images, and track information, overriding system and environment proxies; a failed proxy does not fall back to direct |
| Direct connection | Use no application proxy for those requests; system routing, firewalls, and VPN policies still apply |

Manual addresses support `http://`, `https://`, `socks5://`, and `socks5h://` with a port, for example `http://proxy.example:8080`. An HTTP proxy also carries HTTPS stations using CONNECT; SOCKS5 resolves station hostnames at the proxy. Manual proxy usernames, passwords, and PAC addresses are not currently supported. Use Automatic with operating system settings for automatic proxy configuration. Addresses are stored in local preferences; remove private proxy addresses before sharing diagnostics.

In Automatic mode, Go requests read `HTTP_PROXY`, `HTTPS_PROXY`, and `NO_PROXY` (lowercase forms also work), always bypassing proxies for loopback addresses. Do not set only `ALL_PROXY`. Desktop launches may not inherit terminal variables. Ordinary audio, native HLS, and interface images use system WebView or media components, whose automatic proxy behavior varies by platform; environment configuration alone does not guarantee they use the same proxy. Use Manual when the app needs one explicit proxy across those requests. Station homepages opened in your default browser follow that browser's settings.

Manual and Direct modes support ordinary audio, standard HLS playlists and their segments, keys, and artwork. Identified HLS streams prefer hls.js when supported, otherwise using native HLS; both follow the selected network mode. Some advanced playlists require hls.js and a compatible system decoder. Unsupported streams fail without bypassing the specified proxy. In Automatic mode, system proxy changes may be cached for about five seconds; reconnect existing streams. If only some stations fail, check proxy rules, exit region, and broadcaster region restrictions.

## Troubleshooting

| Symptom | What to try |
| --- | --- |
| Empty catalog | Check connectivity, choose Update catalog, and clear search/filters. Expand error details if shown. |
| One station fails | Try another station or the broadcaster's current direct stream. URLs change, and some streams are region restricted. |
| Many streams fail | Check volume and output device, system WebView codecs, and network access. A web page URL is not an audio stream. |
| HLS fails | The WebView needs native HLS or MediaSource plus a compatible codec. Bundled hls.js cannot supply missing decoders. |
| An episode plays but transcription reports FFmpeg unavailable | Check the error details. For `SBR (HE-AAC)`, [configure FFmpeg for transcription](#ffmpeg-for-podcast-transcription). |
| Linux app does not start | Install WebKitGTK 4.1, GTK 3, and libpulse; run from a terminal for diagnostics. Use a graphical session. |
| Linux MP3/AAC unavailable | Check your distribution's GStreamer codec packages (often plugins-good, plugins-bad, and libav). Package names and availability vary. |
| Closing does not stop audio | Default close behavior hides to tray. Choose Quit, or change the close behavior in Settings. |
| No tray or media controls | Check desktop support and extensions for tray icons/MPRIS; support differs across environments. |
| High CPU while playing | Disable Playback animation in Settings; test another stream format. |
| Catalog update rejected | The app retains the old catalog if the new one unexpectedly shrinks by more than 25%; retry later. |

For a bug report, include OS/architecture, app version, steps, and relevant error details. Remove tokens, private stream URLs, and personal data from logs. See [contributing](../CONTRIBUTING.md).

## Background control (CLI and MCP)

While Radio Desktop is running (even minimized or hidden in the tray), you can control playback, inspect status, search your local library, and expose read-only or opt-in tools to AI agents without changing window visibility or keyboard focus.

### CLI (`radio-desktop ctl` / `radioctl`)

`radio-desktop ctl` (or a `radioctl` symlink pointing to the `radio-desktop` binary) exits immediately without touching the GUI or single-instance lock:

```sh
radio-desktop ctl status --json
radio-desktop ctl status --follow --json       # NDJSON stream for status bars
radio-desktop ctl toggle                       # also: play, pause, stop
radio-desktop ctl seek -15s                    # signed relative seek on podcasts
radio-desktop ctl seek +30s
radio-desktop ctl seek-to 01:30                # absolute seek on podcasts
radio-desktop ctl rate 1.25                    # 0.5–3.0; persists podcastSpeed (same as UI [ / ])
radio-desktop ctl stations search "jazz" --limit 10 --json
radio-desktop ctl stations play <station_uuid> --if-idle
radio-desktop ctl favorites list --json        # also: favorites add|remove <uuid>
radio-desktop ctl episodes search "science" --json
radio-desktop ctl queue list --json            # also: queue add|play-next|move|remove
radio-desktop ctl transcript --around 90s --window 60s --json
```

> **Note on `ctl rate`**: Consistent with the in-app `[` / `]` speed shortcuts, `ctl rate` updates and persists the saved `podcastSpeed` preference. Live radio rejects `seek`, `seek-to`, and `rate` without changing settings.

#### Window manager examples (awesome WM / Wayland)

```lua
-- awesome WM keybindings (no focus change)
awful.key({ modkey }, "Left",  function() awful.spawn({"radio-desktop", "ctl", "seek", "-15s"}, false) end),
awful.key({ modkey }, "Right", function() awful.spawn({"radio-desktop", "ctl", "seek", "+15s"}, false) end),
awful.key({ modkey }, "p",     function() awful.spawn({"radio-desktop", "ctl", "toggle"}, false) end),
```

Status bar widgets can subscribe with `awful.spawn.with_line_callback({"radio-desktop", "ctl", "status", "--follow", "--json"}, ...)` instead of polling.

On Linux, MPRIS media keys remain supported (`playerctl`), while `rate` requires `ctl rate` because MyGo's MPRIS `Rate` property is read-only.

### MCP over stdio (`radio-desktop mcp`)

Configure your MCP client to spawn `radio-desktop mcp`:

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "radio-desktop",
      "args": ["mcp"]
    }
  }
}
```

- **Read-only by default**: exposes `get_playback`, `search_stations`, `list_favorites`, `search_episodes`, `list_queue`, and `get_transcript` (strictly read-only over cached captions; never triggers ASR or alters progress). Private stream URLs and local paths are omitted.
- **Opt-in permissions**: pass `--allow-playback` for explicit idempotent playback tools (`play`, `pause`, `stop`, `seek_relative`, `seek_to`, `set_rate`, `play_station`; `toggle` is intentionally omitted) and `--allow-library-writes` for favorites/queue edits. Use `expectedSessionId` and `ifIdle` to avoid interrupting manual playback.
- **Trust boundary**: these flags govern the MCP bridge only; any process running as the same OS user with shell access can still invoke `radio-desktop ctl` directly over the user-private local IPC socket (`0700` dir, `0600` socket).

### Agent Skills (`skills/`)

To add the **behavior and discovery layer** on top of `radio-desktop ctl` and `radio-desktop mcp`, this repository ships a suite of official [Agent Skills](../skills/README.md) (`radio-desktop-control`, `radio-desktop-transcript`, and `radio-desktop-library`):

```sh
npx skills add hmgle/radio-desktop
```

They teach AI agents to prefer MCP with CLI fallback, respect hidden or `permission_denied` MCP tiers without bypassing via `ctl`, guard playback changes against `paused` / `connecting` / stale sessions, handle `episodes search` title-only limits via show-name pagination, and report podcast transcript coverage honestly. See the [Agent Skills guide](agent-skills.md) for permission profiles and real-world workflows (such as recapping the last 90 seconds, finding a show by name and summarizing its transcript, speed-aware queue curation, coding-while-listening comparisons, and language shadowing).

## Deep links and shareable links (`radiodesktop://`)

Packaged builds register the `radiodesktop://` custom URL scheme so you can bookmark, share, or open stations and podcast episodes directly from other apps:

- **Directory radio station**: `radiodesktop://station/<stationuuid>`
- **Custom radio station** (prompts before playing/saving): `radiodesktop://station/custom?name=<name>&url=<http_or_https_url>`
- **Podcast show**: `radiodesktop://podcast/show?feed=<rss_url>[&fallback=<apple_url>]`
- **Podcast episode (with optional timestamp)**: `radiodesktop://podcast/episode?feed=<rss_url>&guid=<guid>[&t=754]` (falls back to `&enclosure=<audio_url>` when a feed has no GUID; accepts `t=754`, `t=12m34s`, or `t=00:12:34`)

Use **Copy link**, **Copy link at current time**, or **Copy as text** in Now Playing and Podcast Show details. For safety, links pointing to local/private network addresses are blocked, and unknown external feeds or custom stream URLs always show the target host for confirmation before fetching or playing.

## Desktop captions and Zen mode (podcasts)

Both presentation modes reuse the existing local-first subtitle pipeline (RSS `<podcast:transcript>`, imported VTT/SRT, and on-device progressive ASR):

- **Zen mode (in-app)**: press `Z` while playing a podcast, use **View → Zen mode**, or click **Zen mode** in the subtitle bar for a distraction-free, large-type auto-following transcript. Click any line to seek, press `F` or double-click for native full screen, press `Esc` to exit full screen then Zen mode, and optionally enable **Keep display awake** while playing.
- **Desktop caption overlay**: toggle manually from the subtitle bar, tray menu, **View → Desktop captions**, **Settings → Subtitles**, or an optional global shortcut. Visibility, lock state, position, and style are remembered across restarts. Hover when unlocked to drag, resize, adjust font size/opacity, or control playback. Lock the overlay to enable click-through (only the small unlock handle remains interactive, or unlock via tray/menu/shortcut).

### Platform notes (Desktop caption overlay)

| Platform | Always-on-top | Transparency | Click-through | Notes |
| --- | --- | --- | --- | --- |
| macOS | Supported | Supported | Supported | Non-activating window via `ShowInactive` |
| Windows 10/11 | Supported | Supported | Supported | Topmost layered WebView2 window |
| Linux X11 | Supported | Compositor required | Supported | Use **Solid** background plate if no compositor is running |
| Linux Wayland (wlroots/KDE) | Supported (`wlr-layer-shell`) | Supported | Supported | Install `libgtk-layer-shell0` when packaging |
| Linux Wayland (GNOME) | Limited | Supported | Supported | GNOME Mutter restricts client always-on-top & positioning |

