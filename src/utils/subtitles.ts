import type { PodcastTranscriptCue } from "../mygo";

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
    const upper = this.upperBound(positionMs);
    const activeIndices: number[] = [];
    if (upper > 0) {
      this.collect(1, 0, this.leaves, upper, positionMs, activeIndices);
    }
    return { activeIndices, anchorIndex: upper - 1 };
  }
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
  if (existing.length === 0) {
    return [...incoming].sort((a, b) => a.startMs - b.startMs || a.endMs - b.endMs);
  }
  const out = [...existing];
  for (const cue of incoming) {
    let lo = 0;
    let hi = out.length;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      const cur = out[mid]!;
      if (cur.startMs < cue.startMs || (cur.startMs === cue.startMs && cur.endMs <= cue.endMs)) {
        lo = mid + 1;
      } else {
        hi = mid;
      }
    }
    const prev = lo > 0 ? out[lo - 1] : undefined;
    if (prev && prev.startMs === cue.startMs && prev.endMs === cue.endMs && prev.text === cue.text) {
      continue;
    }
    out.splice(lo, 0, cue);
  }
  return out;
}

const RUNTIME_CONFIG_ERROR_RE =
  /radio:(subtitleRuntime|subtitleIntegrity|subtitleFfmpeg|subtitleUv|subtitlePlatform|subtitleModel)\b/;

/** Reports whether an error indicates local ASR needs runtime/model setup in Settings. */
export function isSpeechSetupError(error: string): boolean {
  return RUNTIME_CONFIG_ERROR_RE.test(error);
}
