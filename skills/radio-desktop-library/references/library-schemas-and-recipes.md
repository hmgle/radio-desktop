# Radio Desktop Library Schemas & Curation Recipes

## CLI ↔ MCP Mapping

| Action | MCP Tool & Arguments | CLI Equivalent (`radio-desktop ctl` / `radioctl`) |
| --- | --- | --- |
| Search stations | `search_stations {query?, limit?, offset?}` | `stations search <query> [--limit N] [--offset N] --json` |
| List favorites | `list_favorites {query?, limit?, offset?}` | `favorites list [query] [--limit N] [--offset N] --json` |
| Add favorite | `add_favorite {stationUuid}` | `favorites add <uuid> --json` |
| Remove favorite | `remove_favorite {stationUuid}` | `favorites remove <uuid> --json` |
| Search episodes | `search_episodes {query?, limit?, offset?}` | `episodes search <query> [--limit N] [--offset N] --json` |
| List queue | `list_queue {limit?, offset?}` | `queue list [--limit N] [--offset N] --json` |
| Append to queue | `queue_add {episodeId}` | `queue add <episode_id> --json` |
| Insert play next | `queue_play_next {episodeId}` | `queue play-next <episode_id> --json` |
| Reorder queue | `queue_move {episodeId, toIndex}` | `queue move <episode_id> <index> --json` |
| Remove from queue | `queue_remove {episodeId}` | `queue remove <episode_id> --json` |

Pagination bounds:
- `search_stations`, `search_episodes`: default `limit: 20`, max `200`.
- `list_favorites`, `list_queue`: default `limit: 50`, max `200`.
- All list/search responses include `items`, `total`, `offset`, `limit`,
  `has_more`.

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
  "queued": false
}
```

Note: Enclosure URLs, RSS feed URLs, and local audio file paths are
intentionally omitted.

## Curation Recipes

### Time-Budget Queue Formula
- Filter out `completed == true` (unless requested) and episodes already in
  `list_queue` (or account for them explicitly).
- Compute `remainingMs = max(0, durationMs - positionMs)`. Skip episodes with
  `durationMs == 0` unless duration does not matter (flag them as "unknown
  duration").
- Target `[budget * 0.85, budget * 1.1]` unless the user asked for a strict cap.

### High-Quality Station Ranking Heuristic
When the user asks for "good", "clean", or "high-bitrate" stations:
1. Prefer `bitrate >= 128` (and `>= 192` for classical/acoustic genres).
2. Prefer exact tag/country/language matches over loose substring hits.
3. Surface existing `favorite: true` matches clearly so the user knows which
   stations are already in their collection.
