import { describe, expect, it } from "vitest";
import {
  clampSubtitleFontSize,
  composeCaptionAt,
  computeCueKey,
  isLocalAudioId,
  isSpeechSetupError,
  mergeSortedCues,
  normalizeSubtitleFontFamily,
  normalizeTranslationMode,
  resolveCueTranslationDisplay,
  SubtitleIndex,
  subtitleTextStyle,
} from "./subtitles";
import { deriveCaptionSnapshot } from "../hooks/useCaptionModel";
import { resolveOverlayCue } from "../overlay/clock";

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

  it("C10: deduplicates exact duplicates on empty existing and same-timestamp collisions", () => {
    const dupInitial = mergeSortedCues(
      [],
      [
        { startMs: 1000, endMs: 2000, text: "hi" },
        { startMs: 1000, endMs: 2000, text: "hi" },
      ],
    );
    expect(dupInitial).toEqual([{ startMs: 1000, endMs: 2000, text: "hi" }]);

    const collision = mergeSortedCues(
      [
        { startMs: 1000, endMs: 2000, text: "A" },
        { startMs: 1000, endMs: 2000, text: "B" },
      ],
      [{ startMs: 1000, endMs: 2000, text: "A" }],
    );
    expect(collision).toEqual([
      { startMs: 1000, endMs: 2000, text: "A" },
      { startMs: 1000, endMs: 2000, text: "B" },
    ]);
  });

  it("preserves existing-before-incoming order on boundary ties and handles large same-timestamp bursts linearly", () => {
    const tieMerged = mergeSortedCues(
      [{ startMs: 3, endMs: 4, text: "A" }],
      [
        { startMs: 1, endMs: 2, text: "B" },
        { startMs: 3, endMs: 4, text: "C" },
      ],
    );
    expect(tieMerged.map((c) => c.text)).toEqual(["B", "A", "C"]);

    // 5,000 cues sharing identical (startMs, endMs) with distinct text + duplicates:
    // linear-time lazy Set keeps this fast while deduplicating every repeat.
    const burst = Array.from({ length: 5000 }, (_, i) => ({
      startMs: 1000,
      endMs: 2000,
      text: `line-${i % 2500}`,
    }));
    const deduped = mergeSortedCues([], burst);
    expect(deduped).toHaveLength(2500);
    expect(deduped[0]!.text).toBe("line-0");
    expect(deduped[2499]!.text).toBe("line-2499");
  });
});

