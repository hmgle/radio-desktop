// @vitest-environment jsdom
import { useState } from "react";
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
    const readClock = () => ({ positionMs: posMs, advancing: true });
    const { container } = render(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        rate={1}
        readClock={readClock}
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

  it("never skips the final word if clock crosses boundary between render and effect (P1-1)", () => {
    const twoWordCue: PodcastTranscriptCue = {
      startMs: 0,
      endMs: 1000,
      text: "Hello world",
      words: [0, 5, 500, 11],
    };
    let reads = 0;
    // Render reads 499ms (first word active); effect immediately reads 500ms (crossed last word!).
    const readClock = () => {
      reads++;
      return { positionMs: reads === 1 ? 499 : 500, advancing: true };
    };
    const { container } = render(
      <TimedCaptionText
        cue={twoWordCue}
        enabled
        rate={1}
        readClock={readClock}
        clockRevision={0}
        variant="bar"
      />,
    );
    expect(vi.getTimerCount()).toBe(1);
    act(() => {
      vi.advanceTimersByTime(1);
    });
    expect(
      Array.from(container.querySelectorAll("[data-word-state]")).map((el) => el.getAttribute("data-word-state")),
    ).toEqual(["read", "active"]);
  });

  it("stops scheduling timers completely when frozen 1ms before a word boundary (P1-3) and backs off on silent stall (P2-2)", () => {
    const { container, unmount } = render(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        rate={1}
        readClock={() => ({ positionMs: 1499, advancing: false })}
        clockRevision={0}
        variant="overlay"
      />,
    );
    expect(container.querySelectorAll("[data-word-state]").length).toBe(3);
    expect(vi.getTimerCount()).toBe(0);
    unmount();

    // Silent stall where advancing stays true but position stays stuck at 1499ms:
    // timer wakes must back off to >= 250ms instead of spinning at 12ms (~83Hz).
    let reads = 0;
    const stallView = render(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        rate={1}
        readClock={() => {
          reads++;
          return { positionMs: 1499, advancing: true };
        }}
        clockRevision={0}
        variant="bar"
      />,
    );
    const readsAfterMount = reads;
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    // Without backoff, 1000ms / 12ms would trigger ~83 wakes (~166 reads).
    // With 12 -> 100 -> 250ms backoff, total additional reads stay well under 20.
    expect(reads - readsAfterMount).toBeLessThan(20);
    stallView.unmount();
  });

  it("detects truncation on first real parent-child mount and reacts to ResizeObserver (P2-4)", () => {
    let roCallback: (() => void) | null = null;
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(cb: () => void) {
          roCallback = cb;
        }
        observe() {}
        disconnect() {}
      },
    );

    let clamped = true;
    function Parent() {
      const [el, setEl] = useState<HTMLParagraphElement | null>(null);
      return (
        <p
          ref={(node) => {
            if (node) {
              Object.defineProperty(node, "clientHeight", { get: () => 40, configurable: true });
              Object.defineProperty(node, "scrollHeight", { get: () => (clamped ? 90 : 40), configurable: true });
            }
            setEl(node);
          }}
        >
          <TimedCaptionText
            cue={sampleCue}
            enabled
            rate={1}
            readClock={() => ({ positionMs: 1600, advancing: false })}
            clockRevision={0}
            variant="bar"
            containerEl={el}
          />
        </p>
      );
    }

    const { container } = render(<Parent />);
    // Truncated on very first mount -> falls back to plain text.
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);
    expect(container.textContent).toBe("Hello world today");

    // Window widens so text no longer clamps -> ResizeObserver restores word spans.
    clamped = false;
    act(() => {
      roCallback?.();
    });
    expect(container.querySelectorAll("[data-word-state]").length).toBe(3);

    // Window narrows again -> falls back to plain text.
    clamped = true;
    act(() => {
      roCallback?.();
    });
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);
  });

  it("falls back to plain text when disabled or reduced motion toggles on", () => {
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
        rate={1}
        readClock={() => ({ positionMs: 1600, advancing: false })}
        clockRevision={0}
        variant="bar"
      />,
    );
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);

    rerender(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        rate={1}
        readClock={() => ({ positionMs: 1600, advancing: false })}
        clockRevision={1}
        variant="bar"
      />,
    );
    expect(container.querySelectorAll("[data-word-state]").length).toBe(3);

    reducedMatches = true;
    act(() => {
      onMediaChange?.();
    });
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);
  });

  it("renders list variant classes for read, active, and unread words", () => {
    const { container } = render(
      <TimedCaptionText
        cue={sampleCue}
        enabled
        rate={1}
        readClock={() => ({ positionMs: 1600, advancing: false })}
        clockRevision={0}
        variant="list"
      />,
    );
    const spans = Array.from(container.querySelectorAll("[data-word-state]"));
    expect(spans.map((el) => el.getAttribute("data-word-state"))).toEqual(["read", "active", "unread"]);
    expect(spans[0]!.className).toContain("text-[var(--accent)]/90");
    expect(spans[1]!.className).toContain("text-[var(--accent)]");
    expect(spans[2]!.className).toContain("text-neutral-500/75");
  });
});
