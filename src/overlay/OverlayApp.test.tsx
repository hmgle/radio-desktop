// @vitest-environment jsdom
import { act, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { CaptionFrame } from "../mygo";
import { OverlayApp } from "./OverlayApp";

let emit: (frame: CaptionFrame) => void;
let emitSettings: (st: Record<string, unknown>) => void;
let resolveStartup: (frame: CaptionFrame) => void;

vi.mock("../utils/localeHook", () => ({ useLocale: () => "en" }));
vi.mock("./runtime", () => ({
  OverlayService: {
    getSettings: async () => ({}),
    getCaptionOverlayState: async () => ({ open: true, locked: false }),
    getCaptionOverlayFrame: () => new Promise((resolve) => { resolveStartup = resolve; }),
  },
  overlayEvents: {
    captionFrame: { on: (fn: typeof emit) => { emit = fn; return vi.fn(); } },
    overlayState: { on: () => vi.fn() },
    settingsChanged: { on: (fn: typeof emitSettings) => { emitSettings = fn; return vi.fn(); } },
  },
}));

function frame(publisherId: number, seq: number, episodeId: string): CaptionFrame {
  return {
    publisherId, seq, episodeId, title: episodeId, status: "ready",
    clock: { playing: false, rate: 1, positionMs: 0 },
    cues: [{ startMs: 0, endMs: 1000, text: episodeId }],
  };
}

it("ignores delayed startup and event frames across episodes and publisher mounts", async () => {
  const view = render(<OverlayApp />);
  act(() => emit(frame(1, 101, "B")));
  await act(async () => resolveStartup(frame(1, 100, "A")));
  expect(screen.getByText("B")).toBeTruthy();
  act(() => emit(frame(1, 99, "A")));
  expect(screen.getByText("B")).toBeTruthy();
  act(() => emit(frame(2, 1, "C")));
  act(() => emit(frame(1, 102, "B")));
  expect(screen.getByText("C")).toBeTruthy();
  view.unmount();
});

it("renders bilingual and translated captions with fallback to original", async () => {
  const view = render(<OverlayApp />);
  act(() =>
    emit({
      publisherId: 3,
      seq: 1,
      episodeId: "ep-tr",
      title: "Episode TR",
      status: "ready",
      clock: { playing: false, rate: 1, positionMs: 500 },
      cues: [{ startMs: 0, endMs: 2000, text: "Good morning" }],
      translationMode: "bilingual",
      translatedCues: ["早上好"],
    }),
  );
  expect(screen.getByText("Good morning")).toBeTruthy();
  expect(screen.getByText("早上好")).toBeTruthy();

  act(() =>
    emit({
      publisherId: 3,
      seq: 2,
      episodeId: "ep-tr",
      title: "Episode TR",
      status: "ready",
      clock: { playing: false, rate: 1, positionMs: 500 },
      cues: [{ startMs: 0, endMs: 2000, text: "Good morning" }],
      translationMode: "translated",
      translatedCues: [""],
    }),
  );
  // Empty translation falls back to original text.
  expect(screen.getByText("Good morning")).toBeTruthy();
  view.unmount();
});

it("drops preview line and fits bilingual captions without overflow in compact 768x87 and 320x56 viewports", async () => {
  const { computeOverlayFitPlan } = await import("./fitLayout");
  const orig = "showI am your ghost He, the train to London leave at 645 tomorrow morning, we will be right back after a short break.";
  const trans = "你的幽灵:何,明天早上645点开往伦敦的火车,过了一会儿后我们马上就回来。";
  const next = "Thank you very much for listening. So name we thought come out and not on you.";

  // Reproduces the exact Xvfb 1280x1024 saved 768x112 (innerHeight=87) bilingual case.
  const plan87 = computeOverlayFitPlan({
    viewportWidth: 768,
    viewportHeight: 87,
    baseFontSize: 28,
    primaryText: orig,
    primarySubText: trans,
    secondaryText: next,
  });
  expect(plan87.showSecondary).toBe(false);
  expect(plan87.primaryFontPx).toBeLessThan(28);
  expect(plan87.primaryFontPx).toBeGreaterThanOrEqual(11);
  expect(plan87.subFontPx).toBeGreaterThanOrEqual(10);

  // Extreme small window + max 64px font preference still drops preview and keeps both primary & translation bounded.
  const planTiny = computeOverlayFitPlan({
    viewportWidth: 320,
    viewportHeight: 56,
    baseFontSize: 64,
    primaryText: orig,
    primarySubText: trans,
    secondaryText: next,
  });
  expect(planTiny.showSecondary).toBe(false);
  expect(planTiny.primaryLines).toBe(1);
  expect(planTiny.subLines).toBe(1);
  expect(planTiny.primaryFontPx + planTiny.subFontPx).toBeLessThanOrEqual(40);

  // Verify live OverlayApp renders primary + translation while dropping secondary preview at 768x87.
  const prevW = window.innerWidth;
  const prevH = window.innerHeight;
  Object.defineProperty(window, "innerWidth", { value: 768, configurable: true });
  Object.defineProperty(window, "innerHeight", { value: 87, configurable: true });
  try {
    const view = render(<OverlayApp />);
    act(() =>
      emit({
        publisherId: 4,
        seq: 1,
        episodeId: "ep-compact",
        title: "Compact Overlay",
        status: "ready",
        clock: { playing: false, rate: 1, positionMs: 500 },
        cues: [
          { startMs: 0, endMs: 5000, text: orig },
          { startMs: 5000, endMs: 9000, text: next },
        ],
        translationMode: "bilingual",
        translatedCues: [trans, ""],
      }),
    );
    expect(screen.getByText(orig)).toBeTruthy();
    expect(screen.getByText(trans)).toBeTruthy();
    expect(screen.queryByText(next)).toBeNull();
    view.unmount();
  } finally {
    Object.defineProperty(window, "innerWidth", { value: prevW, configurable: true });
    Object.defineProperty(window, "innerHeight", { value: prevH, configurable: true });
  }
});

it("highlights SenseVoice words in overlay without rewinding clock on non-clock translation updates", async () => {
  vi.useFakeTimers();
  try {
    const view = render(<OverlayApp />);
    act(() => {
      emitSettings({ subtitleWordHighlight: true });
      emit({
        publisherId: 5,
        seq: 1,
        episodeId: "ep-words",
        title: "Word Overlay",
        status: "ready",
        clock: { playing: true, rate: 1, positionMs: 100 },
        cues: [{ startMs: 0, endMs: 3000, text: "Hello world now", words: [0, 5, 500, 11, 1200, 15] }],
        translationMode: "bilingual",
        translatedCues: [""],
      });
    });

    const states = () =>
      Array.from(view.container.querySelectorAll("[data-word-state]")).map((el) => [
        el.textContent,
        el.getAttribute("data-word-state"),
      ]);
    expect(states()).toEqual([
      ["Hello", "active"],
      [" world", "unread"],
      [" now", "unread"],
    ]);

    // Advance 500ms (extrapolated position = 600ms -> " world" is active).
    act(() => {
      vi.advanceTimersByTime(500);
    });
    expect(states()).toEqual([
      ["Hello", "read"],
      [" world", "active"],
      [" now", "unread"],
    ]);

    // A late translation arrives carrying the stale 100ms clock snapshot:
    // OverlayApp must preserve the original anchor and NOT rewind to "Hello".
    act(() => {
      emit({
        publisherId: 5,
        seq: 2,
        episodeId: "ep-words",
        title: "Word Overlay",
        status: "ready",
        clock: { playing: true, rate: 1, positionMs: 100 },
        cues: [{ startMs: 0, endMs: 3000, text: "Hello world now", words: [0, 5, 500, 11, 1200, 15] }],
        translationMode: "bilingual",
        translatedCues: ["你好世界"],
      });
    });
    expect(states()).toEqual([
      ["Hello", "read"],
      [" world", "active"],
      [" now", "unread"],
    ]);
    expect(screen.getByText("你好世界")).toBeTruthy();

    // Switching to translated-only mode falls back to plain translated line.
    act(() => {
      emit({
        publisherId: 5,
        seq: 3,
        episodeId: "ep-words",
        title: "Word Overlay",
        status: "ready",
        clock: { playing: true, rate: 1, positionMs: 700 },
        cues: [{ startMs: 0, endMs: 3000, text: "Hello world now", words: [0, 5, 500, 11, 1200, 15] }],
        translationMode: "translated",
        translatedCues: ["你好世界"],
      });
    });
    expect(view.container.querySelectorAll("[data-word-state]").length).toBe(0);
    expect(screen.getByText("你好世界")).toBeTruthy();
    view.unmount();
  } finally {
    vi.useRealTimers();
  }
});

it("caps VOD extrapolation within budget during stalled playing heartbeats and stops advancing while buffering (P1-2, P2-3)", () => {
  vi.useFakeTimers();
  try {
    const view = render(<OverlayApp />);
    const cues = [
      { startMs: 0, endMs: 2000, text: "First cue" },
      { startMs: 2000, endMs: 4000, text: "Second cue" },
      { startMs: 4000, endMs: 6000, text: "Third cue" },
    ];
    for (let seq = 1; seq <= 5; seq++) {
      act(() => {
        emit({
          publisherId: 6,
          seq,
          episodeId: "ep-stall",
          title: "Stall Ep",
          status: "ready",
          clock: { playing: true, advancing: true, rate: 1, positionMs: 0 },
          cues,
        });
      });
      act(() => {
        vi.advanceTimersByTime(1000);
      });
    }
    // VOD extrapolation caps at 1800ms -> primary stays on First cue (within budget) instead of drifting into Second/Third cue.
    expect(view.container.querySelector('[data-overlay-role="primary"]')?.textContent).toBe("First cue");
    expect(screen.queryByText("Third cue")).toBeNull();

    // Buffering frame (playing: true, advancing: false) freezes position while preserving playing intent.
    act(() => {
      emit({
        publisherId: 6,
        seq: 6,
        episodeId: "ep-stall",
        title: "Stall Ep",
        status: "ready",
        clock: { playing: true, advancing: false, rate: 1, positionMs: 500 },
        cues,
      });
      vi.advanceTimersByTime(3000);
    });
    expect(view.container.querySelector('[data-overlay-role="primary"]')?.textContent).toBe("First cue");
    view.unmount();
  } finally {
    vi.useRealTimers();
  }
});
