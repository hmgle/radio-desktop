import type { PodcastTranscriptCue } from "../mygo";

export interface WordUnit {
  startMs: number;
  startUtf16: number;
  endUtf16: number;
}

export interface HighlightClockReading {
  positionMs: number;
  /** True only while playback is actively advancing (not paused, seeking, buffering, or stalled). */
  advancing: boolean;
}

export interface LiveClockAnchor {
  positionMs: number;
  receivedAtMs: number;
  playing: boolean;
  stalled: boolean;
}

/**
 * Maximum wall-clock extrapolation window for delayed live radio (ms).
 * Bridges the 250ms backend livePollInterval smoothly while freezing quickly
 * if upstream network underrun freezes the ring timeline.
 */
export const LIVE_MAX_EXTRAPOLATE_MS = 450;

/**
 * Maximum wall-clock extrapolation window for VOD overlay frames (ms).
 * Exceeds the 1000ms CaptionPublisher heartbeat while bounding drift if the
 * audio stalls silently or background updates pause.
 */
export const VOD_MAX_EXTRAPOLATE_MS = 1800;

/** Upper bound on word units per cue to guard against pathological caches. */
export const MAX_CUE_WORD_UNITS = 1024;

const MIN_TIMER_DELAY_MS = 12;
const MAX_TIMER_DELAY_MS = 10_000;

const validatedUnitsCache = new WeakMap<PodcastTranscriptCue, WordUnit[] | null>();

function splitsSurrogatePair(text: string, index: number): boolean {
  if (index <= 0 || index >= text.length) return false;
  const prev = text.charCodeAt(index - 1);
  const next = text.charCodeAt(index);
  return prev >= 0xd800 && prev <= 0xdbff && next >= 0xdc00 && next <= 0xdfff;
}

/**
 * Validates and decodes cue.words ([relMs0, endUtf16_0, ...]) into absolute
 * media-time highlight units. Results are cached per cue object reference.
 * Enforces strict relMs < durMs (merging trailing at-end units into the previous
 * unit), UTF-16 surrogate safety, and MAX_CUE_WORD_UNITS.
 * Returns null if timings are missing, malformed, or collapse to < 2 units.
 */
export function getValidatedWordUnits(cue: PodcastTranscriptCue | null | undefined): WordUnit[] | null {
  if (!cue) return null;
  const cached = validatedUnitsCache.get(cue);
  if (cached !== undefined) return cached;

  const result = parseWordUnits(cue);
  validatedUnitsCache.set(cue, result);
  return result;
}

function parseWordUnits(cue: PodcastTranscriptCue): WordUnit[] | null {
  const words = cue.words;
  const text = cue.text;
  const durMs = cue.endMs - cue.startMs;
  if (
    !Array.isArray(words) ||
    words.length < 4 ||
    words.length % 2 !== 0 ||
    words.length > MAX_CUE_WORD_UNITS * 2 ||
    durMs <= 0 ||
    !text
  ) {
    return null;
  }
  const textLen = text.length;
  const units: WordUnit[] = [];
  let prevRawMs = -1;
  let prevEnd = 0;

  for (let i = 0; i < words.length; i += 2) {
    const rawMs = words[i]!;
    const end = words[i + 1]!;
    if (
      !Number.isFinite(rawMs) ||
      !Number.isFinite(end) ||
      !Number.isInteger(rawMs) ||
      !Number.isInteger(end) ||
      rawMs < 0 ||
      end <= prevEnd ||
      end > textLen ||
      splitsSurrogatePair(text, end)
    ) {
      return null;
    }
    if (prevRawMs >= 0 && rawMs < prevRawMs) {
      return null;
    }
    prevRawMs = rawMs;

    // Units landing at/past cue.endMs can never activate inside [startMs, endMs);
    // merge them into the preceding valid unit so no trailing word is stranded.
    if (rawMs >= durMs) {
      if (units.length === 0) return null;
      units[units.length - 1]!.endUtf16 = end;
      prevEnd = end;
      continue;
    }

    const absStartMs = cue.startMs + rawMs;
    if (units.length > 0 && absStartMs === units[units.length - 1]!.startMs) {
      units[units.length - 1]!.endUtf16 = end;
    } else {
      units.push({
        startMs: absStartMs,
        startUtf16: prevEnd,
        endUtf16: end,
      });
    }
    prevEnd = end;
  }

  if (prevEnd !== textLen || units.length < 2) {
    return null;
  }
  return units;
}

/**
 * Returns the index of the latest unit with startMs <= posMs, or -1 if posMs
 * is before the first unit.
 */
