import type { CSSProperties } from "react";
import type { PodcastTranscriptCue } from "../mygo";

export const SUBTITLE_FONT_SIZE_MIN = 12;
export const SUBTITLE_FONT_SIZE_MAX = 24;
export const SUBTITLE_FONT_SIZE_DEFAULT = 14;

export type SubtitleFontFamily = "system" | "serif" | "mono";

export const SUBTITLE_FONT_STACKS: Record<SubtitleFontFamily, string> = {
  system: "inherit",
  serif: '"Georgia", "Songti SC", "STSong", "Noto Serif CJK SC", "Source Han Serif SC", "SimSun", serif',
  mono: 'ui-monospace, "SF Mono", "Cascadia Mono", "Consolas", "PingFang SC", "Noto Sans CJK SC", "Microsoft YaHei", monospace',
};

export function clampSubtitleFontSize(size: number | undefined): number {
  if (typeof size !== "number" || !Number.isFinite(size)) return SUBTITLE_FONT_SIZE_DEFAULT;
  return Math.min(SUBTITLE_FONT_SIZE_MAX, Math.max(SUBTITLE_FONT_SIZE_MIN, Math.round(size)));
}

export function normalizeSubtitleFontFamily(family: string | undefined): SubtitleFontFamily {
  if (family === "serif" || family === "mono") return family;
  return "system";
}

export function subtitleTextStyle(
  fontSize: number | undefined,
  fontFamily: string | undefined,
  _variant: "bar" | "list" = "bar",
): CSSProperties {
  const clamped = clampSubtitleFontSize(fontSize);
  const familyKey = normalizeSubtitleFontFamily(fontFamily);
  return {
    fontSize: `${clamped}px`,
    fontFamily: SUBTITLE_FONT_STACKS[familyKey],
  };
}

export function buildStableCueKeys(cues: PodcastTranscriptCue[]): string[] {
  const seen = new Map<string, number>();
  return cues.map((cue) => {
    const base = `${cue.startMs}:${cue.endMs}:${cue.text}`;
    const occ = seen.get(base) ?? 0;
    seen.set(base, occ + 1);
    return `${occ}:${base}`;
  });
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
    // Compute exact validity bounds [lo, hi) for this result:
    // - lo: max(startMs of anchor/active, endMs of any ended cue <= positionMs is bounded by positionMs itself when empty)
    // - hi: min(next cue's startMs, min endMs among activeIndices)
    let lo = anchorIndex >= 0 ? this.cues[anchorIndex]!.startMs : -Infinity;
    if (activeIndices.length === 0) {
      lo = positionMs;
    } else if (lo < positionMs) {
      // Safe lower bound: no cue can start or end inside [positionMs, hi), and
      // backward queries < lo miss and recompute accurately.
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

function compareCueTime(a: PodcastTranscriptCue, b: PodcastTranscriptCue): number {
  return a.startMs - b.startMs || a.endMs - b.endMs;
}

/**
 * Linear-time exact-duplicate suppressor for sorted cue streams.
 * Lazily allocates a Set only when two consecutive cues share (startMs, endMs)
 * with distinct text, keeping distinct-timestamp merges allocation-free and
 * same-timestamp bursts O(N) instead of O(N^2).
 */
class UniqueCueWriter {
  readonly out: PodcastTranscriptCue[] = [];
  private hasLast = false;
  private lastStartMs = 0;
  private lastEndMs = 0;
  private firstText = "";
  private seen: Set<string> | null = null;

  push(cue: PodcastTranscriptCue) {
    if (!this.hasLast || cue.startMs !== this.lastStartMs || cue.endMs !== this.lastEndMs) {
      this.hasLast = true;
      this.lastStartMs = cue.startMs;
      this.lastEndMs = cue.endMs;
      this.firstText = cue.text;
      this.seen = null;
      this.out.push(cue);
      return;
    }
    if (this.seen === null) {
      if (cue.text === this.firstText) return;
      this.seen = new Set([this.firstText, cue.text]);
      this.out.push(cue);
      return;
    }
    if (this.seen.has(cue.text)) return;
    this.seen.add(cue.text);
    this.out.push(cue);
  }
}

function dedupSortedCues(sorted: PodcastTranscriptCue[]): PodcastTranscriptCue[] {
  const w = new UniqueCueWriter();
  for (let i = 0; i < sorted.length; i++) {
    w.push(sorted[i]!);
  }
  return w.out;
}

/**
 * Merges incoming cues into an already-sorted cue array while keeping
 * (startMs, endMs) order and avoiding exact duplicates.
 */
export function mergeSortedCues(
  existing: PodcastTranscriptCue[],
  incoming: PodcastTranscriptCue[],
): PodcastTranscriptCue[] {
  if (incoming.length === 0) return existing;

  // Sort incoming only if it is not already in (startMs, endMs) order.
  let sortedIncoming = incoming;
  let inOrder = true;
  for (let i = 1; i < incoming.length; i++) {
    if (compareCueTime(incoming[i - 1]!, incoming[i]!) > 0) {
      inOrder = false;
      break;
    }
  }
  if (!inOrder) {
    sortedIncoming = [...incoming].sort(compareCueTime);
  }

  if (existing.length === 0) {
    return dedupSortedCues(sortedIncoming);
  }

  // Fast paths for strictly disjoint append/prepend batches (common during
  // progressive forward playback and reverse backfill): single native concat.
  const firstIn = sortedIncoming[0]!;
  const lastIn = sortedIncoming[sortedIncoming.length - 1]!;
  if (compareCueTime(existing[existing.length - 1]!, firstIn) < 0) {
    return existing.concat(dedupSortedCues(sortedIncoming));
  }
  if (compareCueTime(lastIn, existing[0]!) < 0) {
    return dedupSortedCues(sortedIncoming).concat(existing);
  }

  // General O(N+M) stable two-pointer merge with exact-duplicate suppression.
  const writer = new UniqueCueWriter();
  let i = 0;
  let j = 0;
  while (i < existing.length && j < sortedIncoming.length) {
    const a = existing[i]!;
    const b = sortedIncoming[j]!;
    if (compareCueTime(a, b) <= 0) {
      writer.push(a);
      i++;
    } else {
      writer.push(b);
      j++;
    }
  }
  while (i < existing.length) {
    writer.push(existing[i++]!);
  }
  while (j < sortedIncoming.length) {
    writer.push(sortedIncoming[j++]!);
  }
  return writer.out;
}

const RUNTIME_CONFIG_ERROR_RE =
  /radio:(subtitleRuntime|subtitleIntegrity|subtitleFfmpeg|subtitlePlatform|subtitleModel)\b/;

/** Reports whether an error indicates local ASR needs runtime/model setup in Settings. */
export function isSpeechSetupError(error: string): boolean {
  return RUNTIME_CONFIG_ERROR_RE.test(error);
}
