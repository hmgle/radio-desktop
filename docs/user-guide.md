# User guide

[简体中文](user-guide.zh-CN.md) · [Agent Skills guide](agent-skills.md) · [Back to README](../README.md)

## Browse and listen (Radio)

On first launch, Radio Desktop downloads a small popular-station catalog, then syncs the full Radio Browser directory in the background. The station count changes as the directory changes. Use **Update catalog** to retry if the first download fails. Once cached, you can browse the radio catalog and your local podcast library offline; streaming live radio and un-downloaded podcast episodes still requires an internet connection, while downloaded podcast episodes play offline.

Search matches names, countries, languages, and tags. Combine it with country, language, tag, and minimum bitrate filters. Dropdowns have their own search fields. Use **Reset** or **Clear search and filters** to remove restrictions. Scroll to load more stations.

Random sorting shows one sample of up to 50 matching stations; select **Shuffle** to replace it. Random samples do not load additional pages. **Recently played** always uses recency order.

The country dropdown accepts code, catalog-name, or Simplified Chinese-name prefixes, including a single character. For example, `中` finds locally available entries such as China and the Central African Republic; `中国` narrows the list further. Common short names `香港` and `澳门` also match Hong Kong and Macao, including single-character prefixes `香` and `澳`. Select a result to apply its country code. Chinese-name matching works in either interface language. In the Chinese interface, candidates and the selected filter show Chinese names with codes, such as `中国 (CN)`; switching languages updates both. The English interface uses catalog names, as does the Chinese interface for unrecognized codes. Station counts and saved station metadata retain their original values. Language and tag dropdowns match their catalog-value prefixes.

Click a station to play it. The bottom bar has play/pause, stop, favorite, and volume controls. Click the artwork or station information to expand station details. Track titles and artwork appear only when the broadcaster supplies compatible metadata; missing artwork does not mean playback has failed.

Switching streams or reconnecting clears the previous song and cover immediately. The station name and logo remain until fresh metadata arrives; new track text and artwork fade in briefly (unless reduced motion is enabled). Pausing disconnects the metadata connection too; resuming opens a fresh one.

**Play URL** previews an HTTP(S) stream without saving it. Use a direct audio or HLS URL, rather than a station's website. **Add station** saves a name, stream URL, and optional homepage to **My stations**. Temporary URL previews cannot be favorited; save them as a custom station first. Deleting a custom station removes its saved entry.

Use **Subscriptions** under **Radio** to subscribe to remote extended M3U playlists over HTTP(S) (detected by content, including `.txt` or extensionless paths). Preview shows the editable source name, parsed station count, and a per-source **Auto-refresh daily (24h)** toggle (enabled by default; disable for manual refresh only). Subscribing to an existing URL opens that subscription instead of creating a duplicate. Subscribed sources preserve original playlist order, station logos, and groups, stay isolated from Radio Browser discovery and directory sync, and keep favorited or played stations archived if removed or unsubscribed. Single-station HLS manifests are rejected with guidance to use **Add station** or **Play URL**.

### Radio timeshift & recording

- **Timeshift rewind:** Enable **Radio timeshift rewind** in **Settings → Playback & Window** (off by default) and choose a buffer window (`30 / 60 / 90 / 120 s`, default `60 s`). The buffer is allocated only while listening to live radio and released immediately when you stop or switch to podcasts. Use `-15s`, `+15s`, and **Back to live** in the player bar to replay recent audio, or toggle live captions on/off without reconnecting. Pure MP3 streams use the built-in pure-Go decoder; AAC/HLS/Opus streams use optional FFmpeg and automatically fall back to live WebView playback if FFmpeg is unavailable.
- **Recording & quick clips:** Click the record button in the player bar to record from now; when timeshift is active, open the dropdown menu to start recording from `15 / 30 / 60 s` ago, from your current listen position, or save up to the last `30 s` heard as a quick clip. Recording when timeshift is off temporarily switches the current radio session to buffered playback without changing your global timeshift preference. Recordings save as crash-safe fragmented `.m4a` (AAC-LC 128 kbps) when FFmpeg with AAC encoding is available, or pure-Go `.wav` otherwise, into `Music/Radio Desktop/Recordings` (customizable under **Settings → Storage**). Interrupted recordings recover automatically on next launch.
- **Recordings library:** Open **Recordings** under **Radio** to play back, bookmark, transcribe, or translate saved radio recordings. Recordings stay separate from imported **Local Audio** and are never removed by podcast download auto-cleanup. You can remove an entry from the list only or permanently delete app-managed recording files after confirmation.

## Podcasts

Use the **Podcasts** section in the sidebar to browse **Subscriptions**, **Discover**, **Library**, **Queue**, and **Downloads**:

