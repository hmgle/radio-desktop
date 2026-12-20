---
name: radio-desktop-library
description: >-
  Search Radio Desktop's local radio station catalog and subscribed podcast
  episodes, inspect or organize station favorites, and curate or reorder the
  podcast Up Next queue. Use when the user asks to find radio stations by genre,
  mood, country, language, or bitrate, search subscribed podcasts by title or
  topic, check unfinished episodes, build a time-budgeted listening queue, or
  manage favorites and Up Next.
---

# Radio Desktop Library

Discover radio stations and subscribed podcast episodes from Radio Desktop's
local SQLite library, and curate favorites or the podcast Up Next queue safely.

## Channel Selection & Scope Boundaries

1. **Prefer MCP tools** (`search_stations`, `list_favorites`, `search_episodes`,
   `list_queue`; plus `add_favorite`, `remove_favorite`, `queue_add`,
   `queue_play_next`, `queue_move`, `queue_remove` when `--allow-library-writes`
   is enabled). Fall back to `radio-desktop ctl ... --json` only when MCP is not
   configured.
2. **Respect MCP permission tiers.** Never bypass MCP `permission_denied` by
   calling `radio-desktop ctl` for favorites or queue mutations without explicit
   user instruction. Report that `--allow-library-writes` is needed.
3. **Know what is local vs. GUI-only:**
   - `search_stations` queries the synced local Radio Browser SQLite catalog
     (matches name, country, language, tags; sorted by popularity). Private
     stream URLs are intentionally omitted.
   - `search_episodes` queries **local subscribed podcast episodes only**
     (offline SQLite, sorted newest first). It does **not** search unsubscribed
     Apple Podcasts remotely. If a show is not found locally, explain that
     subscribing/discovering new shows happens in Radio Desktop under
     **Podcasts → Discover** (or **Add podcast**).
   - CLI/MCP has no direct `play_episode` RPC yet. To prepare a podcast episode
     for listening, queue it via `queue_play_next` / `queue_add` (if library
     writes are permitted) or present the episode metadata clearly so the user
     can open it in the app.
4. **Always bound pagination.** Start with small `limit` values (`10`–`20` for
   search, `50` for favorites/queue) and inspect `total` and `has_more` before
   fetching additional pages (`offset`).

## Workflows

### 1. Mood / Genre / Region Radio Discovery

1. Translate the user's request into targeted `search_stations` queries (e.g.,
   `"jazz"`, `"tokyo"`, `"classical"`, `"lofi"`, `"bbc"`). Run 1–3 focused
   queries rather than dumping hundreds of stations.
2. Filter and rank returned `StationSummary` items by user criteria: `country` /
   `countryCode`, `language`, `tags`, `codec`, `bitrate`, and `favorite`.
3. Present a crisp shortlist (3–8 stations) showing name, country, language,
   tags, codec/bitrate, favorite status, and optionally a clickable
   `radiodesktop://station/<stationUuid>` deep link.
4. Only start playback (via `radio-desktop-control` `play_station`, defaulting
   to `ifIdle: true` if playback might be active) or favorite stations when
   requested or confirmed.

### 2. Search Subscribed Podcast Episodes

1. Call `search_episodes` with `query` and `limit: 20` (paginate if `has_more`
   and needed).
2. Surface the key fields cleanly: `title`, `feedTitle`, `published`,
   `durationMs`, listening progress (`positionMs` / `completed`), `saved`, and
   `queued`.
3. If the user wants the episode's content summarized or searched, hand off the
   verified `id` to `radio-desktop-transcript` (`get_transcript`).

### 3. Time-Budgeted Queue Curation ("Up Next DJ")

When the user asks to assemble a queue for a commute, walk, or focus block
(e.g., "give me 45 minutes of unfinished AI/systems episodes"):

1. Call `list_queue` first to see what is already queued and avoid duplicates.
2. Call `search_episodes` across the requested topic(s) (or empty query for
   recent episodes).
3. Exclude `completed: true` (unless the user asked to re-listen) and compute
   each episode's remaining listening time:
   `remainingMs = max(0, durationMs - positionMs)`.
4. Select a combination whose summed `remainingMs` matches the user's time
   budget, ordered thoughtfully (e.g., shorter or partially started episode
   first, or thematic progression).
5. **Confirm before bulk edits.** For exploratory or multi-item queue changes,
   show the proposed lineup (titles, shows, remaining durations, total time)
   and ask for confirmation — unless the user explicitly instructed immediate
   queue updates.
6. Apply edits cleanly using `queue_play_next`, `queue_add`, `queue_move`
   (0-based `toIndex`), and `queue_remove`, then verify the final order with
   `list_queue`.

### 4. Favorites & Queue Maintenance

- **Favorites:** Inspect `list_favorites` first (supports optional `query`
  filter). Use `add_favorite` / `remove_favorite` only with verified
  `stationUuid` values. Confirm before removing multiple favorites.
- **Queue cleanup:** Inspect `list_queue`, identify completed or unwanted items,
  summarize proposed removals/reorders, execute after confirmation, and verify
  with `list_queue`.

## Reference

See [references/library-schemas-and-recipes.md](./references/library-schemas-and-recipes.md)
for `StationSummary`, `EpisodeSummary`, pagination fields, CLI commands, and
curation recipes.
