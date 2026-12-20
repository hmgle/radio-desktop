# Radio Desktop Library Schemas & Curation Recipes

## CLI ↔ MCP Mapping

| Action | MCP Tool & Arguments | CLI Equivalent (`radio-desktop ctl` / `radioctl`) |
| --- | --- | --- |
| Search stations | `search_stations {query?, limit?, offset?}` | `stations search <query> [--limit N] [--offset N] --json` |
| List favorites | `list_favorites {query?, limit?, offset?}` | `favorites list [query] [--limit N] [--offset N] --json` |
| Add favorite | `add_favorite {stationUuid}` | `favorites add <uuid> --json` |
| Remove favorite | `remove_favorite {stationUuid}` | `favorites remove <uuid> --json` |
| Search episodes | `search_episodes {query?, limit?, offset?}` | `episodes search [query] [--limit N] [--offset N] --json` |
| List queue | `list_queue {limit?, offset?}` | `queue list [--limit N] [--offset N] --json` |
| Append to queue | `queue_add {episodeId}` | `queue add <episode_id> --json` |
| Insert play next | `queue_play_next {episodeId}` | `queue play-next <episode_id> --json` |
| Reorder queue | `queue_move {episodeId, toIndex}` | `queue move <episode_id> <index> --json` |
| Remove from queue | `queue_remove {episodeId}` | `queue remove <episode_id> --json` |
| List downloads | `list_downloads {state?, limit?, offset?}` | `downloads list [--state STATE] [--limit N] [--offset N] --json` |
| Get download status | `get_download {episodeId}` | `downloads status <episode_id> --json` |
| Enqueue / resume download | `download_enqueue {episodeId}` *(requires `--allow-downloads`)* | `downloads add <episode_id> --json` |
| Pause download | `download_pause {episodeId}` *(requires `--allow-downloads`)* | `downloads pause <episode_id> --json` |
| Cancel incomplete download | `download_cancel {episodeId}` *(requires `--allow-downloads`)* | `downloads cancel <episode_id> --json` |

Pagination bounds:
- `search_stations`, `search_episodes`: default `limit: 20`, max `200`.
- `list_favorites`, `list_queue`, `list_downloads`: default `limit: 50`, max `200`.
- `list_downloads` optional `state` filter accepts: `queued`, `downloading`,
  `paused`, `cancelled`, `failed`, `complete`, `stale`.
- All list/search responses include `items`, `total`, `offset`, `limit`,
  `has_more`.
- Note on `episodes search`: `query` matches only `instr(e.title_lower, lower(trim(query))) > 0`
  over subscribed feeds (newest first). Pass empty `query` (`""`) to paginate
  and filter locally by `feedTitle` / `feedId`.

## Allowlisted Object Shapes

### `StationSummary`

```json
{
  "stationUuid": "960e57c5-0601-11e8-ae97-52543be04c81",
  "name": "SomaFM Groove Salad",
  "country": "United States",
  "countryCode": "US",
  "language": "english",
  "tags": ["ambient", "chillout", "downtempo"],
  "codec": "MP3",
  "bitrate": 128,
  "favorite": true,
  "custom": false
}
```

Shareable deep link for non-custom directory stations:
`radiodesktop://station/<stationUuid>`

### `EpisodeSummary`

```json
{
  "id": "ep-42",
  "feedId": "feed-7",
  "title": "Designing Reliable Background Agents",
  "feedTitle": "Systems Weekly",
  "feedAuthor": "Jane Doe",
  "published": "2026-12-18T10:00:00Z",
  "durationMs": 2700000,
  "positionMs": 600000,
  "completed": false,
  "saved": true,
  "queued": false,
  "downloadState": "complete",
  "offlineAvailable": true
}
```

Notes:
- `durationMs` uses `omitempty` and is **absent** when unknown — never coerce
  an omitted `durationMs` into `0` remaining time.
- `downloadState` (`queued | downloading | paused | cancelled | failed | complete | stale`)
  and `offlineAvailable` use `omitempty` and are omitted when not downloaded.
- Enclosure URLs, RSS feed URLs, and local audio file paths are intentionally
  omitted.

### `DownloadSummary`

```json
{
  "episodeId": "ep-42",
  "feedId": "feed-7",
  "title": "Designing Reliable Background Agents",
  "feedTitle": "Systems Weekly",
  "state": "downloading",
  "bytes": 12582912,
  "totalBytes": 33554432,
  "bytesPerSecond": 524288,
  "offlineAvailable": false
}
```

Notes:
- `state`: `"none" | "queued" | "downloading" | "paused" | "cancelled" | "failed" | "complete" | "stale"`.
  - `"none"` is returned by `get_download` for an existing subscribed episode
    that has no active or completed download record.
  - `"stale"` means a previously completed file is missing on disk or no longer
    matches the episode's current enclosure (`offlineAvailable: false`); calling
    `download_enqueue` re-queues it cleanly.
- `error` (when present on failed downloads) is sanitized and never contains
  remote URLs, query parameters, hostnames, or local filesystem paths.

### `DownloadMutationResult`

```json
{
  "episodeId": "ep-42",
  "action": "enqueued",
  "changed": true,
  "download": {
    "episodeId": "ep-42",
    "feedId": "feed-7",
    "title": "Designing Reliable Background Agents",
    "feedTitle": "Systems Weekly",
    "state": "queued",
    "bytes": 0,
    "offlineAvailable": false
  }
}
```

- `action`: `"enqueued" | "already_queued" | "already_downloading" | "already_complete" | "paused" | "already_paused" | "cancelled" | "already_cancelled" | "noop"`.

## Curation Recipes

### Show-Name Lookup Recipe
1. Call `search_episodes` with `query: ""`, `limit: 200`, `offset: 0`, advancing
   `offset += len(items)` while `has_more == true` (up to an explicit scan cap
   if the library is large).
2. Filter items where `feedTitle` matches the requested show name, grouping by
   `feedId` (+ `feedAuthor`) to disambiguate similar show titles.
3. If capped before `has_more == false`, tell the user how many episodes were
   scanned (`offset / total`).

### Time-Budget Queue Formula
- Exclude `completed == true` (unless asked to re-listen) and episodes with
  missing/`<= 0` `durationMs` (list unknown-duration items separately).
- Account for existing `list_queue` items (avoid duplicates; keep existing
  items preserved unless the user asked to clear or reorder them).
- Compute remaining media time `remainingMs = max(0, durationMs - positionMs)`
  and real wall-clock time `wallClockMs = remainingMs / rate`.
- If `rate` is unknown (no active podcast in `get_playback`), explicitly state
  the assumed playback speed (e.g., `1.0x`) or ask the user.
- Target `[budget * 0.85, budget * 1.1]` unless the user asked for a strict cap.
- After applying `queue_play_next` / `queue_add` / `queue_move`, call
  `list_queue` to verify the final order and report what remains queued.

### High-Quality Station Ranking Heuristic
When the user asks for "good", "clean", or "high-bitrate" stations:
1. Prefer `bitrate >= 128` (and `>= 192` for classical/acoustic genres).
2. Prefer exact tag/country/language matches over loose substring hits.
3. Surface existing `favorite: true` matches clearly so the user knows which
   stations are already in their collection.