- **Discover & subscribe:** Search Apple Podcasts with categorized results (**Top Results**, **Shows**, **Channels**, and **Episodes** — scroll horizontally with mouse wheel or arrows on the top shelves, expand to a full grid, or open a channel to browse its shows), switch regions, browse 19 Top 200 category charts (progressively loaded in batches of 24 with **Load more** fallback, rank range quick jumps, a **Hide subscribed** filter, back-to-top navigation, and scroll/focus restoration when returning from show details), or try **Surprise me** (single-shuffle Top 200 pool loaded 12 shows at a time without duplicates, plus **Reshuffle**). You can subscribe directly from show cards with the **+** button, play episodes directly from search results, or open an unsubscribed show page to browse and audition episodes without subscribing (ephemeral playback supports scrubbing, skip, speed, sleep timer, show notes, and chapters without recording history or progress; search episodes from already-subscribed shows automatically play their local library entry when reliably matched). When a show's direct RSS feed is unavailable or restricted, browsing, previewing, subscribing, and refreshing automatically fall back to the Apple Podcasts directory (up to Apple's 200-episode directory cap). Use **Add podcast** to preview, audition, and subscribe to an RSS 2.0/Atom feed, Apple Podcasts URL, or podcast website (single-feed webpages are auto-discovered). **Import OPML** and **Export OPML** let you migrate subscriptions in OPML 2.0 format.
- **Library & queue:** Track new releases in **Inbox** (with **Dismiss**), resume in **Continue**, bookmark episodes in **Saved**, browse **History**, or filter **All episodes** with batch played/unplayed actions. Use **Add to queue** or **Play next** to line up episodes; enable **Auto-play next** to advance automatically when an episode finishes.
- **Playback, chapters & bookmarks:** Podcast playback supports scrubbing, skip back/forward, speed control (0.5x–3.0x), and per-show settings (speed, sort order, skip intro/outro, completion threshold, auto-download, and auto-cleanup). Click the player bar to open episode details with **Show notes**, **Chapters** (Podcasting 2.0 JSON / Podlove), timestamped **Bookmarks**, and searchable **Subtitles**.
- **Offline downloads:** Download episodes for offline playback with HTTP Range resume and pure-Go audio verification. Completed offline files play locally through an authenticated loopback Range server, with automatic fallback to the remote URL if the local file is missing. Unsubscribing keeps local progress, bookmarks, and downloaded files.

## Subtitles, transcription, Zen mode, and desktop captions

Podcast and local audio captions follow a local-first pipeline supporting RSS `<podcast:transcript>` feeds, local `.vtt`/`.srt` import and export, and optional on-device progressive speech recognition. **Live radio streams** also support optional **delayed synchronized subtitles** (with streaming offline bilingual translation): when enabled via the player bar **CC** button, `C`, or Settings, Radio Desktop buffers a short configurable delay (default 8 s, 4–20 s) so on-device speech recognition and translation finish before audio plays—using built-in MP3/ICY decoding or optional FFmpeg for AAC/HLS/Opus. Subtitles, Zen mode, and desktop captions apply to subscribed/library podcast episodes, Local Audio items, and live radio streams when live subtitles are enabled (not ephemeral unsubscribed podcast auditions).

### First-time local transcription setup

Everyday listening and RSS/imported subtitles need no extra downloads. To generate transcripts on-device without Python or `uv`:

1. Open **Settings → Subtitles & Speech Recognition** (if you trigger transcription from the **CC** subtitle bar before the runtime or model is ready, the bar also shows a **Configure speech recognition…** button when a speech setup error occurs).
2. Check the environment card: it shows your platform, the native `sherpa-onnx 2.0.1` runtime status, the built-in pure-Go decoder (MP3, AAC-LC/M4A, WAV, Ogg Vorbis, FLAC), and optional FFmpeg status.
3. Choose a speech model (`sensevoice-small-int8` multilingual default or `qwen3-asr-0.6b-int8` multilingual; `silero-vad` is downloaded automatically alongside the model) and click **Prepare runtime & model** (or install the runtime and model separately). Downloads are resumable, verified with SHA-256, and support a custom mirror URL under **Advanced paths & mirror**.
4. Return to your podcast episode and start transcription from the **CC** subtitle bar or the episode's **Subtitles** tab. The main Go process decodes audio in 15-second progressive windows (built-in pure-Go decoder or optional FFmpeg fallback) starting from the window containing your current playback position (or jump target) and moving forward to the end before backfilling earlier uncovered gaps, sends PCM chunks to an isolated speech worker for VAD/ASR, and saves `.partial.json` checkpoints so interrupted jobs can resume later.

### FFmpeg for podcast transcription

Everyday listening works without FFmpeg. Transcription uses a separate audio decoder with built-in support for common formats including MP3, AAC-LC, WAV, Ogg Vorbis, and FLAC. If transcription works, you can ignore **Optional · Unavailable** next to FFmpeg in Settings.

**If an episode plays but transcription fails**, look for “Optional FFmpeg fallback is unavailable or failed” in the error message. Two `.m4a` files can use different audio codecs. If the error details include `SBR (HE-AAC)`, the episode uses HE-AAC. Transcribing HE-AAC, Opus, or HLS streams requires FFmpeg. The speech runtime and model downloads do not include FFmpeg. You can keep your installed model.

