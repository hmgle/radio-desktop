import type { CaptionClock, PodcastTranscriptCue } from "../mygo";
import {
  normalizeTranslationMode,
  resolveCueTranslationDisplay,
  SubtitleIndex,
} from "../utils/subtitleCore";
import {
  LIVE_MAX_EXTRAPOLATE_MS,
  VOD_MAX_EXTRAPOLATE_MS,
  type HighlightClockReading,
} from "../utils/wordHighlight";

/**
 * Computes bounded playback position and advancing status for the overlay.
 * Caps extrapolation at LIVE_MAX_EXTRAPOLATE_MS (450ms) for live radio and
 * VOD_MAX_EXTRAPOLATE_MS (1800ms) for VOD so stalls or missed heartbeats
 * freeze cleanly without running through future cues or spinning timers.
 */
export function readOverlayClock(
  clock: CaptionClock,
  receivedAtMs: number,
  nowMs: number,
  isLive = false,
): HighlightClockReading {
  const base = Math.max(0, clock.positionMs);
  const clockAdvancing = clock.advancing ?? clock.playing;
  if (!clockAdvancing) return { positionMs: base, advancing: false };
  const rawElapsed = Math.max(0, nowMs - receivedAtMs);
  const maxExtrap = isLive ? LIVE_MAX_EXTRAPOLATE_MS : VOD_MAX_EXTRAPOLATE_MS;
  const elapsed = Math.min(maxExtrap, rawElapsed);
  const rate = Number.isFinite(clock.rate) && clock.rate > 0 ? clock.rate : 1;
  return {
    positionMs: base + elapsed * rate,
    advancing: rawElapsed < maxExtrap,
  };
}

/**
 * Computes the interpolated playback position in ms using monotonic wall time.
 * Returns clock.positionMs directly when paused so no drift occurs.
 */
export function extrapolatePositionMs(
  clock: CaptionClock,
  receivedAtMs: number,
  nowMs: number,
  isLive = false,
): number {
  return readOverlayClock(clock, receivedAtMs, nowMs, isLive).positionMs;
}

/**
 * Returns the delay in real wall-clock milliseconds until the next cue start
 * or end boundary strictly after posMs, or null when no future boundary exists
 * or playback is paused. Clamps to [16ms, 10000ms] so timers never spin.
 */
export function nextCueBoundaryDelayMs(
  cues: PodcastTranscriptCue[],
  posMs: number,
  rate: number,
  playing: boolean,
): number | null {
  if (!playing || cues.length === 0) return null;
  const effRate = Number.isFinite(rate) && rate > 0 ? rate : 1;
  let nextMediaMs = Number.POSITIVE_INFINITY;
  for (let i = 0; i < cues.length; i++) {
    const c = cues[i]!;
    if (c.startMs > posMs && c.startMs < nextMediaMs) {
      nextMediaMs = c.startMs;
    }
    if (c.endMs > posMs && c.endMs < nextMediaMs) {
      nextMediaMs = c.endMs;
    }
  }
  if (!Number.isFinite(nextMediaMs)) return null;
  const wallMs = Math.ceil((nextMediaMs - posMs) / effRate) + 4;
  return Math.max(16, Math.min(10_000, wallMs));
}

export interface OverlayRenderedCue {
  activeCue: PodcastTranscriptCue | null;
  showingOriginal: boolean;
  primaryText: string;
  primarySubText: string;
  secondaryPrevText: string;
  secondaryNextText: string;
  isActive: boolean;
  prevCueStartMs: number | null;
  nextCueStartMs: number | null;
}

export function resolveOverlayCue(
  cues: PodcastTranscriptCue[],
  index: SubtitleIndex,
  posMs: number,
  translationModeRaw?: string,
  translatedCues?: string[],
): OverlayRenderedCue {
  const mode = normalizeTranslationMode(translationModeRaw);
  const { activeIndices, anchorIndex } = index.query(posMs);
  const isActive = activeIndices.length > 0;
  let primaryOrig = "";
  let primaryTrans = "";
  let firstIdx = anchorIndex;
  let lastIdx = anchorIndex;
  if (isActive) {
    primaryOrig = activeIndices.map((i) => cues[i]!.text).join(" · ");
    if (mode !== "off" && translatedCues) {
      const trs = activeIndices.map((i) => translatedCues[i]?.trim() ?? "");
      if (trs.some(Boolean)) {
        primaryTrans = activeIndices.map((i, k) => trs[k] || cues[i]!.text).join(" · ");
      }
    }
    firstIdx = activeIndices[0]!;
    lastIdx = activeIndices[activeIndices.length - 1]!;
  } else if (anchorIndex >= 0 && cues[anchorIndex]) {
    primaryOrig = cues[anchorIndex]!.text;
    if (mode !== "off" && translatedCues) {
      primaryTrans = translatedCues[anchorIndex]?.trim() ?? "";
    }
  }

  const display = resolveCueTranslationDisplay(primaryOrig, primaryTrans, mode);
  const textAt = (i: number) => {
    const c = cues[i];
    if (!c) return "";
    if (mode === "translated" && translatedCues?.[i]?.trim()) {
      return translatedCues[i]!.trim();
    }
    return c.text;
  };

  const prevIdx = firstIdx > 0 ? firstIdx - 1 : -1;
  const nextIdx = lastIdx >= 0 && lastIdx + 1 < cues.length ? lastIdx + 1 : lastIdx < 0 && cues.length > 0 ? 0 : -1;

  return {
    activeCue: activeIndices.length === 1 ? (cues[activeIndices[0]!] ?? null) : null,
    showingOriginal: mode !== "translated",
    primaryText: display.main,
    primarySubText: display.sub,
    secondaryPrevText: prevIdx >= 0 ? textAt(prevIdx) : "",
    secondaryNextText: nextIdx >= 0 ? textAt(nextIdx) : "",
    isActive,
    prevCueStartMs: prevIdx >= 0 ? cues[prevIdx]!.startMs : null,
    nextCueStartMs: nextIdx >= 0 ? cues[nextIdx]!.startMs : null,
  };
}
