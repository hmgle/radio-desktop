import { describe, expect, it } from "vitest";
import { estimateSubtitleCueHeight, VirtualHeightIndex } from "./virtualHeightIndex";

describe("VirtualHeightIndex", () => {
  it("computes exact offsets, totals, updates, and visibility lookups with row gaps", () => {
    const heights = [30, 60, 45, 90, 30];
    const gap = 4;
    const idx = new VirtualHeightIndex(heights, gap);

    // Expected offsets: 0, 34, 98, 147, 241; total = 241 + 30 = 271.
    expect(idx.totalHeight()).toBe(271);
    expect(idx.offsetOf(0)).toBe(0);
    expect(idx.offsetOf(1)).toBe(34);
    expect(idx.offsetOf(2)).toBe(98);
    expect(idx.offsetOf(3)).toBe(147);
    expect(idx.offsetOf(4)).toBe(241);
    expect(idx.offsetOf(5)).toBe(271);

    // Boundary checks including inside the 4px gap between rows.
    expect(idx.findFirstVisibleIndex(0)).toBe(0);
    expect(idx.findFirstVisibleIndex(29.9)).toBe(0);
    expect(idx.findFirstVisibleIndex(30)).toBe(1); // in gap after row 0
    expect(idx.findFirstVisibleIndex(33.9)).toBe(1);
    expect(idx.findFirstVisibleIndex(34)).toBe(1);
    expect(idx.findFirstVisibleIndex(93.9)).toBe(1);
    expect(idx.findFirstVisibleIndex(94)).toBe(2); // in gap after row 1
    expect(idx.findFirstVisibleIndex(999)).toBe(4);

    expect(idx.findLastVisibleIndex(0)).toBe(0);
    expect(idx.findLastVisibleIndex(34)).toBe(0);
    expect(idx.findLastVisibleIndex(34.1)).toBe(1);
    expect(idx.findLastVisibleIndex(147)).toBe(2);
    expect(idx.findLastVisibleIndex(148)).toBe(3);
    expect(idx.findLastVisibleIndex(999)).toBe(4);

    // Dynamic update of row 1 from 60 -> 100 (+40).
    expect(idx.setHeight(1, 100)).toBe(40);
    expect(idx.totalHeight()).toBe(311);
    expect(idx.offsetOf(1)).toBe(34);
    expect(idx.offsetOf(2)).toBe(138);
    expect(idx.offsetOf(3)).toBe(187);
    expect(idx.offsetOf(4)).toBe(281);
    expect(idx.findFirstVisibleIndex(133)).toBe(1);
    expect(idx.findFirstVisibleIndex(134)).toBe(2);
  });

  it("maintains paddingTop + rendered slice + paddingBottom === totalHeight across 5000 variable rows", () => {
    const n = 5000;
    const gap = 4;
    const heights = Array.from({ length: n }, (_, i) => 28 + ((i * 37) % 110));
    const idx = new VirtualHeightIndex(heights, gap);

    // Apply some dynamic height mutations.
    for (let i = 0; i < n; i += 73) {
      idx.setHeight(i, 40 + (i % 90));
    }

    // Cross-check prefix sum consistency and computeRange invariants at multiple scroll offsets.
    for (const scroll of [0, 500, 12_345, 150_000, idx.totalHeight() - 200, idx.totalHeight() + 500]) {
      const range = idx.computeRange(scroll, 384, 10);
      expect(range.start).toBeGreaterThanOrEqual(0);
      expect(range.end).toBeGreaterThan(range.start);
      expect(range.end).toBeLessThanOrEqual(n);
      expect(range.end - range.start).toBeLessThan(60);

      let renderedHeight = 0;
      for (let i = range.start; i < range.end; i++) {
        renderedHeight += idx.heightOf(i);
        if (i < range.end - 1) renderedHeight += gap;
      }
      expect(range.paddingTop + renderedHeight + range.paddingBottom).toBeCloseTo(idx.totalHeight(), 6);
    }
  });

  it("estimates taller heights for longer text, line breaks, and larger font sizes", () => {
    const short14 = estimateSubtitleCueHeight("Hello world", 14, 420);
    const long14 = estimateSubtitleCueHeight("A".repeat(240), 14, 420);
    const multiline14 = estimateSubtitleCueHeight("Line 1\nLine 2\nLine 3", 14, 420);
    const long22 = estimateSubtitleCueHeight("A".repeat(240), 22, 420);

    expect(short14).toBeGreaterThanOrEqual(24);
    expect(long14).toBeGreaterThan(short14);
    expect(multiline14).toBeGreaterThan(short14);
    expect(long22).toBeGreaterThan(long14);
  });
});
