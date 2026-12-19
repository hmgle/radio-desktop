import { describe, expect, it } from "vitest";
import type { PodcastTranscriptCue } from "../mygo";
import { deriveCaptionSnapshot } from "./useCaptionModel";

const cues: PodcastTranscriptCue[] = [
  { startMs: 1000, endMs: 4000, text: "First line" },
  { startMs: 3000, endMs: 5000, text: "Overlapping line" },
  { startMs: 8000, endMs: 12000, text: "Third line" },
];

describe("deriveCaptionSnapshot", () => {
  it("returns idle when no episode is active", () => {
    const snap = deriveCaptionSnapshot([], 0, { episodeId: "", loading: false, error: "", job: null });
    expect(snap.status).toBe("idle");
    expect(snap.primaryText).toBe("");
  });

  it("joins overlapping active cues and exposes prev/next context", () => {
    const snap = deriveCaptionSnapshot(cues, 3500, { episodeId: "ep-1", loading: false, error: "", job: null });
    expect(snap.status).toBe("ready");
    expect(snap.isActiveCue).toBe(true);
    expect(snap.activeIndices).toEqual([0, 1]);
    expect(snap.primaryText).toBe("First line · Overlapping line");
    expect(snap.secondaryNextText).toBe("Third line");
  });

  it("falls back to anchor cue during gaps between cues", () => {
    const snap = deriveCaptionSnapshot(cues, 6500, { episodeId: "ep-1", loading: false, error: "", job: null });
    expect(snap.status).toBe("ready");
    expect(snap.isActiveCue).toBe(false);
    expect(snap.anchorIndex).toBe(1);
    expect(snap.primaryText).toBe("Overlapping line");
    expect(snap.secondaryPrevText).toBe("First line");
    expect(snap.secondaryNextText).toBe("Third line");
  });

  it("reports ASR loadingModel and generating progress states", () => {
    const loading = deriveCaptionSnapshot([], 0, {
      episodeId: "ep-1",
      loading: false,
      error: "",
      job: {
        revision: 1,
        episodeId: "ep-1",
        episodeTitle: "Ep",
        status: "loading",
        positionMs: 0,
        coveredWindows: 0,
        totalWindows: 10,
        cueCount: 0,
      },
    });
    expect(loading.status).toBe("loadingModel");
    expect(loading.isLoadingModel).toBe(true);

    const gen = deriveCaptionSnapshot([], 0, {
      episodeId: "ep-1",
      loading: false,
      error: "",
      job: {
        revision: 2,
        episodeId: "ep-1",
        episodeTitle: "Ep",
        status: "generating",
        positionMs: 30_000,
        coveredWindows: 4,
        totalWindows: 10,
        cueCount: 0,
      },
    });
    expect(gen.status).toBe("generating");
    expect(gen.progressPct).toBe(40);
  });
});