describe("V4: SubtitleIndex property oracle", () => {
  it("matches brute-force linear scan across randomized overlapping cue sets and edge positions", () => {
    let seed = 0x12345678;
    const nextRand = () => {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
      return seed / 0x100000000;
    };

    for (let trial = 0; trial < 100; trial++) {
      const n = Math.floor(nextRand() * 40);
      const cues = Array.from({ length: n }, (_, i) => {
        const startMs = Math.floor(nextRand() * 5000);
        const endMs = startMs + 1 + Math.floor(nextRand() * 2000);
        return { startMs, endMs, text: `c${i}` };
      }).sort((a, b) => a.startMs - b.startMs || a.endMs - b.endMs);

      const idx = new SubtitleIndex(cues);
      const probePoints = [-10, 0, Number.NaN, 10000];
      for (const c of cues) {
        probePoints.push(c.startMs - 1, c.startMs, c.endMs - 1, c.endMs);
      }
      for (const pos of probePoints) {
        const got = idx.query(pos);
        const wantActive: number[] = [];
        let wantAnchor = -1;
        for (let i = 0; i < cues.length; i++) {
          const c = cues[i]!;
          if (c.startMs <= pos) {
            wantAnchor = i;
            if (pos < c.endMs) wantActive.push(i);
          }
        }
        expect(got).toEqual({ activeIndices: wantActive, anchorIndex: wantAnchor });
      }
    }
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

describe("subtitle typography helpers", () => {
  it("clamps font sizes and maps cross-platform font family presets for bar and list variants", () => {
    expect(clampSubtitleFontSize(undefined)).toBe(14);
    expect(clampSubtitleFontSize(8)).toBe(12);
    expect(clampSubtitleFontSize(36)).toBe(24);
    expect(normalizeSubtitleFontFamily("serif")).toBe("serif");
    expect(normalizeSubtitleFontFamily("mono")).toBe("mono");
    expect(normalizeSubtitleFontFamily("unknown")).toBe("system");

    expect(subtitleTextStyle(18, "serif", "bar")).toEqual({
      fontSize: "18px",
      fontFamily: expect.stringContaining("Georgia"),
    });
    expect(subtitleTextStyle(14, "mono", "list")).toEqual({
      fontSize: "14px",
      fontFamily: expect.stringContaining("monospace"),
    });
    expect(subtitleTextStyle(12, "system", "list")).toEqual({
      fontSize: "12px",
      fontFamily: "inherit",
    });
  });
});

describe("SubtitleIndex interval cache parity", () => {
  it("matches exact active/anchor results across forward, backward, and overlapping queries", () => {
    const cues = [
      { startMs: 1000, endMs: 5000, text: "A" },
      { startMs: 2000, endMs: 3000, text: "B" },
      { startMs: 4000, endMs: 6000, text: "C" },
      { startMs: 8000, endMs: 9000, text: "D" },
    ];
    const idx = new SubtitleIndex(cues);
    const probes = [0, 999, 1000, 1500, 2000, 2500, 3000, 3500, 4000, 4500, 5000, 5500, 6000, 7000, 8000, 8500, 9000, 10000];
    // Test forward sweep, backward sweep, and interleaved jumps.
    for (const seq of [probes, [...probes].reverse(), [2500, 2600, 1200, 4500, 4600, 2100, 8100, 8200, 0]]) {
      for (const t of seq) {
        const expectedActive = cues.flatMap((c, i) => (c.startMs <= t && t < c.endMs ? [i] : []));
        let expectedAnchor = -1;
        for (let i = 0; i < cues.length; i++) if (cues[i]!.startMs <= t) expectedAnchor = i;
        expect(idx.query(t)).toEqual({ activeIndices: expectedActive, anchorIndex: expectedAnchor });
      }
    }
  });
});

describe("translation cue key parity & display fallback", () => {
  it("matches Go translate.CueKey SHA-256 prefix across ASCII, whitespace, and UTF-8 CJK", () => {
    expect(computeCueKey({ startMs: 1000, endMs: 2500, text: "Hello,   world!\n" })).toBe("18bc598a2b034e35");
    expect(computeCueKey({ startMs: 5000, endMs: 9000, text: "你好，世界！\t测试" })).toBe("1540c2c0345339e2");
    expect(computeCueKey({ startMs: 0, endMs: 1000, text: "Open-source audio player" })).toBe("7f124c2af12235f7");
  });

  it("resolves off, bilingual, translated, and always falls back to original when untranslated", () => {
    expect(normalizeTranslationMode("bilingual")).toBe("bilingual");
    expect(normalizeTranslationMode("translated")).toBe("translated");
    expect(normalizeTranslationMode("bogus")).toBe("off");

    expect(resolveCueTranslationDisplay("Hello world", "你好世界", "off")).toEqual({ main: "Hello world", sub: "" });
    expect(resolveCueTranslationDisplay("Hello world", "你好世界", "bilingual")).toEqual({
      main: "Hello world",
      sub: "你好世界",
    });
    expect(resolveCueTranslationDisplay("Hello world", "你好世界", "translated")).toEqual({
      main: "你好世界",
      sub: "",
    });
    // Missing or empty translation falls back to original text in all modes.
    expect(resolveCueTranslationDisplay("Hello world", undefined, "bilingual")).toEqual({
      main: "Hello world",
      sub: "",
    });
    expect(resolveCueTranslationDisplay("Hello world", "  ", "translated")).toEqual({
      main: "Hello world",
      sub: "",
    });
    // Identical translated text suppresses redundant secondary line.
    expect(resolveCueTranslationDisplay("2026", "2026", "bilingual")).toEqual({ main: "2026", sub: "" });
  });

  it("identifies local audio IDs by prefix", () => {
    expect(isLocalAudioId("local:abc123")).toBe(true);
    expect(isLocalAudioId("ep-1")).toBe(false);
    expect(isLocalAudioId(undefined)).toBe(false);
  });
});

describe("composeCaptionAt unified caption composition", () => {
  const cues = [
    { startMs: 1000, endMs: 4000, text: "First" },
    { startMs: 3000, endMs: 6000, text: "Second" },
    { startMs: 8000, endMs: 10000, text: "Third" },
  ];
  const translated = ["第一", "", "第三"];

  it("merges overlapping cues with partial translations and matches main window & overlay semantics", () => {
    const idx = new SubtitleIndex(cues);
    const entries: Record<string, string> = {
      [computeCueKey(cues[0]!)]: translated[0]!,
      [computeCueKey(cues[2]!)]: translated[2]!,
    };

    for (const mode of ["off", "bilingual", "translated"] as const) {
      for (const posMs of [500, 2000, 3500, 7000, 9000, 12000]) {
        const composed = composeCaptionAt(cues, idx, posMs, mode, (_c, i) => translated[i]);
        const mainSnap = deriveCaptionSnapshot(cues, posMs, {
          episodeId: "ep-1",
          loading: false,
          error: "",
          job: null,
          index: idx,
          translationMode: mode,
          translationEntries: entries,
        });
        const overlaySnap = resolveOverlayCue(cues, idx, posMs, mode, translated);

        expect(mainSnap.primaryText).toBe(composed.primaryText);
        expect(mainSnap.primarySubText).toBe(composed.primarySubText);
        expect(mainSnap.secondaryPrevText).toBe(composed.secondaryPrevText);
        expect(mainSnap.secondaryNextText).toBe(composed.secondaryNextText);
        expect(mainSnap.isActiveCue).toBe(composed.isActive);
        expect(mainSnap.activeCue).toBe(composed.activeCue);
        expect(mainSnap.showingOriginal).toBe(composed.showingOriginal);

        expect(overlaySnap.primaryText).toBe(composed.primaryText);
        expect(overlaySnap.primarySubText).toBe(composed.primarySubText);
        expect(overlaySnap.secondaryPrevText).toBe(composed.secondaryPrevText);
        expect(overlaySnap.secondaryNextText).toBe(composed.secondaryNextText);
        expect(overlaySnap.isActive).toBe(composed.isActive);
        expect(overlaySnap.activeCue).toBe(composed.activeCue);
        expect(overlaySnap.showingOriginal).toBe(composed.showingOriginal);
      }
    }

    // Overlapping cues at 3500ms with partial translation in bilingual mode:
    const overlap = composeCaptionAt(cues, idx, 3500, "bilingual", (_c, i) => translated[i]);
    expect(overlap.activeIndices).toEqual([0, 1]);
    expect(overlap.activeCue).toBeNull();
    expect(overlap.primaryText).toBe("First · Second");
    expect(overlap.primarySubText).toBe("第一 · Second");
    expect(overlap.prevIndex).toBe(-1);
    expect(overlap.nextIndex).toBe(2);
    expect(overlap.secondaryNextText).toBe("Third");

    // Translated mode replaces secondary neighbor text when available.
    const overlapTr = composeCaptionAt(cues, idx, 3500, "translated", (_c, i) => translated[i]);
    expect(overlapTr.primaryText).toBe("第一 · Second");
    expect(overlapTr.primarySubText).toBe("");
    expect(overlapTr.secondaryNextText).toBe("第三");
    expect(overlapTr.showingOriginal).toBe(false);
  });
});
