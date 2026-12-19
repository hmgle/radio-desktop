import { describe, expect, it, vi } from "vitest";
import type { PodcastTranscriptCue } from "../mygo";

vi.mock("../player", () => ({
  player: {
    setVolume: vi.fn(),
    setMuted: vi.fn(),
    stop: vi.fn(),
  },
}));
vi.mock("../mygo", () => ({ Service: {}, events: {} }));

import { buildCaptionFrame, sliceLookaheadCues } from "./captionPublisher";

const sampleCues: PodcastTranscriptCue[] = Array.from({ length: 20 }, (_, i) => ({
  startMs: i * 5000,
  endMs: i * 5000 + 4000,
  text: `Cue ${i}`,
}));

describe("captionPublisher frame derivation", () => {
  it("slices a bounded look-ahead window centered around current position", () => {
    const windowCues = sliceLookaheadCues(sampleCues, 52_000); // index 10
    expect(windowCues[0]?.text).toBe("Cue 8");
    expect(windowCues[windowCues.length - 1]?.text).toBe("Cue 18");
    expect(windowCues.length).toBe(11);
  });

  it("builds consistent CaptionFrame with clock and ASR state", () => {
    const frame = buildCaptionFrame({
      seq: 3,
      episodeId: "ep-1",
      title: "Show Ep",
      playing: true,
      positionMs: 12_345,
      rate: 1.5,
      cues: sampleCues,
      loading: false,
      error: "",
      job: null,
    });
    expect(frame.seq).toBe(3);
    expect(frame.status).toBe("ready");
    expect(frame.clock).toEqual({ positionMs: 12345, rate: 1.5, playing: true });
    expect(frame.cues.length).toBeGreaterThan(0);
  });
});
