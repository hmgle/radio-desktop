import type { CaptionClock, PodcastTranscriptCue } from "../mygo";
import { normalizeTranslationMode, resolveCueTranslationDisplay, SubtitleIndex } from "../utils/subtitleCore";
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
  const { activeIndices, anchorIndex } = index.query(posMs), isActive = activeIndices.length > 0;
  let primaryOrig = "", primaryTrans = "", firstIdx = anchorIndex, lastIdx = anchorIndex;
  if (isActive) {
    primaryOrig = activeIndices.map((i) => cues[i]!.text).join(" · ");
    if (mode !== "off" && translatedCues) {
      const trs = activeIndices.map((i) => translatedCues[i]?.trim() ?? "");
      if (trs.some(Boolean)) primaryTrans = activeIndices.map((i, k) => trs[k] || cues[i]!.text).join(" · ");
    }
    firstIdx = activeIndices[0]!; lastIdx = activeIndices[activeIndices.length - 1]!;
  } else if (anchorIndex >= 0 && cues[anchorIndex]) {
    primaryOrig = cues[anchorIndex]!.text;
    if (mode !== "off" && translatedCues) primaryTrans = translatedCues[anchorIndex]?.trim() ?? "";
  }
  const { main: primaryText, sub: primarySubText } = resolveCueTranslationDisplay(primaryOrig, primaryTrans, mode);
  const textAt = (i: number) => (!cues[i] ? "" : mode === "translated" && translatedCues?.[i]?.trim() ? translatedCues[i]!.trim() : cues[i]!.text);
  const prevIdx = firstIdx > 0 ? firstIdx - 1 : -1;
  const nextIdx = lastIdx >= 0 && lastIdx + 1 < cues.length ? lastIdx + 1 : lastIdx < 0 && cues.length > 0 ? 0 : -1;
  return {
    activeCue: activeIndices.length === 1 ? (cues[activeIndices[0]!] ?? null) : null,
    showingOriginal: mode !== "translated", primaryText, primarySubText,
    secondaryPrevText: prevIdx >= 0 ? textAt(prevIdx) : "", secondaryNextText: nextIdx >= 0 ? textAt(nextIdx) : "",
    isActive, prevCueStartMs: prevIdx >= 0 ? cues[prevIdx]!.startMs : null, nextCueStartMs: nextIdx >= 0 ? cues[nextIdx]!.startMs : null,
  };
}
