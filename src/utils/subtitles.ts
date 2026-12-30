import type { CSSProperties } from "react";
import type { PodcastTranscriptCue } from "../mygo";
import { normalizeSubtitleFontFamily, SUBTITLE_FONT_STACKS } from "./subtitleCore";

export {
  composeCaptionAt, getSubtitleIndex, normalizeSubtitleFontFamily, normalizeTranslationMode, resolveCueTranslationDisplay,
  SUBTITLE_FONT_STACKS, SubtitleIndex, type ComposedCaptionCue, type CueLookupResult, type SubtitleFontFamily, type TranslationDisplayMode,
} from "./subtitleCore";

export const SUBTITLE_FONT_SIZE_MIN = 12;
export const SUBTITLE_FONT_SIZE_MAX = 24;
export const SUBTITLE_FONT_SIZE_DEFAULT = 14;

export const clampSubtitleFontSize = (size: number | undefined) =>
  typeof size === "number" && Number.isFinite(size) ? Math.min(SUBTITLE_FONT_SIZE_MAX, Math.max(SUBTITLE_FONT_SIZE_MIN, Math.round(size))) : SUBTITLE_FONT_SIZE_DEFAULT;

export const subtitleTextStyle = (fontSize: number | undefined, fontFamily: string | undefined, _variant: "bar" | "list" = "bar"): CSSProperties => ({
  fontSize: `${clampSubtitleFontSize(fontSize)}px`,
  fontFamily: SUBTITLE_FONT_STACKS[normalizeSubtitleFontFamily(fontFamily)],
});

export function buildStableCueKeys(cues: PodcastTranscriptCue[]): string[] {
  const seen = new Map<string, number>();
  return cues.map((cue) => {
    const base = `${cue.startMs}:${cue.endMs}:${cue.text}`, occ = seen.get(base) ?? 0;
    seen.set(base, occ + 1);
    return `${occ}:${base}`;
  });
}

const compareCueTime = (a: PodcastTranscriptCue, b: PodcastTranscriptCue) => a.startMs - b.startMs || a.endMs - b.endMs;

class UniqueCueWriter {
  readonly out: PodcastTranscriptCue[] = [];
  private hasLast = false; private lastStartMs = 0; private lastEndMs = 0; private firstText = ""; private seen: Set<string> | null = null;
  push(cue: PodcastTranscriptCue) {
    if (!this.hasLast || cue.startMs !== this.lastStartMs || cue.endMs !== this.lastEndMs) {
      this.hasLast = true; this.lastStartMs = cue.startMs; this.lastEndMs = cue.endMs; this.firstText = cue.text; this.seen = null;
      return void this.out.push(cue);
    }
    if (this.seen === null) {
      if (cue.text === this.firstText) return;
      this.seen = new Set([this.firstText, cue.text]);
      return void this.out.push(cue);
    }
    if (!this.seen.has(cue.text)) { this.seen.add(cue.text); this.out.push(cue); }
  }
}

const dedupSortedCues = (sorted: PodcastTranscriptCue[]) => { const w = new UniqueCueWriter(); for (let i = 0; i < sorted.length; i++) w.push(sorted[i]!); return w.out; };

export function mergeSortedCues(existing: PodcastTranscriptCue[], incoming: PodcastTranscriptCue[]): PodcastTranscriptCue[] {
  if (!incoming.length) return existing;
  let sorted = incoming, inOrder = true;
  for (let i = 1; i < incoming.length; i++) if (compareCueTime(incoming[i - 1]!, incoming[i]!) > 0) { inOrder = false; break; }
  if (!inOrder) sorted = [...incoming].sort(compareCueTime);
  if (!existing.length) return dedupSortedCues(sorted);
  if (compareCueTime(existing[existing.length - 1]!, sorted[0]!) < 0) return existing.concat(dedupSortedCues(sorted));
  if (compareCueTime(sorted[sorted.length - 1]!, existing[0]!) < 0) return dedupSortedCues(sorted).concat(existing);
  const w = new UniqueCueWriter();
  let i = 0, j = 0;
  while (i < existing.length && j < sorted.length) w.push(compareCueTime(existing[i]!, sorted[j]!) <= 0 ? existing[i++]! : sorted[j++]!);
  while (i < existing.length) w.push(existing[i++]!);
  while (j < sorted.length) w.push(sorted[j++]!);
  return w.out;
}

const RUNTIME_CONFIG_ERROR_RE = /radio:(subtitleRuntime|subtitleIntegrity|subtitleFfmpeg|subtitlePlatform|subtitleModel)\b/;
export const isSpeechSetupError = (error: string) => RUNTIME_CONFIG_ERROR_RE.test(error);
export const isLocalAudioId = (id: string | undefined | null) => typeof id === "string" && id.startsWith("local:");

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
  const bytes = UTF8_ENCODER.encode(input), bitLen = bytes.length * 8, paddedLen = ((bytes.length + 9 + 63) >> 6) << 6;
  const buf = new Uint8Array(paddedLen);
  buf.set(bytes); buf[bytes.length] = 0x80;
  const view = new DataView(buf.buffer);
  view.setUint32(paddedLen - 8, Math.floor(bitLen / 0x100000000), false);
  view.setUint32(paddedLen - 4, bitLen >>> 0, false);
  let h0 = 0x6a09e667, h1 = 0xbb67ae85, h2 = 0x3c6ef372, h3 = 0xa54ff53a, h4 = 0x510e527f, h5 = 0x9b05688c, h6 = 0x1f83d9ab, h7 = 0x5be0cd19;
  const w = new Uint32Array(64);
  for (let off = 0; off < paddedLen; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(off + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const x = w[i - 15]!, y = w[i - 2]!;
      w[i] = (w[i - 16]! + (((x >>> 7) | (x << 25)) ^ ((x >>> 18) | (x << 14)) ^ (x >>> 3)) + w[i - 7]! + (((y >>> 17) | (y << 15)) ^ ((y >>> 19) | (y << 13)) ^ (y >>> 10))) >>> 0;
    }
    let a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7;
    for (let i = 0; i < 64; i++) {
      const t1 = (h + (((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7))) + ((e & f) ^ (~e & g)) + SHA256_K[i]! + w[i]!) >>> 0;
      const t2 = ((((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10))) + ((a & b) ^ (a & c) ^ (b & c))) >>> 0;
      h = g; g = f; f = e; e = (d + t1) >>> 0; d = c; c = b; b = a; a = (t1 + t2) >>> 0;
    }
    h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0; h5 = (h5 + f) >>> 0; h6 = (h6 + g) >>> 0; h7 = (h7 + h) >>> 0;
  }
  return h0.toString(16).padStart(8, "0") + h1.toString(16).padStart(8, "0");
}

const cueKeyCache = new WeakMap<PodcastTranscriptCue, string>();
export function computeCueKey(cue: PodcastTranscriptCue): string {
  let cached = cueKeyCache.get(cue);
  if (cached !== undefined) return cached;
  cached = sha256First8Hex(`${cue.startMs}|${cue.endMs}|${cue.text.trim().replace(/\s+/g, " ")}`);
  cueKeyCache.set(cue, cached);
  return cached;
}
