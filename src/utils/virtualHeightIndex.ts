export interface DynamicVirtualRange {
  start: number;
  end: number;
  paddingTop: number;
  paddingBottom: number;
}

/**
 * Fenwick-tree-backed dynamic row-height index.
 *
 * Supports O(log N) prefix offsets, O(log N) single-row height updates, and
 * O(log N) offset-to-index lookup without DOM traversal or full-list scans.
 */
export class VirtualHeightIndex {
  readonly length: number;
  readonly gap: number;
  private readonly heights: Float64Array;
  private readonly bit: Float64Array;
  private readonly highBit: number;
  private total: number;

  constructor(heights: ArrayLike<number>, gap = 0) {
    const n = heights.length;
    this.length = n;
    this.gap = Math.max(0, gap);
    this.heights = new Float64Array(n);
    this.bit = new Float64Array(n + 1);

    let hb = 1;
    while (hb * 2 <= n) hb <<= 1;
    this.highBit = n > 0 ? hb : 0;

    let total = 0;
    for (let i = 0; i < n; i++) {
      const h = sanitizeHeight(heights[i]!);
      this.heights[i] = h;
      const slot = h + (i < n - 1 ? this.gap : 0);
      total += slot;
      const idx = i + 1;
      this.bit[idx] = this.bit[idx]! + slot;
      const parent = idx + (idx & -idx);
      if (parent <= n) {
        this.bit[parent] = this.bit[parent]! + this.bit[idx]!;
      }
    }
    this.total = total;
  }

  heightOf(index: number): number {
    if (index < 0 || index >= this.length) return 0;
    return this.heights[index]!;
  }

  totalHeight(): number {
    return this.total;
  }

  /** Top offset of item `index` relative to content start (0 for index 0). */
  offsetOf(index: number): number {
    if (index <= 0 || this.length === 0) return 0;
    if (index >= this.length) return this.total;
    let sum = 0;
    for (let i = index; i > 0; i -= i & -i) {
      sum += this.bit[i]!;
    }
    return sum;
  }

  /** Updates item `index`'s height in O(log N) and returns `nextHeight - prevHeight`. */
  setHeight(index: number, nextHeight: number): number {
    if (index < 0 || index >= this.length) return 0;
    const sanitized = sanitizeHeight(nextHeight);
    const prev = this.heights[index]!;
    const delta = sanitized - prev;
    if (delta === 0) return 0;
    this.heights[index] = sanitized;
    this.total += delta;
    for (let i = index + 1; i <= this.length; i += i & -i) {
      this.bit[i] = this.bit[i]! + delta;
    }
    return delta;
  }

  /**
   * Returns the first item index whose bottom (`offsetOf(i) + heightOf(i)`) is
   * strictly greater than `scrollOffset`, or `length - 1` if scrolled past end.
   */
  findFirstVisibleIndex(scrollOffset: number): number {
    if (this.length === 0) return 0;
    if (scrollOffset <= 0) return 0;

    let idx = 0;
    let acc = 0;
    for (let step = this.highBit; step > 0; step >>= 1) {
      const next = idx + step;
      if (next <= this.length && acc + this.bit[next]! <= scrollOffset) {
        idx = next;
        acc += this.bit[next]!;
      }
    }
    if (idx >= this.length) return this.length - 1;
    // If scrollOffset falls in the inter-row gap after `idx`, advance to `idx + 1`.
    if (idx + 1 < this.length && acc + this.heights[idx]! <= scrollOffset) {
      return idx + 1;
    }
    return idx;
  }

  /**
   * Returns the last item index whose top (`offsetOf(i)`) is strictly less than
   * `viewportBottom`, or `0` if `viewportBottom <= 0`.
   */
  findLastVisibleIndex(viewportBottom: number): number {
    if (this.length === 0 || viewportBottom <= 0) return 0;

    let idx = 0;
    let acc = 0;
    for (let step = this.highBit; step > 0; step >>= 1) {
      const next = idx + step;
      if (next <= this.length && acc + this.bit[next]! < viewportBottom) {
        idx = next;
        acc += this.bit[next]!;
      }
    }
    return Math.min(idx, this.length - 1);
  }

  computeRange(scrollOffset: number, viewportHeight: number, overscan: number): DynamicVirtualRange {
    if (this.length === 0) {
      return { start: 0, end: 0, paddingTop: 0, paddingBottom: 0 };
    }
    const clampedScroll = Math.max(0, scrollOffset);
    const vp = Math.max(1, viewportHeight);
    const pad = Math.max(0, overscan);
    const first = this.findFirstVisibleIndex(clampedScroll);
    const last = this.findLastVisibleIndex(clampedScroll + vp);
    const start = Math.max(0, first - pad);
    const end = Math.min(this.length, Math.max(start + 1, last + 1 + pad));
    const paddingTop = this.offsetOf(start);
    const renderedBottom = this.offsetOf(end - 1) + this.heights[end - 1]!;
    const paddingBottom = Math.max(0, this.total - renderedBottom);
    return { start, end, paddingTop, paddingBottom };
  }
}

function sanitizeHeight(h: number): number {
  return Number.isFinite(h) && h > 1 ? h : 1;
}

/**
 * Estimates a subtitle cue row's rendered pixel height before DOM measurement.
 * Accounts for font size, `leading-relaxed` (1.625), vertical button padding,
 * explicit line breaks, and approximate CJK vs Latin character widths.
 */
export function estimateSubtitleCueHeight(text: string, fontSize: number, contentWidth: number): number {
  // SubtitleCueRow uses `px-2.5` (20px) + `w-12` timestamp (48px) + `gap-2.5` (10px) = 78px.
  const textColWidth = Math.max(120, (contentWidth > 0 ? contentWidth : 440) - 78);
  const lineHeight = fontSize * 1.625;
  const verticalPadding = 12; // py-1.5 = 6px * 2

  let lines = 1;
  let lineWidth = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code === 10) {
      lines++;
      lineWidth = 0;
      continue;
    }
    const charW = code > 0x2e80 ? fontSize : fontSize * 0.58;
    lineWidth += charW;
    if (lineWidth > textColWidth) {
      lines++;
      lineWidth = charW;
    }
  }
  return Math.max(24, Math.ceil(lines * lineHeight + verticalPadding));
}
