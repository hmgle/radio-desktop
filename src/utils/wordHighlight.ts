import type { PodcastTranscriptCue } from "../mygo";

export interface WordUnit { startMs: number; startUtf16: number; endUtf16: number; }
export interface HighlightClockReading { positionMs: number; advancing: boolean; }
export interface LiveClockAnchor { positionMs: number; receivedAtMs: number; playing: boolean; stalled: boolean; }

export const LIVE_MAX_EXTRAPOLATE_MS = 450;
export const VOD_MAX_EXTRAPOLATE_MS = 1800;
export const MAX_CUE_WORD_UNITS = 1024;
const MIN_TIMER_DELAY_MS = 12, MAX_TIMER_DELAY_MS = 10_000;
const validatedUnitsCache = new WeakMap<PodcastTranscriptCue, WordUnit[] | null>();

function splitsSurrogatePair(text: string, index: number): boolean {
  if (index <= 0 || index >= text.length) return false;
  const prev = text.charCodeAt(index - 1), next = text.charCodeAt(index);
  return prev >= 0xd800 && prev <= 0xdbff && next >= 0xdc00 && next <= 0xdfff;
}

export function getValidatedWordUnits(cue: PodcastTranscriptCue | null | undefined): WordUnit[] | null {
  if (!cue) return null;
  const cached = validatedUnitsCache.get(cue);
  if (cached !== undefined) return cached;
  const result = parseWordUnits(cue);
  validatedUnitsCache.set(cue, result);
  return result;
}

function parseWordUnits(cue: PodcastTranscriptCue): WordUnit[] | null {
  const { words, text } = cue, durMs = cue.endMs - cue.startMs;
  if (!Array.isArray(words) || words.length < 4 || words.length % 2 !== 0 || words.length > MAX_CUE_WORD_UNITS * 2 || durMs <= 0 || !text) return null;
  const textLen = text.length, units: WordUnit[] = [];
  let prevRawMs = -1, prevEnd = 0;
  for (let i = 0; i < words.length; i += 2) {
    const rawMs = words[i]!, end = words[i + 1]!;
    if (!Number.isInteger(rawMs) || !Number.isInteger(end) || rawMs < 0 || end <= prevEnd || end > textLen || splitsSurrogatePair(text, end) || (prevRawMs >= 0 && rawMs < prevRawMs)) return null;
    prevRawMs = rawMs;
    if (rawMs >= durMs) {
      if (!units.length) return null;
      units[units.length - 1]!.endUtf16 = end;
      prevEnd = end;
      continue;
    }
    const absStartMs = cue.startMs + rawMs;
    if (units.length > 0 && absStartMs === units[units.length - 1]!.startMs) units[units.length - 1]!.endUtf16 = end;
    else units.push({ startMs: absStartMs, startUtf16: prevEnd, endUtf16: end });
    prevEnd = end;
  }
  return prevEnd === textLen && units.length >= 2 ? units : null;
}

export function resolveActiveWordIndex(units: WordUnit[], posMs: number): number {
  if (!units.length || posMs < units[0]!.startMs) return -1;
  let lo = 0, hi = units.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >>> 1;
    if (units[mid]!.startMs <= posMs) lo = mid; else hi = mid - 1;
  }
  return lo;
}

export function nextWordBoundaryDelayMs(units: WordUnit[], renderedActiveIdx: number, posMs: number, rate: number, advancing: boolean): number | null {
  if (!units.length) return null;
  if (resolveActiveWordIndex(units, posMs) !== renderedActiveIdx) return 0;
  if (!advancing || renderedActiveIdx + 1 >= units.length) return null;
  const delta = units[renderedActiveIdx + 1]!.startMs - posMs;
  if (delta <= 0) return 0;
  return Math.max(MIN_TIMER_DELAY_MS, Math.min(MAX_TIMER_DELAY_MS, Math.ceil(delta / (Number.isFinite(rate) && rate > 0 ? rate : 1)) + 2));
}

export function nextSortedCueBoundaryDelayMs(cues: PodcastTranscriptCue[], activeIndices: number[], posMs: number, rate: number, advancing: boolean): number | null {
  if (!advancing || !cues.length) return null;
  let nextMediaMs = Number.POSITIVE_INFINITY;
  for (let i = 0; i < activeIndices.length; i++) {
    const cue = cues[activeIndices[i]!];
    if (cue && cue.endMs > posMs && cue.endMs < nextMediaMs) nextMediaMs = cue.endMs;
  }
  let lo = 0, hi = cues.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (cues[mid]!.startMs <= posMs) lo = mid + 1; else hi = mid;
  }
  if (lo < cues.length && cues[lo]!.startMs > posMs && cues[lo]!.startMs < nextMediaMs) nextMediaMs = cues[lo]!.startMs;
  if (!Number.isFinite(nextMediaMs)) return null;
  return Math.max(MIN_TIMER_DELAY_MS, Math.min(MAX_TIMER_DELAY_MS, Math.ceil((nextMediaMs - posMs) / (Number.isFinite(rate) && rate > 0 ? rate : 1)) + 4));
}

export function computeBoundedLiveClock(anchor: LiveClockAnchor, nowMs: number, maxExtrapolateMs = LIVE_MAX_EXTRAPOLATE_MS): HighlightClockReading {
  const base = Math.max(0, anchor.positionMs);
  if (!anchor.playing) return { positionMs: base, advancing: false };
  const rawElapsed = Math.max(0, nowMs - anchor.receivedAtMs);
  return { positionMs: base + Math.min(maxExtrapolateMs, rawElapsed), advancing: !anchor.stalled && rawElapsed < maxExtrapolateMs };
}

export const computeBoundedLivePositionMs = (anchor: LiveClockAnchor, nowMs: number, maxExtrapolateMs = LIVE_MAX_EXTRAPOLATE_MS) =>
  computeBoundedLiveClock(anchor, nowMs, maxExtrapolateMs).positionMs;

export const canHighlightCueWords = (p: { enabled: boolean; reducedMotion: boolean; activeCount: number; showingOriginal: boolean; cue: PodcastTranscriptCue | null | undefined }) =>
  p.enabled && !p.reducedMotion && p.activeCount === 1 && p.showingOriginal && getValidatedWordUnits(p.cue) !== null;
