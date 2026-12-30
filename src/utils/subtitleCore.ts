import type { PodcastTranscriptCue } from "../mygo";

export type SubtitleFontFamily = "system" | "serif" | "mono";
export const SUBTITLE_FONT_STACKS: Record<SubtitleFontFamily, string> = {
  system: "inherit",
  serif: '"Georgia", "Songti SC", "STSong", "Noto Serif CJK SC", "Source Han Serif SC", "SimSun", serif',
  mono: 'ui-monospace, "SF Mono", "Cascadia Mono", "Consolas", "PingFang SC", "Noto Sans CJK SC", "Microsoft YaHei", monospace',
};
export const normalizeSubtitleFontFamily = (f: string | undefined): SubtitleFontFamily => (f === "serif" || f === "mono" ? f : "system");

export interface CueLookupResult { activeIndices: number[]; anchorIndex: number; }

export class SubtitleIndex {
  private readonly cues: PodcastTranscriptCue[];
  private readonly maxEnd: Float64Array;
  private readonly leaves: number;
  private cacheValid = false; private cacheLo = 0; private cacheHi = 0;
  private cacheResult: CueLookupResult = { activeIndices: [], anchorIndex: -1 };

  constructor(cues: PodcastTranscriptCue[]) {
    this.cues = cues;
    const n = cues.length;
    if (!n) { this.leaves = 0; this.maxEnd = new Float64Array(0); return; }
    let leaves = 1;
    while (leaves < n) leaves <<= 1;
    this.leaves = leaves;
    const tree = new Float64Array(leaves * 2);
    for (let i = 0; i < n; i++) tree[leaves + i] = cues[i]!.endMs;
    for (let i = leaves - 1; i >= 1; i--) tree[i] = Math.max(tree[i * 2]!, tree[i * 2 + 1]!);
    this.maxEnd = tree;
  }

  private upperBound(positionMs: number): number {
    let lo = 0, hi = this.cues.length;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (this.cues[mid]!.startMs <= positionMs) lo = mid + 1; else hi = mid;
    }
    return lo;
  }

  private collect(node: number, from: number, to: number, upper: number, posMs: number, out: number[]) {
    if (from >= upper || this.maxEnd[node]! <= posMs) return;
    if (to - from === 1) return void out.push(from);
    const mid = from + ((to - from) >>> 1);
    this.collect(node * 2, from, mid, upper, posMs, out);
    this.collect(node * 2 + 1, mid, to, upper, posMs, out);
  }

  query(positionMs: number): CueLookupResult {
    if (!this.cues.length) return { activeIndices: [], anchorIndex: -1 };
    if (this.cacheValid && positionMs >= this.cacheLo && positionMs < this.cacheHi) return this.cacheResult;
    const upper = this.upperBound(positionMs), activeIndices: number[] = [];
    if (upper > 0) this.collect(1, 0, this.leaves, upper, positionMs, activeIndices);
    const anchorIndex = upper - 1;
    let lo = anchorIndex >= 0 ? this.cues[anchorIndex]!.startMs : -Infinity;
    if (!activeIndices.length || lo < positionMs) lo = positionMs;
    let hi = upper < this.cues.length ? this.cues[upper]!.startMs : Infinity;
    for (let i = 0; i < activeIndices.length; i++) { const endMs = this.cues[activeIndices[i]!]!.endMs; if (endMs < hi) hi = endMs; }
    const result: CueLookupResult = { activeIndices, anchorIndex };
    if (lo < hi) { this.cacheValid = true; this.cacheLo = lo; this.cacheHi = hi; this.cacheResult = result; }
    else this.cacheValid = false;
    return result;
  }
}

const subtitleIndexCache = new WeakMap<PodcastTranscriptCue[], SubtitleIndex>();
export function getSubtitleIndex(cues: PodcastTranscriptCue[]): SubtitleIndex {
  let idx = subtitleIndexCache.get(cues);
  if (!idx) subtitleIndexCache.set(cues, (idx = new SubtitleIndex(cues)));
  return idx;
}

export type TranslationDisplayMode = "off" | "bilingual" | "translated";
export const normalizeTranslationMode = (m: string | undefined): TranslationDisplayMode => (m === "bilingual" || m === "translated" ? m : "off");

export function resolveCueTranslationDisplay(original: string, translated: string | undefined, mode: TranslationDisplayMode): { main: string; sub: string } {
  const tr = translated?.trim() ?? "";
  if (mode === "off" || !tr) return { main: original, sub: "" };
  if (mode === "translated") return { main: tr, sub: "" };
  return tr === original.trim() ? { main: original, sub: "" } : { main: original, sub: tr };
}

