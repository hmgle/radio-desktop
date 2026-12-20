---
name: radio-desktop-transcript
description: >-
  Read, search, summarize, and extract grounded knowledge from cached podcast
  transcripts in Radio Desktop without interrupting playback or triggering ASR.
  Use when the user asks what a podcast was just talking about, wants a summary
  or structured notes of an episode, searches for where a topic or quote was
  mentioned, builds study notes or language-shadowing cards, or cross-references
  podcast discussions against code or notes.
---

# Radio Desktop Transcript

Extract grounded, timestamped insights from already-cached podcast captions in
Radio Desktop. All transcript operations are **strictly read-only**: they never
start on-device speech recognition (ASR), never download remote audio, never
mutate playback position or completion state, and never steal window focus.

## Core Invariants

1. **Read-only by default.** Prefer MCP `get_playback`, `search_episodes`, and
   `get_transcript` (CLI fallback: `radio-desktop ctl status --json`,
   `episodes search <query> --json`, `transcript ... --json`). Everything in
   this workflow works under Radio Desktop's default read-only MCP tier.
2. **Coverage honesty (never hallucinate).** Every transcript response reports
   `coverage` (`"complete" | "partial" | "none"`), `status`
   (`"ok" | "no_speech" | "uncovered" | "missing"`), `source`, and
   `covered_ranges_ms`.
   - Always inspect these fields before answering.
   - If `coverage == "partial"`, explicitly state which time intervals are
     cached and summarize **only** the cached text.
   - If `status` is `"missing"` or `"uncovered"`, clearly inform the user that
     captions are not yet cached for that episode or range, and note that they
     can open the episode in Radio Desktop and enable **CC** (on-device
     transcription) or import a `.vtt`/`.srt` file.
   - If `status == "no_speech"`, report that the range was transcribed by local
     ASR and contained no detected speech (e.g., intro music or silence).
3. **Always cite timestamps.** Format cue `start_ms` values as `[MM:SS]` (or
   `[HH:MM:SS]` for episodes >= 1 hour) so the user can verify quotes or ask to
   jump directly to that moment.
4. **Keep context bounded.** Do not dump raw multi-thousand-cue transcripts into
   final replies; read bounded windows or paginated batches and synthesize.

## Target Resolution

- **"Just now" / "this episode" / active playback:**
  1. Call `get_playback` first.
  2. Verify `mediaKind == "podcast"` and `episodeId != null`. (Live radio has
     no podcast transcript cache.)
  3. Use `episodeId` and `positionMs`.
- **Named or topical episode ("summarize the episode about X"):**
  1. Call `search_episodes` with `query` and bounded `limit` (e.g. `10`–`20`).
  2. Remember `search_episodes` searches **local subscribed** episodes only.
  3. If multiple plausible matches exist, list the top candidates (show title,
     episode title, published date, duration) and ask the user to pick — unless
     one match is clearly unambiguous.

## Reading Strategies

Choose the narrowest strategy that answers the user's request:

### 1. "What did they just say?" (Recap Around Current Position)

1. Capture `positionMs` from `get_playback`.
2. Query a bounded trailing window, e.g.:
   - `fromMs = max(0, positionMs - 90000)` and `toMs = positionMs + 10000`, or
   - `aroundMs = positionMs` with `windowMs = 120000` (max `600000` ms).
3. Explain the exact point, term, book, or argument mentioned, citing `[MM:SS]`.
4. If the user later asks to replay that moment, hand off to
   `radio-desktop-control` (`seek_to` with `expectedSessionId`, if playback
   permission is enabled).

### 2. Full-Episode Summary & Structured Notes

1. Fetch cached cues sequentially using `get_transcript` with `episodeId`,
   `limit: 500` (up to `1000`), starting at `offset: 0`.
2. Advance `offset += len(items)` while `has_more == true`.
3. For very long episodes, synthesize section-by-section (e.g., 10–15 minute
   segments) so nothing important is lost in the middle.
4. Present:
   - Header metadata: Show title, episode title, transcript `source` &
     `coverage` (including covered ranges if partial).
   - Concise TL;DR (3–5 bullets).
   - Timestamped outline / key arguments (`[MM:SS]`).
   - Concrete artifacts requested (quotes, books/tools/links mentioned, action
     items, vocabulary/shadowing expressions, or Markdown notes).

### 3. Topic Lookup & Cross-Episode Synthesis

1. Find candidate episodes via `search_episodes` (or `list_queue` for queued
   episode triage).
2. Paginate each candidate's cached transcript; skip and transparently list any
   episode whose `coverage == "none"` instead of guessing its contents.
3. Return matches grouped by episode with exact `[MM:SS]` timestamps, short
   grounded excerpts, and cross-episode comparisons (agreements, tensions,
   shared references).

## Verification & Reference

Before emitting a summary or answer, double-check:
- Did you check `coverage` and `status`?
- Do all quoted timestamps match actual `start_ms` values returned by
  `get_transcript`?
- If the user's question cannot be answered from cached text, did you say so
  plainly?

See [references/transcript-contract.md](./references/transcript-contract.md) for
the exact `TranscriptPage` JSON schema, `coverage`/`status` decision matrix,
CLI flags, and structured output templates.
