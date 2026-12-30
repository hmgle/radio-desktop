import { estimateWrappedLines } from "./subtitleCore";

export interface DynamicVirtualRange { start: number; end: number; paddingTop: number; paddingBottom: number; }
const sanitizeHeight = (h: number) => (Number.isFinite(h) && h > 1 ? h : 1);

export class VirtualHeightIndex {
  length: number;
  readonly gap: number;
  private capacity: number;
  private heights: Float64Array;
  private bit: Float64Array;
  private highBit: number;
  private total: number;

  constructor(heights: ArrayLike<number>, gap = 0) {
    const n = heights.length;
    this.length = n; this.gap = Math.max(0, gap); this.capacity = n;
    this.heights = new Float64Array(n); this.bit = new Float64Array(n + 1);
    let hb = 1; while (hb * 2 <= n) hb <<= 1;
    this.highBit = n > 0 ? hb : 0;
    let total = 0;
    for (let i = 0; i < n; i++) {
      const h = (this.heights[i] = sanitizeHeight(heights[i]!)), slot = h + (i < n - 1 ? this.gap : 0), idx = i + 1;
      total += slot; this.bit[idx] = this.bit[idx]! + slot;
      const parent = idx + (idx & -idx);
      if (parent <= n) this.bit[parent] = this.bit[parent]! + this.bit[idx]!;
    }
    this.total = total;
  }

  append(extraHeights: ArrayLike<number>): void {
    const add = extraHeights.length;
    if (!add) return;
    const prevLen = this.length, nextLen = prevLen + add;
    if (nextLen > this.capacity) {
      let nextCap = Math.max(16, this.capacity * 2);
      while (nextCap < nextLen) nextCap *= 2;
      const nextHeights = new Float64Array(nextCap), nextBit = new Float64Array(nextCap + 1);
      nextHeights.set(this.heights.subarray(0, prevLen));
      for (let i = 0; i < add; i++) nextHeights[prevLen + i] = sanitizeHeight(extraHeights[i]!);
      let total = 0;
      for (let idx = 1; idx <= nextCap; idx++) {
        if (idx <= nextLen) { const slot = nextHeights[idx - 1]! + (idx < nextLen ? this.gap : 0); total += slot; nextBit[idx] = nextBit[idx]! + slot; }
        const parent = idx + (idx & -idx);
        if (parent <= nextCap) nextBit[parent] = nextBit[parent]! + nextBit[idx]!;
      }
      this.capacity = nextCap; this.heights = nextHeights; this.bit = nextBit; this.length = nextLen; this.total = total;
      let hb = 1; while (hb * 2 <= nextLen) hb <<= 1;
      this.highBit = hb;
      return;
    }
    if (prevLen > 0 && this.gap > 0) {
      this.total += this.gap;
      for (let i = prevLen; i <= this.capacity; i += i & -i) this.bit[i] = this.bit[i]! + this.gap;
    }
    for (let j = 0; j < add; j++) {
      const idx0 = prevLen + j, h = (this.heights[idx0] = sanitizeHeight(extraHeights[j]!)), slot = h + (idx0 < nextLen - 1 ? this.gap : 0);
      this.total += slot;
      for (let i = idx0 + 1; i <= this.capacity; i += i & -i) this.bit[i] = this.bit[i]! + slot;
    }
    this.length = nextLen;
    let hb = this.highBit || 1; while (hb * 2 <= nextLen) hb <<= 1;
    this.highBit = hb;
  }

  heightOf(index: number): number { return index < 0 || index >= this.length ? 0 : this.heights[index]!; }
  totalHeight(): number { return this.total; }

  offsetOf(index: number): number {
    if (index <= 0 || !this.length) return 0;
    if (index >= this.length) return this.total;
    let sum = 0;
    for (let i = index; i > 0; i -= i & -i) sum += this.bit[i]!;
    return sum;
  }

  setHeight(index: number, nextHeight: number): number {
    if (index < 0 || index >= this.length) return 0;
    const sanitized = sanitizeHeight(nextHeight), delta = sanitized - this.heights[index]!;
    if (!delta) return 0;
    this.heights[index] = sanitized; this.total += delta;
    for (let i = index + 1; i <= this.capacity; i += i & -i) this.bit[i] = this.bit[i]! + delta;
    return delta;
  }

  findFirstVisibleIndex(scrollOffset: number): number {
    if (!this.length || scrollOffset <= 0) return 0;
    let idx = 0, acc = 0;
    for (let step = this.highBit; step > 0; step >>= 1) {
      const next = idx + step;
      if (next <= this.length && acc + this.bit[next]! <= scrollOffset) { idx = next; acc += this.bit[next]!; }
    }
    if (idx >= this.length) return this.length - 1;
    return idx + 1 < this.length && acc + this.heights[idx]! <= scrollOffset ? idx + 1 : idx;
  }

  findLastVisibleIndex(viewportBottom: number): number {
    if (!this.length || viewportBottom <= 0) return 0;
    let idx = 0, acc = 0;
    for (let step = this.highBit; step > 0; step >>= 1) {
      const next = idx + step;
      if (next <= this.length && acc + this.bit[next]! < viewportBottom) { idx = next; acc += this.bit[next]!; }
    }
    return Math.min(idx, this.length - 1);
  }

  computeRange(scrollOffset: number, viewportHeight: number, overscan: number): DynamicVirtualRange {
    if (!this.length) return { start: 0, end: 0, paddingTop: 0, paddingBottom: 0 };
    const scroll = Math.max(0, scrollOffset), vp = Math.max(1, viewportHeight), pad = Math.max(0, overscan);
    const start = Math.max(0, this.findFirstVisibleIndex(scroll) - pad);
    const end = Math.min(this.length, Math.max(start + 1, this.findLastVisibleIndex(scroll + vp) + 1 + pad));
    return { start, end, paddingTop: this.offsetOf(start), paddingBottom: Math.max(0, this.total - (this.offsetOf(end - 1) + this.heights[end - 1]!)) };
  }
}

export function estimateSubtitleCueHeight(text: string, fontSize: number, contentWidth: number): number {
  const lines = Math.max(1, estimateWrappedLines(text, fontSize, Math.max(120, (contentWidth > 0 ? contentWidth : 440) - 78), { cjkFactor: 1, latinFactor: 0.58, minWidth: 120, splitNewlines: true }));
  return Math.max(24, Math.ceil(lines * fontSize * 1.625 + 12));
}