export interface ComposedCaptionCue {
  activeIndices: number[];
  anchorIndex: number;
  activeCue: PodcastTranscriptCue | null;
  showingOriginal: boolean;
  primaryText: string;
  primarySubText: string;
  secondaryPrevText: string;
  secondaryNextText: string;
  isActive: boolean;
  prevIndex: number;
  nextIndex: number;
}

export function composeCaptionAt(
  cues: PodcastTranscriptCue[],
  index: SubtitleIndex,
  positionMs: number,
  translationMode: TranslationDisplayMode,
  getTranslation?: (cue: PodcastTranscriptCue, cueIndex: number) => string | undefined,
): ComposedCaptionCue {
  const { activeIndices, anchorIndex } = index.query(positionMs);
  const isActive = activeIndices.length > 0;
  const trAt = (i: number): string => {
    const cue = cues[i];
    if (!cue || !getTranslation) return "";
    return getTranslation(cue, i)?.trim() ?? "";
  };

  let primaryOrig = "";
  let primaryTrans = "";
  let firstIdx = anchorIndex;
  let lastIdx = anchorIndex;

  if (isActive) {
    primaryOrig = activeIndices.map((i) => cues[i]!.text).join(" · ");
    if (translationMode !== "off" && getTranslation) {
      const parts = activeIndices.map((i) => trAt(i));
      if (parts.some(Boolean)) {
        primaryTrans = activeIndices.map((i, k) => parts[k] || cues[i]!.text).join(" · ");
      }
    }
    firstIdx = activeIndices[0]!;
    lastIdx = activeIndices[activeIndices.length - 1]!;
  } else if (anchorIndex >= 0 && cues[anchorIndex]) {
    primaryOrig = cues[anchorIndex]!.text;
    if (translationMode !== "off" && getTranslation) {
      primaryTrans = trAt(anchorIndex);
    }
  }

  const { main: primaryText, sub: primarySubText } = resolveCueTranslationDisplay(primaryOrig, primaryTrans, translationMode);
  const secondaryTextAt = (i: number): string => {
    const cue = cues[i];
    if (!cue) return "";
    return translationMode === "translated" ? trAt(i) || cue.text : cue.text;
  };
  const prevIndex = firstIdx > 0 ? firstIdx - 1 : -1;
  const nextIndex = lastIdx >= 0 && lastIdx + 1 < cues.length ? lastIdx + 1 : lastIdx < 0 && cues.length > 0 ? 0 : -1;

  return {
    activeIndices,
    anchorIndex,
    activeCue: activeIndices.length === 1 ? (cues[activeIndices[0]!] ?? null) : null,
    showingOriginal: translationMode !== "translated",
    primaryText,
    primarySubText,
    secondaryPrevText: prevIndex >= 0 ? secondaryTextAt(prevIndex) : "",
    secondaryNextText: nextIndex >= 0 ? secondaryTextAt(nextIndex) : "",
    isActive,
    prevIndex,
    nextIndex,
  };
}

export interface WrapEstimateOpts {
  bold?: boolean; cjkFactor?: number; latinFactor?: number; safety?: number;
  firstLineIndent?: number; minWidth?: number; maxLines?: number; splitNewlines?: boolean;
}

export function estimateWrappedLines(text: string, fontPx: number, maxWidth: number, opts?: WrapEstimateOpts): number {
  if (!text) return 0;
  const cjk = opts?.cjkFactor ?? 1, latin = opts?.latinFactor ?? (opts?.bold ? 0.58 : 0.53), colW = Math.max(opts?.minWidth ?? 1, maxWidth);
  if (opts?.splitNewlines) {
    let lines = 1, lineW = opts.firstLineIndent ?? 0;
    for (let i = 0; i < text.length; i++) {
      const code = text.charCodeAt(i);
      if (code === 10) { lines++; lineW = 0; continue; }
      const w = fontPx * (code > 0x2e80 ? cjk : latin);
      if ((lineW += w) > colW) { lines++; lineW = w; }
    }
    return opts.maxLines ? Math.min(opts.maxLines, lines) : lines;
  }
  let advance = opts?.firstLineIndent ?? 0;
  for (let i = 0; i < text.length; i++) advance += fontPx * (text.charCodeAt(i) >= 0x2e80 ? cjk : latin);
  const lines = Math.max(1, Math.ceil((advance * (opts?.safety ?? 1)) / colW));
  return opts?.maxLines ? Math.min(opts.maxLines, lines) : lines;
}
