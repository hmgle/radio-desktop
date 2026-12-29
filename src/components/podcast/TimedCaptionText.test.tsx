// @vitest-environment jsdom
import { act, cleanup, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PodcastTranscriptCue } from "../../mygo";
import { TimedCaptionText } from "./TimedCaptionText";

const sampleCue: PodcastTranscriptCue = {
  startMs: 1000,
  endMs: 3000,
  text: "Hello world today",
  words: [0, 5, 500, 11, 1000, 17],
};

describe("TimedCaptionText", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("matchMedia", () => ({
      matches: false,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }));
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("renders cumulative read/active/unread word states and advances via scheduled boundary timers", () => {
    let posMs = 1100;
    const { container } = render(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        playing
        rate={1}
        getPositionMs={() => posMs}
        clockRevision={0}
        variant="zen"
      />,
    );

    const states = () =>
      Array.from(container.querySelectorAll("[data-word-state]")).map((el) => ({
        text: el.textContent,
        state: el.getAttribute("data-word-state"),
      }));

    expect(states()).toEqual([
      { text: "Hello", state: "active" },
      { text: " world", state: "unread" },
      { text: " today", state: "unread" },
    ]);

    // Advance playback past 1500ms and fire the scheduled word timer.
    posMs = 1550;
    act(() => {
      vi.advanceTimersByTime(450);
    });
    expect(states()).toEqual([
      { text: "Hello", state: "read" },
      { text: " world", state: "active" },
      { text: " today", state: "unread" },
    ]);

    // Advance past 2000ms.
    posMs = 2100;
    act(() => {
      vi.advanceTimersByTime(500);
    });
    expect(states()).toEqual([
      { text: "Hello", state: "read" },
      { text: " world", state: "read" },
      { text: " today", state: "active" },
    ]);
  });

  it("falls back to plain text when disabled, reduced motion is active, or container truncates", () => {
    let reducedMatches = false;
    let onMediaChange: (() => void) | null = null;
    vi.stubGlobal("matchMedia", () => ({
      get matches() {
        return reducedMatches;
      },
      addEventListener: (_ev: string, fn: () => void) => {
        onMediaChange = fn;
      },
      removeEventListener: vi.fn(),
    }));

    const { container, rerender } = render(
      <TimedCaptionText
        cue={sampleCue}
        enabled={false}
        playing
        rate={1}
        getPositionMs={() => 1600}
        clockRevision={0}
        variant="bar"
      />,
    );
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);
    expect(container.textContent).toBe("Hello world today");

    // Enabling word highlighting works when reduced motion is off.
    rerender(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        playing
        rate={1}
        getPositionMs={() => 1600}
        clockRevision={1}
        variant="bar"
      />,
    );
    expect(container.querySelectorAll("[data-word-state]").length).toBe(3);

    // Live OS Reduced Motion toggle immediately forces plain text.
    reducedMatches = true;
    act(() => {
      onMediaChange?.();
    });
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);

    // Turning reduced motion off restores spans; line-clamp overflow falls back to plain text.
    reducedMatches = false;
    act(() => {
      onMediaChange?.();
    });
    expect(container.querySelectorAll("[data-word-state]").length).toBe(3);

    const clampedEl = document.createElement("p");
    Object.defineProperty(clampedEl, "clientHeight", { value: 40 });
    Object.defineProperty(clampedEl, "scrollHeight", { value: 84 });
    rerender(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        playing
        rate={1}
        getPositionMs={() => 1600}
        clockRevision={2}
        variant="overlay"
        containerRef={{ current: clampedEl }}
      />,
    );
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);
    expect(container.textContent).toBe("Hello world today");
  });
});
