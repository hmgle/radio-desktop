import type { CaptionClock, PodcastTranscriptCue } from "../mygo";
import { composeCaptionAt, normalizeTranslationMode, SubtitleIndex } from "../utils/subtitleCore";
import { LIVE_MAX_EXTRAPOLATE_MS, VOD_MAX_EXTRAPOLATE_MS, type HighlightClockReading } from "../utils/wordHighlight";

export function readOverlayClock(clock: CaptionClock, receivedAtMs: number, nowMs: number, isLive = false): HighlightClockReading {
  const base = Math.max(0, clock.positionMs);
  if (!(clock.advancing ?? clock.playing)) return { positionMs: base, advancing: false };
  const rawElapsed = Math.max(0, nowMs - receivedAtMs), maxExtrap = isLive ? LIVE_MAX_EXTRAPOLATE_MS : VOD_MAX_EXTRAPOLATE_MS;
  const rate = Number.isFinite(clock.rate) && clock.rate > 0 ? clock.rate : 1;
  return { positionMs: base + Math.min(maxExtrap, rawElapsed) * rate, advancing: rawElapsed < maxExtrap };
}

export const extrapolatePositionMs = (clock: CaptionClock, receivedAtMs: number, nowMs: number, isLive = false) =>
  readOverlayClock(clock, receivedAtMs, nowMs, isLive).positionMs;

export function nextCueBoundaryDelayMs(cues: PodcastTranscriptCue[], posMs: number, rate: number, playing: boolean): number | null {
  if (!playing || !cues.length) return null;
  let nextMediaMs = Number.POSITIVE_INFINITY;
  for (let i = 0; i < cues.length; i++) {
    const c = cues[i]!;
    if (c.startMs > posMs && c.startMs < nextMediaMs) nextMediaMs = c.startMs;
    if (c.endMs > posMs && c.endMs < nextMediaMs) nextMediaMs = c.endMs;
  }
  if (!Number.isFinite(nextMediaMs)) return null;
  return Math.max(16, Math.min(10_000, Math.ceil((nextMediaMs - posMs) / (Number.isFinite(rate) && rate > 0 ? rate : 1)) + 4));
}

export interface OverlayRenderedCue {
  activeCue: PodcastTranscriptCue | null; showingOriginal: boolean; primaryText: string; primarySubText: string;
  secondaryPrevText: string; secondaryNextText: string; isActive: boolean; prevCueStartMs: number | null; nextCueStartMs: number | null;
}

export function resolveOverlayCue(cues: PodcastTranscriptCue[], index: SubtitleIndex, posMs: number, translationModeRaw?: string, translatedCues?: string[]): OverlayRenderedCue {
  const mode = normalizeTranslationMode(translationModeRaw);
  const composed = composeCaptionAt(cues, index, posMs, mode, translatedCues ? (_cue, i) => translatedCues[i] : undefined);
  return {
    activeCue: composed.activeCue,
    showingOriginal: composed.showingOriginal,
    primaryText: composed.primaryText,
    primarySubText: composed.primarySubText,
    secondaryPrevText: composed.secondaryPrevText,
    secondaryNextText: composed.secondaryNextText,
    isActive: composed.isActive,
    prevCueStartMs: composed.prevIndex >= 0 ? cues[composed.prevIndex]!.startMs : null,
    nextCueStartMs: composed.nextIndex >= 0 ? cues[composed.nextIndex]!.startMs : null,
  };
}
