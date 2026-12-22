// @vitest-environment jsdom
import { act, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { CaptionFrame } from "../mygo";
import { OverlayApp } from "./OverlayApp";

let emit: (frame: CaptionFrame) => void;
let resolveStartup: (frame: CaptionFrame) => void;

vi.mock("../i18n", () => ({ useLocale: () => {} }));
vi.mock("../mygo", () => ({
  Service: {
    getSettings: async () => ({}),
    getCaptionOverlayState: async () => ({ open: true, locked: false }),
    getCaptionOverlayFrame: () => new Promise((resolve) => { resolveStartup = resolve; }),
  },
  events: {
    captionFrame: { on: (fn: typeof emit) => { emit = fn; return vi.fn(); } },
    overlayState: { on: () => vi.fn() },
    settingsChanged: { on: () => vi.fn() },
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
