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

export type TranslationDisplayMode = "off" | "bilingual" | "translated";

export function normalizeTranslationMode(mode: string | undefined): TranslationDisplayMode {
  if (mode === "bilingual" || mode === "translated") return mode;
  return "off";
}

export function isLocalAudioId(id: string | undefined | null): boolean {
  return typeof id === "string" && id.startsWith("local:");
}

// Synchronous pure-JS SHA-256 (first 8 bytes hex) matching Go translate.CueKey
// so cue translation lookups stay O(1) and byte-exact without async SubtleCrypto.
const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

const UTF8_ENCODER = new TextEncoder();

function sha256First8Hex(input: string): string {
  const bytes = UTF8_ENCODER.encode(input);
  const bitLen = bytes.length * 8;
  const paddedLen = ((bytes.length + 9 + 63) >> 6) << 6;
  const buf = new Uint8Array(paddedLen);
  buf.set(bytes);
  buf[bytes.length] = 0x80;
  const view = new DataView(buf.buffer);
  view.setUint32(paddedLen - 8, Math.floor(bitLen / 0x100000000), false);
  view.setUint32(paddedLen - 4, bitLen >>> 0, false);

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;
  const w = new Uint32Array(64);

  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(offset + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const s0 = ((w[i - 15]! >>> 7) | (w[i - 15]! << 25)) ^ ((w[i - 15]! >>> 18) | (w[i - 15]! << 14)) ^ (w[i - 15]! >>> 3);
      const s1 = ((w[i - 2]! >>> 17) | (w[i - 2]! << 15)) ^ ((w[i - 2]! >>> 19) | (w[i - 2]! << 13)) ^ (w[i - 2]! >>> 10);
      w[i] = (w[i - 16]! + s0 + w[i - 7]! + s1) >>> 0;
    }
    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;
    let f = h5;
    let g = h6;
    let h = h7;
    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
      const ch = (e & f) ^ (~e & g);
      const temp1 = (h + S1 + ch + SHA256_K[i]! + w[i]!) >>> 0;
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const temp2 = (S0 + maj) >>> 0;
      h = g;
      g = f;
      f = e;
      e = (d + temp1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) >>> 0;
    }
    h0 = (h0 + a) >>> 0;
    h1 = (h1 + b) >>> 0;
    h2 = (h2 + c) >>> 0;
    h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0;
    h5 = (h5 + f) >>> 0;
    h6 = (h6 + g) >>> 0;
    h7 = (h7 + h) >>> 0;
  }
  return h0.toString(16).padStart(8, "0") + h1.toString(16).padStart(8, "0");
}

const cueKeyCache = new WeakMap<PodcastTranscriptCue, string>();

/** Computes the exact same 16-hex cue key as Go translate.CueKey. */
export function computeCueKey(cue: PodcastTranscriptCue): string {
  let cached = cueKeyCache.get(cue);
  if (cached !== undefined) return cached;
  const norm = cue.text.trim().replace(/\s+/g, " ");
  cached = sha256First8Hex(`${cue.startMs}|${cue.endMs}|${norm}`);
  cueKeyCache.set(cue, cached);
  return cached;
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
