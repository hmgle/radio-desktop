import { describe, expect, it } from "vitest";
import type { PodcastTranscriptCue } from "../mygo";
import {
  canHighlightCueWords,
  computeBoundedLivePositionMs,
  getValidatedWordUnits,
  LIVE_MAX_EXTRAPOLATE_MS,
  nextSortedCueBoundaryDelayMs,
  nextWordBoundaryDelayMs,
  resolveActiveWordIndex,
} from "./wordHighlight";

describe("wordHighlight utilities", () => {
  it("validates UTF-16 word units including surrogate pairs and merges co-timed units", () => {
    const cue: PodcastTranscriptCue = {
      startMs: 1000,
      endMs: 3000,
      text: "你好😀世界",
      // 你 (0..1), 好 (1..2), 😀 (2..4, 2 UTF-16 code units), 世 (4..5), 界 (5..6)
      words: [100, 1, 100, 2, 400, 4, 900, 5, 1400, 6],
    };
    const units = getValidatedWordUnits(cue);
    expect(units).toEqual([
      { startMs: 1100, startUtf16: 0, endUtf16: 2 },
      { startMs: 1400, startUtf16: 2, endUtf16: 4 },
      { startMs: 1900, startUtf16: 4, endUtf16: 5 },
      { startMs: 2400, startUtf16: 5, endUtf16: 6 },
    ]);
    expect(units!.map((u) => cue.text.slice(u.startUtf16, u.endUtf16))).toEqual([
      "你好",
      "😀",
      "世",
      "界",
    ]);
  });

  it("fails open to null for missing, malformed, or single-unit word arrays", () => {
    const base = { startMs: 0, endMs: 2000, text: "Hello world" };
    expect(getValidatedWordUnits(base)).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 11] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 5, 500] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [500, 5, 200, 11] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 5, 500, 10] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 5, 0, 11] })).toBeNull();
  });

  it("resolves active word index and schedules exact next word/cue boundaries with playback rate", () => {
    const cue: PodcastTranscriptCue = {
      startMs: 1000,
      endMs: 3000,
      text: "Hello world now",
      words: [0, 5, 600, 11, 1200, 15],
    };
    const units = getValidatedWordUnits(cue)!;
    expect(resolveActiveWordIndex(units, 999)).toBe(-1);
    expect(resolveActiveWordIndex(units, 1000)).toBe(0);
    expect(resolveActiveWordIndex(units, 1599)).toBe(0);
    expect(resolveActiveWordIndex(units, 1600)).toBe(1);
    expect(resolveActiveWordIndex(units, 2500)).toBe(2);

    // At 1200ms with 2x playback rate, next boundary (1600ms) is 400ms media = 200ms wall (+2ms margin).
    expect(nextWordBoundaryDelayMs(units, 1200, 2, true)).toBe(202);
    expect(nextWordBoundaryDelayMs(units, 2300, 1, true)).toBeNull();
    expect(nextWordBoundaryDelayMs(units, 1200, 1, false)).toBeNull();

    const cues: PodcastTranscriptCue[] = [
      cue,
      { startMs: 3500, endMs: 5000, text: "Next line" },
    ];
    expect(nextSortedCueBoundaryDelayMs(cues, [0], 2500, 1, true)).toBe(504);
    expect(nextSortedCueBoundaryDelayMs(cues, [], 3100, 2, true)).toBe(204);
  });

  it("bounds live radio extrapolation and freezes when stalled or paused", () => {
    expect(
      computeBoundedLivePositionMs({ positionMs: 5000, receivedAtMs: 1000, playing: true, stalled: false }, 1200),
    ).toBe(5200);
    expect(
      computeBoundedLivePositionMs({ positionMs: 5000, receivedAtMs: 1000, playing: true, stalled: false }, 5000),
    ).toBe(5000 + LIVE_MAX_EXTRAPOLATE_MS);
    expect(
      computeBoundedLivePositionMs({ positionMs: 5000, receivedAtMs: 1000, playing: true, stalled: true }, 1200),
    ).toBe(5000);
    expect(
      computeBoundedLivePositionMs({ positionMs: 5000, receivedAtMs: 1000, playing: false, stalled: false }, 1200),
    ).toBe(5000);
  });

  it("enforces all eligibility gates in canHighlightCueWords", () => {
    const cue: PodcastTranscriptCue = {
      startMs: 0,
      endMs: 2000,
      text: "Hello world",
      words: [0, 5, 500, 11],
    };
    expect(
      canHighlightCueWords({ enabled: true, reducedMotion: false, activeCount: 1, showingOriginal: true, cue }),
    ).toBe(true);
    expect(
      canHighlightCueWords({ enabled: false, reducedMotion: false, activeCount: 1, showingOriginal: true, cue }),
    ).toBe(false);
    expect(
      canHighlightCueWords({ enabled: true, reducedMotion: true, activeCount: 1, showingOriginal: true, cue }),
    ).toBe(false);
    expect(
      canHighlightCueWords({ enabled: true, reducedMotion: false, activeCount: 2, showingOriginal: true, cue }),
    ).toBe(false);
    expect(
      canHighlightCueWords({ enabled: true, reducedMotion: false, activeCount: 1, showingOriginal: false, cue }),
    ).toBe(false);
  });
});
