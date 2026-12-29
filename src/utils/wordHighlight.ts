import type { PodcastTranscriptCue } from "../mygo";

export interface WordUnit {
  startMs: number;
  startUtf16: number;
  endUtf16: number;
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

const MIN_TIMER_DELAY_MS = 12;
const MAX_TIMER_DELAY_MS = 10_000;

const validatedUnitsCache = new WeakMap<PodcastTranscriptCue, WordUnit[] | null>();

/**
 * Validates and decodes cue.words ([relMs0, endUtf16_0, ...]) into absolute
 * media-time highlight units. Results are cached per cue object reference.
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
  if (!Array.isArray(words) || words.length < 4 || words.length % 2 !== 0 || durMs <= 0 || !text) {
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
      end > textLen
    ) {
      return null;
    }
    if (prevRawMs >= 0 && rawMs < prevRawMs) {
      return null;
    }
    prevRawMs = rawMs;
    const clampedRel = Math.min(rawMs, durMs);
    const absStartMs = cue.startMs + clampedRel;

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
 * Returns wall-clock milliseconds until the next word unit boundary strictly
 * after posMs, or null when paused or already on the last unit.
 */
export function nextWordBoundaryDelayMs(
  units: WordUnit[],
  posMs: number,
  rate: number,
  playing: boolean,
): number | null {
  if (!playing || units.length === 0) return null;
  const active = resolveActiveWordIndex(units, posMs);
  const nextIdx = active + 1;
  if (nextIdx >= units.length) return null;
  const effRate = Number.isFinite(rate) && rate > 0 ? rate : 1;
  const deltaMediaMs = units[nextIdx]!.startMs - posMs;
  if (deltaMediaMs <= 0) return MIN_TIMER_DELAY_MS;
  const wallMs = Math.ceil(deltaMediaMs / effRate) + 2;
  return Math.max(MIN_TIMER_DELAY_MS, Math.min(MAX_TIMER_DELAY_MS, wallMs));
}

/**
 * O(log N) lookup for the wall-clock delay until the next cue start/end boundary
 * strictly after posMs across a sorted cue list (used to eliminate 250ms first-word
 * lag on cue transitions during VOD playback).
 */
export function nextSortedCueBoundaryDelayMs(
  cues: PodcastTranscriptCue[],
  activeIndices: number[],
  posMs: number,
  rate: number,
  playing: boolean,
): number | null {
  if (!playing || cues.length === 0) return null;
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
 * Computes bounded playback position for delayed live radio.
 * Freezes immediately when paused or when upstream underrun stalls the timeline.
 */
export function computeBoundedLivePositionMs(
  anchor: LiveClockAnchor,
  nowMs: number,
  maxExtrapolateMs = LIVE_MAX_EXTRAPOLATE_MS,
): number {
  const base = Math.max(0, anchor.positionMs);
  if (!anchor.playing || anchor.stalled) return base;
  const elapsed = Math.max(0, nowMs - anchor.receivedAtMs);
  return base + Math.min(maxExtrapolateMs, elapsed);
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
