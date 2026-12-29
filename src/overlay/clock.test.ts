import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import type { PodcastTranscriptCue } from "../mygo";
import { SubtitleIndex } from "../utils/subtitles";
import { extrapolatePositionMs, nextCueBoundaryDelayMs, resolveOverlayCue } from "./clock";

const cues: PodcastTranscriptCue[] = [
  { startMs: 1000, endMs: 4000, text: "Alpha" },
  { startMs: 5000, endMs: 9000, text: "Beta" },
  { startMs: 10000, endMs: 14000, text: "Gamma" },
];

describe("overlay clock interpolation and scheduling", () => {
  it("extrapolates position at playback rate when playing and freezes when paused", () => {
    expect(extrapolatePositionMs({ positionMs: 2000, rate: 1.5, playing: true }, 100, 1100)).toBe(3500);
    expect(extrapolatePositionMs({ positionMs: 2000, rate: 1.5, playing: false }, 100, 5100)).toBe(2000);
  });

  it("schedules next cue boundary delay scaled by playback rate and stops when paused", () => {
    // At 2000ms, next boundary is end of Alpha at 4000ms -> 2000ms media / 2.0x = 1000ms wall (+4ms safety)
    expect(nextCueBoundaryDelayMs(cues, 2000, 2.0, true)).toBe(1004);
    expect(nextCueBoundaryDelayMs(cues, 2000, 2.0, false)).toBeNull();
    expect(nextCueBoundaryDelayMs(cues, 15000, 1.0, true)).toBeNull();
  });

  it("resolves active, previous, and next cues for overlay rendering and skip buttons", () => {
    const idx = new SubtitleIndex(cues);
    const res = resolveOverlayCue(cues, idx, 6000);
    expect(res.primaryText).toBe("Beta");
    expect(res.secondaryPrevText).toBe("Alpha");
    expect(res.secondaryNextText).toBe("Gamma");
    expect(res.isActive).toBe(true);
    expect(res.prevCueStartMs).toBe(1000);
    expect(res.nextCueStartMs).toBe(10000);
  });

  it("keeps the overlay bundle strictly isolated from player.ts, store.ts, and stores/podcast.ts", () => {
    const overlayDir = __dirname;
    const files = readdirSync(overlayDir).filter((f) => /\.(ts|tsx)$/.test(f) && !f.endsWith(".test.ts"));
    const forbidden = [/\bfrom\s+["']\.\.\/player["']/, /\bfrom\s+["']\.\.\/store["']/, /\bfrom\s+["']\.\.\/stores\/podcast["']/];
    for (const file of files) {
      const content = readFileSync(join(overlayDir, file), "utf8");
      for (const re of forbidden) {
        expect(re.test(content), `${file} must not import main app player/store`).toBe(false);
      }
    }
    // Shared TimedCaptionText used by OverlayApp must stay transitively free of player.ts.
    const timedCaptionSrc = readFileSync(join(overlayDir, "../components/podcast/TimedCaptionText.tsx"), "utf8");
    expect(timedCaptionSrc).not.toMatch(/useWordHighlight|\.\.\/player/);
  });
});
