import { describe, expect, it } from "vitest";
import { isSpeechSetupError, mergeSortedCues, SubtitleIndex } from "./subtitles";

describe("SubtitleIndex", () => {
  it("handles empty cues", () => {
    const idx = new SubtitleIndex([]);
    expect(idx.query(5000)).toEqual({ activeIndices: [], anchorIndex: -1 });
  });

  it("finds active overlapping cues and anchor in O(log N + k)", () => {
    const cues = [
      { startMs: 1000, endMs: 10000, text: "long background cue" },
      { startMs: 2000, endMs: 4000, text: "short inner cue" },
      { startMs: 5000, endMs: 7000, text: "second inner cue" },
      { startMs: 12000, endMs: 14000, text: "later cue" },
    ];
    const idx = new SubtitleIndex(cues);

    // Before first cue
    expect(idx.query(500)).toEqual({ activeIndices: [], anchorIndex: -1 });
    // Inside both cue 0 and cue 1
    expect(idx.query(3000)).toEqual({ activeIndices: [0, 1], anchorIndex: 1 });
    // Between cue 1 and cue 2 — cue 0 is still active!
    expect(idx.query(4500)).toEqual({ activeIndices: [0], anchorIndex: 1 });
    // Inside cue 0 and cue 2
    expect(idx.query(6000)).toEqual({ activeIndices: [0, 2], anchorIndex: 2 });
    // Gap after cue 0 ends before cue 3 starts
    expect(idx.query(11000)).toEqual({ activeIndices: [], anchorIndex: 2 });
    // Exact boundary: startMs inclusive, endMs exclusive
    expect(idx.query(12000)).toEqual({ activeIndices: [3], anchorIndex: 3 });
    expect(idx.query(14000)).toEqual({ activeIndices: [], anchorIndex: 3 });
  });
});

describe("mergeSortedCues", () => {
  it("inserts earlier backfill cues in order and skips exact duplicates", () => {
    const initial = [
      { startMs: 60000, endMs: 62000, text: "minute one" },
      { startMs: 63000, endMs: 65000, text: "next line" },
    ];
    const merged = mergeSortedCues(initial, [
      { startMs: 15000, endMs: 17000, text: "earlier backfill" },
      { startMs: 60000, endMs: 62000, text: "minute one" },
      { startMs: 62500, endMs: 62900, text: "middle cue" },
    ]);
    expect(merged.map((c) => c.startMs)).toEqual([15000, 60000, 62500, 63000]);
  });
});

describe("isSpeechSetupError", () => {
  it("recognizes runtime and model setup errors", () => {
    expect(isSpeechSetupError("Error: radio:subtitleRuntime")).toBe(true);
    expect(isSpeechSetupError("radio:subtitleIntegrity: sensevoice-small-int8")).toBe(true);
    expect(isSpeechSetupError("radio:subtitleFfmpeg")).toBe(true);
    expect(isSpeechSetupError("radio:podcastSubtitleMissing")).toBe(false);
  });
});
