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
