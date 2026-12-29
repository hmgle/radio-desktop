import { describe, expect, it } from "vitest";
import type { PodcastTranscriptCue } from "../mygo";
import {
  canHighlightCueWords,
  computeBoundedLiveClock,
  computeBoundedLivePositionMs,
  getValidatedWordUnits,
  LIVE_MAX_EXTRAPOLATE_MS,
  MAX_CUE_WORD_UNITS,
  nextSortedCueBoundaryDelayMs,
  nextWordBoundaryDelayMs,
  resolveActiveWordIndex,
} from "./wordHighlight";

describe("wordHighlight utilities", () => {
  it("validates UTF-16 word units including surrogate pairs, merges co-timed and at-end units", () => {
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

    // Trailing unit at durMs merges into preceding valid unit (strict relMs < durMs).
    const cueAtEnd: PodcastTranscriptCue = {
      startMs: 0,
      endMs: 1000,
      text: "你好吗",
      words: [100, 1, 500, 2, 1000, 3],
    };
    expect(getValidatedWordUnits(cueAtEnd)).toEqual([
      { startMs: 100, startUtf16: 0, endUtf16: 1 },
      { startMs: 500, startUtf16: 1, endUtf16: 3 },
    ]);

    // A 2-unit cue whose second unit lands at durMs collapses to 1 unit -> null.
    expect(
      getValidatedWordUnits({ startMs: 0, endMs: 1000, text: "你好", words: [100, 1, 1000, 2] }),
    ).toBeNull();
  });

  it("fails open to null for missing, malformed, mid-surrogate, oversized, or single-unit arrays", () => {
    const base = { startMs: 0, endMs: 2000, text: "Hello world" };
    expect(getValidatedWordUnits(base)).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 11] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 5, 500] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [500, 5, 200, 11] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 5, 500, 10] })).toBeNull();
    expect(getValidatedWordUnits({ ...base, words: [0, 5, 0, 11] })).toBeNull();

    // Mid-surrogate split (𠀀 is 2 UTF-16 code units; end=1 splits the surrogate pair).
    expect(
      getValidatedWordUnits({ startMs: 0, endMs: 1000, text: "𠀀好", words: [0, 1, 300, 3] }),
    ).toBeNull();

    // Exceeding MAX_CUE_WORD_UNITS fails open.
    const bigCount = MAX_CUE_WORD_UNITS + 1;
    const bigText = "a".repeat(bigCount);
    const bigWords: number[] = [];
    for (let i = 0; i < bigCount; i++) bigWords.push(i, i + 1);
    expect(
      getValidatedWordUnits({ startMs: 0, endMs: 10_000, text: bigText, words: bigWords }),
    ).toBeNull();
  });

  it("resolves active word index, catches crossed boundaries, and stops when not advancing", () => {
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

    // At 1200ms with rendered activeIdx=0 and 2x rate -> next boundary (1600ms) = 200ms wall (+2ms).
    expect(nextWordBoundaryDelayMs(units, 0, 1200, 2, true)).toBe(202);
    // If posMs already crossed past rendered activeIdx=0 (e.g. render at 1599ms, effect at 1600ms) -> 0ms immediate catch-up!
    expect(nextWordBoundaryDelayMs(units, 0, 1600, 1, true)).toBe(0);
    // Already at last word (activeIdx=2) -> null.
    expect(nextWordBoundaryDelayMs(units, 2, 2300, 1, true)).toBeNull();
    // Frozen 1ms before boundary with advancing=false -> null (no busy-spin!).
    expect(nextWordBoundaryDelayMs(units, 0, 1599, 1, false)).toBeNull();

    const cues: PodcastTranscriptCue[] = [
      cue,
      { startMs: 3500, endMs: 5000, text: "Next line" },
    ];
    expect(nextSortedCueBoundaryDelayMs(cues, [0], 2500, 1, true)).toBe(504);
    expect(nextSortedCueBoundaryDelayMs(cues, [], 3100, 2, true)).toBe(204);
    expect(nextSortedCueBoundaryDelayMs(cues, [], 3100, 2, false)).toBeNull();
  });

  it("bounds live radio extrapolation without rewinding on stall and stops advancing when exhausted", () => {
    expect(
      computeBoundedLiveClock({ positionMs: 5000, receivedAtMs: 1000, playing: true, stalled: false }, 1200),
    ).toEqual({ positionMs: 5200, advancing: true });

    // Once extrapolation budget expires, position freezes at base + LIVE_MAX_EXTRAPOLATE_MS and advancing=false.
    expect(
      computeBoundedLiveClock({ positionMs: 5000, receivedAtMs: 1000, playing: true, stalled: false }, 5000),
    ).toEqual({ positionMs: 5000 + LIVE_MAX_EXTRAPOLATE_MS, advancing: false });

    // Stalled flag never rewinds back to 5000ms (matches overlay freeze position) and sets advancing=false.
    expect(
      computeBoundedLiveClock({ positionMs: 5000, receivedAtMs: 1000, playing: true, stalled: true }, 1600),
    ).toEqual({ positionMs: 5000 + LIVE_MAX_EXTRAPOLATE_MS, advancing: false });

    // Paused holds exact base position with advancing=false.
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