export function resolveActiveWordIndex(units: WordUnit[], posMs: number): number {
  if (units.length === 0 || posMs < units[0]!.startMs) return -1;
  let lo = 0;
  let hi = units.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >>> 1;
    if (units[mid]!.startMs <= posMs) lo = mid;
    else hi = mid - 1;
  }
  return lo;
}

/**
 * Returns wall-clock milliseconds until the next word unit boundary after
 * renderedActiveIdx, or 0 if posMs already crossed past renderedActiveIdx,
 * or null when not advancing or already on the last unit.
 */
export function nextWordBoundaryDelayMs(
  units: WordUnit[],
  renderedActiveIdx: number,
  posMs: number,
  rate: number,
  advancing: boolean,
): number | null {
  if (units.length === 0) return null;
  if (resolveActiveWordIndex(units, posMs) !== renderedActiveIdx) {
    return 0;
  }
  if (!advancing) return null;
  const nextIdx = renderedActiveIdx + 1;
  if (nextIdx >= units.length) return null;
  const effRate = Number.isFinite(rate) && rate > 0 ? rate : 1;
  const deltaMediaMs = units[nextIdx]!.startMs - posMs;
  if (deltaMediaMs <= 0) return 0;
  const wallMs = Math.ceil(deltaMediaMs / effRate) + 2;
  return Math.max(MIN_TIMER_DELAY_MS, Math.min(MAX_TIMER_DELAY_MS, wallMs));
}

/**
 * O(log N) lookup for the wall-clock delay until the next cue start/end boundary
 * strictly after posMs across a sorted cue list (used to eliminate 250ms first-word
 * lag on cue transitions during playback).
 */
export function nextSortedCueBoundaryDelayMs(
  cues: PodcastTranscriptCue[],
  activeIndices: number[],
  posMs: number,
  rate: number,
  advancing: boolean,
): number | null {
  if (!advancing || cues.length === 0) return null;
  const effRate = Number.isFinite(rate) && rate > 0 ? rate : 1;
  let nextMediaMs = Number.POSITIVE_INFINITY;

  for (let i = 0; i < activeIndices.length; i++) {
    const cue = cues[activeIndices[i]!];
    if (cue && cue.endMs > posMs && cue.endMs < nextMediaMs) {
      nextMediaMs = cue.endMs;
    }
  }

  // Binary search for the first cue with startMs > posMs.
  let lo = 0;
  let hi = cues.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (cues[mid]!.startMs <= posMs) lo = mid + 1;
    else hi = mid;
  }
  if (lo < cues.length) {
    const nextStart = cues[lo]!.startMs;
    if (nextStart > posMs && nextStart < nextMediaMs) {
      nextMediaMs = nextStart;
    }
  }

  if (!Number.isFinite(nextMediaMs)) return null;
  const wallMs = Math.ceil((nextMediaMs - posMs) / effRate) + 4;
  return Math.max(MIN_TIMER_DELAY_MS, Math.min(MAX_TIMER_DELAY_MS, wallMs));
}

/**
 * Computes bounded playback position and advancing status for delayed live radio.
 * Never rewinds on stall: freezes cleanly at base + min(maxExtrapolateMs, elapsed)
 * and sets advancing=false once stalled or the extrapolation budget is exhausted
 * so word/cue timers stop spinning until a fresh advancing sample arrives.
 */
export function computeBoundedLiveClock(
  anchor: LiveClockAnchor,
  nowMs: number,
  maxExtrapolateMs = LIVE_MAX_EXTRAPOLATE_MS,
): HighlightClockReading {
  const base = Math.max(0, anchor.positionMs);
  if (!anchor.playing) {
    return { positionMs: base, advancing: false };
  }
  const rawElapsed = Math.max(0, nowMs - anchor.receivedAtMs);
  const capped = Math.min(maxExtrapolateMs, rawElapsed);
  return {
    positionMs: base + capped,
    advancing: !anchor.stalled && rawElapsed < maxExtrapolateMs,
  };
}

export function computeBoundedLivePositionMs(
  anchor: LiveClockAnchor,
  nowMs: number,
  maxExtrapolateMs = LIVE_MAX_EXTRAPOLATE_MS,
): number {
  return computeBoundedLiveClock(anchor, nowMs, maxExtrapolateMs).positionMs;
}

/**
 * Returns whether a single active cue showing original text qualifies for
 * word-level highlighting (before checking DOM truncation).
 */
export function canHighlightCueWords(params: {
  enabled: boolean;
  reducedMotion: boolean;
  activeCount: number;
  showingOriginal: boolean;
  cue: PodcastTranscriptCue | null | undefined;
}): boolean {
  if (!params.enabled || params.reducedMotion || params.activeCount !== 1 || !params.showingOriginal) {
    return false;
  }
  return getValidatedWordUnits(params.cue) !== null;
}