1. If needed, get FFmpeg for your platform from the [FFmpeg download page](https://ffmpeg.org/download.html). On Windows, choose a build under **Windows EXE Files**, extract it, and locate `ffmpeg.exe` in the `bin` folder.
2. Open **Settings → Subtitles & Speech Recognition → Advanced paths & mirror**. Enter the full path to the **ffmpeg executable**, such as `C:\ffmpeg\bin\ffmpeg.exe`, and select **Apply**. If the app can already find FFmpeg on your `PATH`, leave the default value `ffmpeg`.
3. Select **Re-check**. Once FFmpeg shows **Optional · Ready**, return to the episode and start transcription again. If you still see `executable file not found`, check that the path includes the executable filename.

### Live subtitle bar, Zen mode, and desktop captions

- **Live subtitle bar:** Click **CC** in the player bar (or press `C` during non-ephemeral podcast playback, Local Audio, or live radio) to show a live caption strip above the player bar, toggle delayed live radio subtitles (with delay badge and **Jump to live**), start or cancel podcast transcription, or open full subtitles, Zen mode, or desktop captions.
- **Zen mode (in-app):** Press `Z` during non-ephemeral podcast playback, Local Audio, or active live radio subtitles, use **View → Zen mode**, or click **Zen mode** in the subtitle bar for a distraction-free, large-type auto-following transcript inside the main window. Click any line to seek (for podcasts/Local Audio), press `F` or double-click the background for native full screen, press `Esc` to exit full screen then Zen mode, and optionally toggle **Keep display awake** while playing.
- **Desktop caption overlay:** Toggle manually from the subtitle bar, tray menu, **View → Desktop captions**, **Settings → Subtitles & Speech Recognition**, or an optional global shortcut. Visibility, lock state, position, font size, opacity, background plate, and line mode are remembered across restarts. Hover when unlocked to drag, resize, adjust typography/opacity, or control playback. Lock the overlay to enable click-through (only the small unlock handle remains interactive, or unlock via tray/menu/shortcut).
- **Word-level highlight (SenseVoice):** Enable **Word-level highlight (SenseVoice)** under **Settings → Subtitles & Speech Recognition** to progressively highlight spoken characters (CJK) or words (Latin) on SenseVoice original transcripts across the subtitle bar, full transcript (Episode Details), Zen mode, and desktop caption overlay. Qwen3, RSS/imported subtitles, translated-only mode, truncated lines, and Reduced Motion automatically fall back to full-line captions.

#### Platform notes (Desktop caption overlay)

| Platform | Always-on-top | Transparency | Click-through | Notes |
| --- | --- | --- | --- | --- |
| macOS | Supported | Supported | Supported | Non-activating window via `ShowInactive` |
| Windows 10/11 | Supported | Supported | Supported | Topmost layered WebView2 window |
| Linux X11 | Supported | Compositor required | Supported | Use **Solid** background plate if no compositor is running |
| Linux Wayland (wlroots/KDE) | Supported (`wlr-layer-shell`) | Supported | Supported | Install `libgtk-layer-shell0` when packaging |
| Linux Wayland (GNOME) | Limited | Supported | Supported | GNOME Mutter restricts client always-on-top & positioning |

## Deep links and sharing (`radiodesktop://`)

Packaged builds register the `radiodesktop://` custom URL scheme so you can bookmark, share, or open stations and podcast episodes directly from other apps:

- **Directory radio station:** `radiodesktop://station/<stationuuid>`
- **Custom radio station** (prompts before playing/saving): `radiodesktop://station/custom?name=<name>&url=<http_or_https_url>`
- **Podcast show:** `radiodesktop://podcast/show?feed=<rss_url>[&fallback=<apple_url>]`
- **Podcast episode (with optional timestamp):** `radiodesktop://podcast/episode?feed=<rss_url>&guid=<guid>[&t=754]` (falls back to `&enclosure=<audio_url>` when a feed has no GUID; accepts `t=754`, `t=12m34s`, or `t=00:12:34`)

Use **Copy link**, **Copy link at current time**, or **Copy as text** in Now Playing and Podcast Show details. When Radio Desktop cold-starts from a `radiodesktop://` link, the deep link is drained **before** startup auto-resume so the opened link takes precedence over restoring the previous session.

For safety, links pointing to loopback or private network addresses are blocked, and unknown external feeds or custom stream URLs always show the target host for confirmation before fetching or playing.

## Background control (CLI, MCP, and Agent Skills)

While Radio Desktop is running (even minimized or hidden in the tray), you can control playback, inspect status, search your local library, and connect AI agents without changing window visibility or keyboard focus.

> **Platform availability:** Local control IPC (`radio-desktop ctl` / `radioctl` and `radio-desktop mcp`) is supported on **Linux and macOS** over a per-user private Unix domain socket (`0700` directory, `0600` socket). **Windows local control transport is not yet supported** and returns `unsupported`.

On Linux and macOS, open **Settings → Local control and AI access** to copy
a playback status command or MCP configuration for this installation.
If you move the app, copy the updated configuration after reopening it.

The MCP examples use the standard macOS installation. Set MCP `command` to the
actual absolute executable path. GUI clients may have a different `PATH` from
your terminal. Replace `USER` with your account name or use your actual home
directory. Do not rely on expansion of `~` or `$HOME` in JSON.

| Installation | Executable |
| --- | --- |
| macOS, Applications | `/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| macOS, user | `/Users/USER/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| Linux, `install.sh` | `/home/USER/.local/radio-desktop.app/radio-desktop` |
| Linux, DEB or RPM | `/opt/radio-desktop/radio-desktop` |

Newer Linux packages (`.deb` and `.rpm`) create a symlink at
`/usr/bin/radio-desktop`. The matching `install.sh` creates one at
`~/.local/bin/radio-desktop` unless another file already occupies that name.
Older installations (including v0.7.0–v0.7.3) may lack the link.
If you installed with `install.sh`, check that `~/.local/bin` is on your `PATH`.

For CLI examples, replace `radio-desktop` with the quoted executable path if
the command is unavailable. For example, run
`"/Applications/radio-desktop.app/Contents/MacOS/radio-desktop" ctl status --json`.
A manually created `radioctl` symlink takes `status --json` directly.

### CLI (`radio-desktop ctl` / `radioctl`)

`radio-desktop ctl` (or a `radioctl` symlink pointing to the `radio-desktop` binary) dispatches immediately at process startup without touching the GUI or single-instance lock:

```sh
radio-desktop ctl status --json
radio-desktop ctl status --follow --json       # NDJSON stream for status bars
radio-desktop ctl toggle                       # also: play, pause, stop
radio-desktop ctl seek -15s                    # signed relative seek on podcasts
radio-desktop ctl seek +30s
radio-desktop ctl seek-to 01:30                # absolute seek on podcasts
radio-desktop ctl rate 1.25                    # 0.5–3.0; persists podcastSpeed (same as UI [ / ])
radio-desktop ctl volume 60                    # 0–100; also: mute, unmute
radio-desktop ctl sleep set --minutes 25       # also: sleep get, sleep set --end-of-episode, sleep cancel
radio-desktop ctl stations search "jazz" --limit 10 --json
radio-desktop ctl stations play <station_uuid> --if-idle
radio-desktop ctl favorites list --json        # also: favorites add|remove <uuid>
radio-desktop ctl capabilities --json
radio-desktop ctl feeds list "science" --json
radio-desktop ctl episodes search "science" --json
radio-desktop ctl episodes save <episode_id> --json    # also: episodes unsave|mark|dismiss-inbox
radio-desktop ctl transcripts search "science" --scope queue --json
radio-desktop ctl podcasts search "science" --country US --json
radio-desktop ctl podcasts preview <candidate_id> --json
radio-desktop ctl podcasts subscribe <preview_id> --json
radio-desktop ctl feeds get <feed_id> --json
radio-desktop ctl feeds refresh --json
radio-desktop ctl feeds refresh <feed_id> --json
radio-desktop ctl feeds settings get <feed_id> --json
radio-desktop ctl feeds settings update <feed_id> --patch '{"speed":1.5,"skipIntro":15}' --json
radio-desktop ctl feeds unsubscribe <feed_id> --json
radio-desktop ctl downloads stats --json
radio-desktop ctl downloads remove <episode_id> --json
radio-desktop ctl settings get --json
radio-desktop ctl settings update --patch '{"appearance":"dark"}' --json
radio-desktop ctl queue list --json            # also: queue add|play-next|move|remove|clear
radio-desktop ctl downloads list --json        # also: downloads status|add|pause|cancel <episode_id>
radio-desktop ctl transcript --around 90s --window 60s --json
radio-desktop ctl resolve "$link" --json
radio-desktop ctl transcription status <episode_id> --json
radio-desktop ctl speech doctor --json
radio-desktop ctl speech models --json
radio-desktop ctl speech model prepare --json
radio-desktop ctl speech task status --json
radio-desktop ctl speech task cancel --json
radio-desktop ctl speech runtime setup --json
radio-desktop ctl speech model install <model_id> --json
radio-desktop ctl speech model verify <model_id> --json
radio-desktop ctl speech model remove <model_id> --json
```

Consistent with the in-app `[` / `]` speed shortcuts, `ctl rate` updates and persists the saved `podcastSpeed` preference. Live radio rejects `seek`, `seek-to`, and `rate` without changing settings.

#### Window manager examples (awesome WM / Wayland)

If your window manager or status bar cannot find the command, replace
`"radio-desktop"` in the argument array with the actual absolute path above.

```lua
-- awesome WM keybindings (no focus change)
awful.key({ modkey }, "Left",  function() awful.spawn({"radio-desktop", "ctl", "seek", "-15s"}, false) end),
awful.key({ modkey }, "Right", function() awful.spawn({"radio-desktop", "ctl", "seek", "+15s"}, false) end),
awful.key({ modkey }, "p",     function() awful.spawn({"radio-desktop", "ctl", "toggle"}, false) end),
```

Status bar widgets can subscribe with `awful.spawn.with_line_callback({"radio-desktop", "ctl", "status", "--follow", "--json"}, ...)` instead of polling. On Linux, MPRIS media keys remain supported (`playerctl`), while `rate` requires `ctl rate` because MyGo's MPRIS `Rate` property is read-only.

### Radio catalog, podcast discovery and temporary playback

These commands act on the running desktop. Replace the UUID and ID placeholders with returned values. Removal and clearing take effect immediately.

| CLI example | MCP tool | IPC method |
| --- | --- | --- |
| `radio-desktop ctl catalog status --json` | `get_catalog_status` | `catalog.status` |
| `radio-desktop ctl catalog sync --json` | `sync_catalog` | `catalog.sync` |
| `radio-desktop ctl stations get UUID --json` | `get_station` | `stations.get` |
| `radio-desktop ctl stations countries --prefix de --source all --json` | `list_station_countries` | `stations.countries` |
| `radio-desktop ctl stations languages --source favorites --json` | `list_station_languages` | `stations.languages` |
| `radio-desktop ctl stations tags --limit 20 --offset 0 --json` | `list_station_tags` | `stations.tags` |
| `radio-desktop ctl stations custom add "Studio" https://radio.example/live --homepage https://radio.example --json` | `add_custom_station` | `stations.custom.add` |
| `radio-desktop ctl stations custom remove UUID --json` | `remove_custom_station` | `stations.custom.remove` |
| `radio-desktop ctl history remove UUID --json` | `remove_station_history` | `history.remove` |
| `radio-desktop ctl history clear --json` | `clear_station_history` | `history.clear` |
| `radio-desktop ctl podcasts categories --json` | `list_podcast_categories` | `podcasts.categories` |
| `radio-desktop ctl podcasts charts --country US --category arts --limit 10 --random --json` | `get_podcast_charts` | `podcasts.charts` |
| `radio-desktop ctl podcasts channel-shows ARTIST_ID --country US --limit 10 --json` | `list_channel_shows` | `podcasts.channel_shows` |
| `radio-desktop ctl podcasts discover https://show.example/ --json` | `discover_podcast` | `podcasts.discover` |
| `radio-desktop ctl stations play-url https://radio.example/live --if-idle --json` | `play_url` | `stations.play_url` |
| `radio-desktop ctl episodes play-transient --playback-id PLAYBACK_ID --start-at-ms 30000 --if-idle --json` | `play_transient_episode` | `episodes.play_transient` |

**Catalog and history.** Use `catalog status` for catalog size, last successful sync (Unix seconds, zero if unknown), sync state and saved volume, source, media kind, station, episode and podcast speed. Use `status` for live playback. `catalog sync` returns immediately. `started` identifies the request that launched the job. `syncing` reports current activity. Repeated calls join the running sync.

Countries, languages and tags accept `--prefix`, `--source all|favorites|history|custom`, `--limit` (default 50, maximum 200) and `--offset`. Results are ordered by station count. Check `has_more` for another page. Station details and creation results include original stream URLs, which may be private. Each addition creates a new UUID. Removing a custom station clears its favorite, plays and matching startup selection. Active audio continues as a temporary stream. A missing station or removal of a directory station returns `not_found`. History commands affect radio only. `removed` counts plays and repeating an edit returns `changed: false`.

**Discovery and listening.** Categories are local. Charts accept a category ID or slug. `--random` samples the chart. Use the numeric `artistId` string from search for a channel. Charts and channels accept limits of 1–100, defaulting to 25 and 50 respectively. Use `discover` with a website, Apple show or RSS/Atom URL to find `feedUrl` values. Requests follow the public feed policy. Check `truncated` for a count or size cutoff. Pass the chosen `items[].candidateId` to `podcasts preview`, then use the returned `previewId` for subscription.

Search and preview episodes may include a `playbackId`. These IDs serve separate purposes and expire after ten minutes, eviction or restart. For direct audio try `radio-desktop ctl episodes play-transient https://show.example/a.mp3 --feed-url https://show.example/feed --guid A --start-at-ms 0`. Temporary streams preserve the last station. Auditions leave subscriptions, history and progress untouched. Matching a subscribed local episode starts ordinary local playback with progress tracking. Both commands accept `--session-id` and `--if-idle`. The latter blocks playing and connecting states only. Check `status` after `accepted` to verify playback.

### MCP over stdio & Agent Skills

Configure a trusted MCP client to launch `radio-desktop mcp`. **All MCP tools are enabled by default**, including writes on upgraded installations. The OS user and the host launching the server control access.

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "/Applications/radio-desktop.app/Contents/MacOS/radio-desktop",
      "args": ["mcp"]
    }
  }
}
```

- **Upgrading**. The six legacy `--allow-*` flags are accepted silently and have no effect. New configurations need only `["mcp"]`. Use `tools/list` to see tools and `get_capabilities` to check support in the running desktop.
- **Playback and library**. Clients can control playback (including volume, mute, and sleep timers), edit favorites, saved/played/inbox episode states and queues (including `queue_clear`), subscribe to shows and enqueue, pause or cancel downloads. Cancellation removes temporary files.
- **Subscriptions**. Use `refresh_feeds` for one or all shows and check each item's `ok`, `newEpisodes` and `error`. Read and patch show preferences with `get_feed_settings` and `update_feed_settings`. Playback defaults apply on the next start. `unsubscribe_feed` keeps bookmarks, progress and downloads. A repeat returns `not_found`.
- **Offline storage**. `get_download_stats` reports counts and bytes for completed, active and reclaimable played downloads without directory paths. `download_remove` deletes one completed download and keeps progress. Playback, transcription and active downloads block removal.
- **App preferences**. `get_settings` and `update_settings` cover every preference, including proxy and local paths. Send a nonempty JSON object as CLI `--patch` or MCP `patch`. Omitted values stay unchanged except for automatic language selection when switching speech models. Check `changedFields` for actual changes. When `restartRequired` is true, quit and reopen the app to apply the proxy changes in `restartRequiredFields`.
- **Personal bookmarks**. Clients can list, add, edit and delete bookmarks on any local episode, including episodes retained after unsubscribing. They receive the full note, including any URLs or local paths you wrote. Use `radio-desktop ctl bookmarks list EPISODE_ID --json` or `radio-desktop ctl bookmarks add EPISODE_ID --at 12:30 --note "Key idea" --json`. Adding a bookmark leaves playback untouched and reuses an identical timestamp and trimmed note by default.
- **Links and captions**. `resolve_link` matches share links locally. `get_transcript` and `search_transcripts` only read cached captions. Try `fetch_feed_transcript` for publisher captions first. Use `start_transcription`, `get_transcription_status` and `cancel_transcription` for native ASR, which may stream audio and use substantial CPU.
- **Speech runtime and models**. Find IDs with `list_speech_models`. Use `prepare_speech_model` for combined setup, omitting `modelId` to use the current selection. Alternatively use `setup_speech_runtime` and `install_speech_model` separately. All three start background downloads and return a `taskId`. Check the latest task with `get_speech_task`, including `stage` and any failure `errorCode`. Use `cancel_speech_task` to request cancellation of current maintenance. Episode transcription is separate.
- **Verification and removal**. `verify_speech_model` checks local SHA-256 digests including shared VAD. `remove_speech_model` deletes the model and partial downloads, retaining shared `silero-vad`, transcript caches and the selected model preference. Reinstall or switch models before transcribing if you removed the selected model.
- **Discovery and subscriptions**. `search_podcasts` sends queries to Apple. `preview_podcast` may contact a publisher feed. `subscribe_podcast` saves a subscription by preview ID and starts background sync.
- **Agent Skills (`skills/`):** Install the official [Agent Skills](../skills/README.md) (`npx skills add hmgle/radio-desktop`) for safe playback guards, show-name episode search, and transcript workflows. See the [Agent Skills guide](agent-skills.md) for tool availability, protocol guarantees, and prompt examples.

## Favorites, history, sleep timer, and settings

Stations removed from the latest directory remain visible in Favorites and Recently played with a **Delisted** badge. You can still try playing them, remove their favorite mark, or remove all of a station's listening records using the × control in Recently played. Removing history does not stop playback. Language and tag filters still match delisted stations in those lists. Country, language, and tag counts reflect the selected station list.

Use the heart beside a station or in the player bar to toggle favorites. **Recently played** keeps up to 1,000 listening records. In Settings, **Clear listening history** removes these records after confirmation; favorites, custom stations, and current playback remain.

Failed actions show a message for four seconds, with error details and a retry when available. Hovering, focusing, or expanding the details keeps it visible. You can dismiss it without interrupting playback or closing the current dialog. An automatic catalog sync failure waits until the current action message closes.

The sleep timer stops playback at the deadline, including after switching stations. During active podcast playback, **End of episode** stops playback when the current episode finishes (taking precedence over queue auto-next). It resets when you quit the app.

Closing a window usually leaves playback running. Use the tray to reopen it, control playback, or quit. On macOS, **Cmd+Tab** switches to Radio Desktop while keeping a closed main window hidden; click the Dock icon or press **Cmd+0** after switching to reopen it, or use **Cmd+H** to hide the entire app (including the desktop caption overlay) so **Cmd+Tab** restores previously visible windows automatically. If the desktop has no usable tray, the app quits on close. Media key and Now Playing availability varies by platform and desktop environment.

After the system wakes or the network returns, an active or connecting station retries with the usual delay and candidate URL limits. Recovery signals do not restart paused, stopped, or failed playback. If retries are exhausted, click Play to try again; a network connection does not guarantee that a station is reachable.

Settings persist locally. Network proxy changes require fully quitting and reopening the app; other settings apply immediately:

| Setting | Behavior |
| --- | --- |
| Interface language | English, Simplified Chinese, or system language; also updates menus and tray |
| Closing the window | Hide and keep playing (default), or quit |
| Color theme | Light, dark, or system |
| Playback animation | Enabled by default; disable to reduce CPU use |
| Sleep timer & On startup | Countdown or End of episode timer; start fresh, restore selection (default), or restore and play (volume is always remembered; cold-start deep links take precedence) |
| Podcasts | Default region, default playback speed, auto-play next in queue, background refresh interval, and OPML 2.0 import/export |
| Subtitles & Speech Recognition | On-device native `sherpa-onnx` runtime and model setup, optional FFmpeg path, model & language selection, threads, max caption duration (2–8 s), speech detection sensitivity (high recall by default for SenseVoice, or standard conservative for music/noise-heavy streams), live radio subtitles (enable toggle, 4–20 s sync delay, optional dedicated live model), custom mirror, live subtitle bar toggle, subtitle font size (12–24 px) & font presets (System, Serif, Monospace), offline bilingual subtitle translation (display mode, auto/en-zh/zh-en direction, Mozilla Firefox Translations `base-memory` full-vocabulary MPL-2.0 packs, optional mirror), plus Desktop captions & Zen mode appearance, keep-awake, and optional global shortcuts |
| Storage & Cache | Real-time disk usage breakdown across offline podcast audio, speech models/runtime, subtitle cache, translation models, and translation cache; configurable offline audio storage cap with oldest-played auto-eviction (protecting unplayed downloads); one-click cleanup for played episodes, incomplete/stale audio cache, subtitle cache (with confirmation), translation cache, and all offline audio (protecting active playback, transcription, and user-imported Local Audio originals) |
| Network proxy | Automatic (default), manual proxy, or direct; restart after applying changes |
| Catalog and data | Clear listening history, automatic catalog update interval (default 7 days; 0 disables automatic updates except the initial download), and manual catalog sync |
| Software updates | Check for updates manually, toggle daily background checks and automatic download/install (for writable installs) |

## Keyboard shortcuts

Use **Cmd** on macOS and **Ctrl** on Linux and Windows. Some page-level shortcuts (such as Space for play/pause) are ignored while typing in form inputs or interactive controls; native menu shortcuts (such as **Cmd/Ctrl+W**, **Cmd+0**, and **Cmd+H**) remain available.

### Main window

| Shortcut | Action |
| --- | --- |
| Space | Play/pause outside interactive controls (when Settings and Now Playing are closed) |
| ↑ / ↓, Home / End, Enter | Select a station in the station list, then play the selection |
| Cmd/Ctrl+F | Focus the active search box (closing Settings or station/episode details) |
| Alt+← / Alt+→ | Skip backward or forward during podcast playback |
| `[` / `]` | Decrease or increase podcast playback speed by 0.25x (outside interactive controls) |
| C | Toggle the live subtitle bar during non-ephemeral podcast playback, Local Audio, or live radio (outside interactive controls, with Settings closed) |
| Z | Toggle Zen mode during non-ephemeral podcast playback, Local Audio, or active live radio subtitles (outside interactive controls, with Settings closed) |
| Cmd/Ctrl+N | Add a custom station |
| Cmd/Ctrl+L | Play a URL |
| Cmd/Ctrl+, | Open Settings |
| Cmd/Ctrl+W | Close the active window (hides the main window to the tray by default, or closes the desktop caption overlay when focused) |
| Cmd+0 (macOS) | Show and focus the main window |
| Cmd+H (macOS) | Hide Radio Desktop (including the desktop caption overlay; restores previously visible windows automatically when switching back with Cmd+Tab) |
| Esc | Close a dialog, station/episode details, or Settings |

### Inside Zen mode

Active only while Zen mode is visible for a podcast episode:

| Shortcut | Action |
| --- | --- |
| Space | Play/pause (outside inputs) |
| ← / → | Skip backward or forward (outside inputs) |
| ↑ / ↓ | Pause transcript auto-follow (outside inputs) |
| F or double-click | Toggle native full screen (outside inputs and buttons) |
| Esc | Exit full screen first, then exit Zen mode |

Filter dropdowns support arrow keys, Home/End, Enter, and Esc. Optional global shortcuts for toggling or locking the desktop caption overlay can be configured in **Settings → Subtitles & Speech Recognition**. Some shortcuts can be intercepted by the OS or desktop environment.

## Network and local data

### Offline storage and backup

No Radio Desktop account is required. Local state is split between the SQLite database and separate file directories under your user data directory:

| Platform | Default data directory |
| --- | --- |
| macOS | `~/Library/Application Support/radio-desktop/` |
| Linux | `${XDG_CONFIG_HOME:-~/.config}/radio-desktop/` |
| Windows | `%APPDATA%\radio-desktop\` |

Inside that directory:

- `radio.db` (plus any `radio.db-wal` / `radio.db-shm` files): SQLite **schema v10** database storing the Radio Browser catalog, remote M3U playlist subscriptions (`station_sources`), favorites, custom stations, listening history, podcast subscriptions/progress/queue/bookmarks, Local Audio and radio recording metadata/progress/bookmarks, volume, and preferences.
- `podcasts/`: Downloaded offline podcast audio files by default (with `.staging/*.part` temporary files during active downloads). If you configured a custom download directory (`podcastDownloadDir` in saved preferences), downloaded audio is stored at that custom path instead — **remember to back up that directory separately**. User-imported **Local Audio** files stay at their original disk locations read-only and are never copied here or removed by download cleanup.
- `podcasts/transcripts/`: Cached RSS, imported, and local ASR transcripts (`.json` and `.partial.json` checkpoints).
- `podcasts/translations/`: Cached per-cue offline subtitle translations (`.json`) keyed by cue timestamp/text digest and model pack version.
- `speech/`: On-demand native `sherpa-onnx` runtime binaries and downloaded speech models (can be re-downloaded later if you prefer smaller backups).
- `translation/`: On-demand Mozilla Firefox Translations `base-memory` model packs (`en-zh` v3.0 and `zh-en` v3.1, MPL-2.0, full vocabulary) verified with dual compressed and decompressed SHA-256 digests.

**Upgrading to schema v10** automatically migrates `radio.db` on first launch to distinguish radio recordings from imported local audio (`local_audio_items.origin`) and track app-managed file ownership (`local_audio_items.managed`). This upgrade is **one-way**: earlier versions of Radio Desktop (schema v9 and older) refuse to open an upgraded schema v10 database. To keep the option to downgrade, back up the data directory before upgrading. Restoring an older backup discards changes made after the backup.

### Offline bilingual translation & Local Audio boundaries

- **Offline translation:** Runs completely locally in an isolated native Rust worker (`fxtranslate 0.5.0`) bundled with the app. At runtime, Radio Desktop selects the SIMD worker when supported by the CPU (AVX2 on x86_64, `FEAT_I8MM` on arm64) and falls back cleanly to the portable scalar worker otherwise. Original subtitles appear immediately while translations stream in around your playback position (and on seek, or in real time as live radio cues arrive). Untranslated lines or missing models fall back to original text, and bilingual/translated `.vtt`/`.srt` exports never silently drop untranslated cues. Translation applies to subscribed podcasts, imported Local Audio files, and active live radio subtitles (transient unsubscribed podcast previews are excluded).
- **Local Audio privacy & original file protection:** Original files are opened read-only through per-session authenticated loopback tokens and re-verified against file size and modification time on playback and transcription. Removing a Local Audio entry deletes its progress, bookmarks, and cached captions from Radio Desktop while **never** modifying or deleting your original audio file. Local Audio file paths, transcripts, and bookmarks are excluded from CLI/MCP podcast queries and `radiodesktop://` share links.

To back up or restore, **quit the app completely** (hiding the window to the tray is not quitting) and copy the entire data directory — including any remaining `radio.db-wal` and `radio.db-shm` files, plus your custom download folder if you use one. Podcast subscriptions can also be exported and imported via OPML 2.0.

### Network requests and privacy

Network connections include Radio Browser server discovery and catalog downloads, a Radio Browser click report when a directory station starts playing, remote M3U playlist previews and refreshes (following your configured network proxy, blocking public-to-private/loopback redirects, and never prefetching stream URLs or EPG files), station audio streams, an extra ICY metadata connection where applicable, station/track artwork requests, Apple Podcasts search/charts requests when browsing Discover, podcast RSS/Atom feed refreshes and enclosure/chapter/transcript downloads, optional native speech runtime/model downloads (only when you trigger setup), and GitHub Releases update checks/downloads (when automatic updates are enabled or checked manually). HLS resources loaded by hls.js are requested through the Go backend.

Those services can see your IP address and their requested resources. Browsing the cached radio catalog and local podcast library works offline, and downloaded podcast episodes play locally without network access. Some streams use unencrypted HTTP. Station data is maintained by Radio Browser contributors; availability, metadata accuracy, and broadcast rights are controlled by the relevant providers.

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

**Podcast discovery with Fake-IP DNS.** Apple Podcasts search and lookup use the desktop app's network settings and reject redirects. CLI and MCP previews and subscriptions also check each external feed destination locally, even with an HTTP or SOCKS proxy. If any address is private or in a reserved range such as `198.18.0.0/15`, the app blocks that feed request. A show with an Apple ID may still preview and sync through Apple Lookup, with up to 200 episodes and potentially less metadata.

For full RSS access, configure DNS to return real public addresses for the feed host and any redirect, discovery or migration targets. With Mihomo, check the active `fake-ip-filter` mode. Switching to SOCKS5H alone leaves local address checks in place. Plain HTTP feeds cannot use an HTTP or HTTPS forward proxy in this mode. Feeds added manually in the desktop app still support local networks.

## Troubleshooting

| Symptom | What to try |
| --- | --- |
| Empty catalog | Check connectivity, choose Update catalog, and clear search/filters. Expand error details if shown. |
| One station fails | Try another station or the broadcaster's current direct stream. URLs change, and some streams are region restricted. |
| Many streams fail | Check volume and output device, system WebView codecs, and network access. A web page URL is not an audio stream. |
| HLS fails | The WebView needs native HLS or MediaSource plus a compatible codec. Bundled hls.js cannot supply missing decoders. |
| An episode plays but transcription reports FFmpeg unavailable | Check the error details. For `SBR (HE-AAC)`, [configure FFmpeg for transcription](#ffmpeg-for-podcast-transcription). |
| Downloaded episode will not play offline | Check **Settings → Storage & Cache** to confirm the file was not evicted by a storage cap or moved; re-download it in **Podcasts → Downloads**. |
| `C` or `Z` does nothing | Confirm a subscribed/library podcast episode, Local Audio item, or live radio station is loaded (for live radio, `Z` requires live subtitles to be enabled; ephemeral unsubscribed podcast auditions are excluded), focus is outside form inputs, and Settings is closed. |
| Desktop caption overlay is opaque or cannot stay on top (Linux) | On X11 without a compositor, choose the **Solid** background plate. On GNOME Wayland, Mutter restricts client always-on-top and positioning; wlroots/KDE Wayland requires `libgtk-layer-shell0`. |
| `ctl` or `mcp` reports `unsupported` on Windows | Local control IPC currently supports Linux and macOS only; Windows local control transport is not yet implemented. |
| Linux app does not start | Install WebKitGTK 4.1, GTK 3, and libpulse; run from a terminal for diagnostics. Use a graphical session. |
| Linux MP3/AAC unavailable | Check your distribution's GStreamer codec packages (often plugins-good, plugins-bad, and libav). Package names and availability vary. |
| Closing does not stop audio | Default close behavior hides to tray. Choose Quit, or change the close behavior in Settings. |
| No tray or media controls | Check desktop support and extensions for tray icons/MPRIS; support differs across environments. |
| High CPU while playing | Disable Playback animation in Settings; test another stream format. |
| Catalog update rejected | The app retains the old catalog if the new one unexpectedly shrinks by more than 25%; retry later. |

For a bug report, include OS/architecture, app version, steps, and relevant error details. Remove tokens, private stream URLs, and personal data from logs. See [contributing](../CONTRIBUTING.md).
