import type { PodcastTranscriptCue } from "../mygo";

export type SubtitleFontFamily = "system" | "serif" | "mono";

export const SUBTITLE_FONT_STACKS: Record<SubtitleFontFamily, string> = {
  system: "inherit",
  serif: '"Georgia", "Songti SC", "STSong", "Noto Serif CJK SC", "Source Han Serif SC", "SimSun", serif',
  mono: 'ui-monospace, "SF Mono", "Cascadia Mono", "Consolas", "PingFang SC", "Noto Sans CJK SC", "Microsoft YaHei", monospace',
};

export function normalizeSubtitleFontFamily(family: string | undefined): SubtitleFontFamily {
  if (family === "serif" || family === "mono") return family;
  return "system";
}

export interface CueLookupResult {
  /** All cue indices currently active (startMs <= posMs < endMs), sorted ascending. */
  activeIndices: number[];
  /** Most recent cue index whose startMs <= posMs, or -1 if before the first cue. */
  anchorIndex: number;
}

/**
 * Interval index over cues sorted by (startMs, endMs).
 * Uses a max-end segment tree (mirroring radio-cli's IntervalIndex) so lookups
 * stay O(log N + k) on every playback tick even with long overlapping cues.
 */
export class SubtitleIndex {
  private readonly cues: PodcastTranscriptCue[];
  private readonly maxEnd: Float64Array;
  private readonly leaves: number;
  // O(1) interval cache for consecutive monotonic playback ticks within the same cue window.
  private cacheValid = false;
  private cacheLo = 0;
  private cacheHi = 0;
  private cacheResult: CueLookupResult = { activeIndices: [], anchorIndex: -1 };

  constructor(cues: PodcastTranscriptCue[]) {
    this.cues = cues;
    const n = cues.length;
    if (n === 0) {
      this.leaves = 0;
      this.maxEnd = new Float64Array(0);
      return;
    }
    let leaves = 1;
    while (leaves < n) leaves <<= 1;
    this.leaves = leaves;
    const tree = new Float64Array(leaves * 2);
    for (let i = 0; i < n; i++) {
      tree[leaves + i] = cues[i]!.endMs;
    }
    for (let i = leaves - 1; i >= 1; i--) {
      const l = tree[i * 2]!;
      const r = tree[i * 2 + 1]!;
      tree[i] = l > r ? l : r;
    }
    this.maxEnd = tree;
  }

  /** Upper bound: count of cues with startMs <= positionMs. */
  private upperBound(positionMs: number): number {
    let lo = 0;
    let hi = this.cues.length;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (this.cues[mid]!.startMs <= positionMs) lo = mid + 1;
      else hi = mid;
    }
    return lo;
  }

  private collect(
    node: number,
    from: number,
    to: number,
    upper: number,
    positionMs: number,
    out: number[],
  ) {
    if (from >= upper || this.maxEnd[node]! <= positionMs) return;
    if (to - from === 1) {
      out.push(from);
      return;
    }
    const mid = from + ((to - from) >>> 1);
    this.collect(node * 2, from, mid, upper, positionMs, out);
    this.collect(node * 2 + 1, mid, to, upper, positionMs, out);
  }

  query(positionMs: number): CueLookupResult {
    if (this.cues.length === 0) {
      return { activeIndices: [], anchorIndex: -1 };
    }
    if (this.cacheValid && positionMs >= this.cacheLo && positionMs < this.cacheHi) {
      return this.cacheResult;
    }
    const upper = this.upperBound(positionMs);
    const activeIndices: number[] = [];
    if (upper > 0) {
      this.collect(1, 0, this.leaves, upper, positionMs, activeIndices);
    }
    const anchorIndex = upper - 1;
    let lo = anchorIndex >= 0 ? this.cues[anchorIndex]!.startMs : -Infinity;
    if (activeIndices.length === 0) {
      lo = positionMs;
    } else if (lo < positionMs) {
      lo = positionMs;
    }
    let hi = upper < this.cues.length ? this.cues[upper]!.startMs : Infinity;
    for (let i = 0; i < activeIndices.length; i++) {
      const endMs = this.cues[activeIndices[i]!]!.endMs;
      if (endMs < hi) hi = endMs;
    }
    const result: CueLookupResult = { activeIndices, anchorIndex };
    if (lo < hi) {
      this.cacheValid = true;
      this.cacheLo = lo;
      this.cacheHi = hi;
      this.cacheResult = result;
    } else {
      this.cacheValid = false;
    }
    return result;
  }
}

const subtitleIndexCache = new WeakMap<PodcastTranscriptCue[], SubtitleIndex>();

/** Returns a shared cached SubtitleIndex for the given immutable cue array. */
export function getSubtitleIndex(cues: PodcastTranscriptCue[]): SubtitleIndex {
  let idx = subtitleIndexCache.get(cues);
  if (!idx) {
    idx = new SubtitleIndex(cues);
    subtitleIndexCache.set(cues, idx);
  }
  return idx;
}

export type TranslationDisplayMode = "off" | "bilingual" | "translated";

export function normalizeTranslationMode(mode: string | undefined): TranslationDisplayMode {
  if (mode === "bilingual" || mode === "translated") return mode;
  return "off";
}

/** Resolves primary and optional secondary bilingual text, always falling back to original when untranslated. */
export function resolveCueTranslationDisplay(
  original: string,
  translated: string | undefined,
  mode: TranslationDisplayMode,
): { main: string; sub: string } {
  const tr = translated?.trim() ?? "";
  if (mode === "off" || !tr) {
    return { main: original, sub: "" };
  }
  if (mode === "translated") {
    return { main: tr, sub: "" };
  }
  if (tr === original.trim()) {
    return { main: original, sub: "" };
  }
  return { main: original, sub: tr };
}
