export interface OverlayFitInput {
  viewportWidth: number;
  viewportHeight: number;
  baseFontSize: number;
  primaryText: string;
  primarySubText: string;
  secondaryText: string;
}

export interface OverlayFitPlan {
  primaryFontPx: number;
  subFontPx: number;
  secondaryFontPx: number;
  primaryLines: 1 | 2;
  subLines: 1 | 2;
  showSecondary: boolean;
  lineHeight: number;
  gapPx: number;
  padY: number;
}

const MIN_PRIMARY_PX = 11;
const MIN_SUB_PX = 10;
const MIN_SECONDARY_PX = 10;

function estimateWrappedLines(
  text: string,
  fontPx: number,
  maxWidth: number,
  maxLines: number,
  bold: boolean,
): number {
  if (!text) return 0;
  let advance = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    // Conservative width factors so WebKitGTK / CJK fonts do not under-estimate wrapping.
    advance += fontPx * (code >= 0x2e80 ? 1.04 : bold ? 0.58 : 0.55);
  }
  const safeAdvance = advance * 1.08;
  return Math.min(maxLines, Math.max(1, Math.ceil(safeAdvance / Math.max(80, maxWidth))));
}

function estimatePlanHeight(
  input: OverlayFitInput,
  contentWidth: number,
  plan: OverlayFitPlan,
): number {
  let height = 0;
  let blocks = 0;
  if (plan.showSecondary && input.secondaryText) {
    height += plan.secondaryFontPx * plan.lineHeight;
    blocks++;
  }
  if (input.primaryText) {
    const lines = estimateWrappedLines(input.primaryText, plan.primaryFontPx, contentWidth, plan.primaryLines, true);
    height += lines * plan.primaryFontPx * plan.lineHeight;
    blocks++;
  }
  if (input.primarySubText) {
    const lines = estimateWrappedLines(input.primarySubText, plan.subFontPx, contentWidth, plan.subLines, false);
    height += lines * plan.subFontPx * plan.lineHeight;
    blocks++;
  }
  if (blocks > 1) {
    height += (blocks - 1) * plan.gapPx;
  }
  return height;
}

/**
 * Computes a fitted desktop caption overlay typography plan that strictly fits
 * within (viewportWidth, viewportHeight). Prioritizes keeping the current
 * original cue and its bilingual translation completely unclipped, dropping
 * optional prev/next preview lines first and scaling down font size / line clamp
 * as needed for compact windows or large font preferences.
 */
export function computeOverlayFitPlan(input: OverlayFitInput): OverlayFitPlan {
  const vw = Math.max(240, input.viewportWidth || 768);
  const vh = Math.max(40, input.viewportHeight || 112);
  const baseFont = Math.max(12, Math.min(64, input.baseFontSize || 28));
  const bilingual = Boolean(input.primarySubText);
  const hasSecondary = Boolean(input.secondaryText);

  const padY = vh <= 104 ? 6 : 8;
  const gapPx = vh <= 104 || bilingual ? 2 : 3;
  const lineHeight = bilingual || vh <= 104 ? 1.24 : 1.3;
  const availH = Math.max(24, vh - padY * 2);
  const contentW = Math.max(120, vw - 32); // px-4 (16px * 2)

  const makePlan = (
    scale: number,
    primaryLines: 1 | 2,
    subLines: 1 | 2,
    showSecondary: boolean,
  ): OverlayFitPlan => {
    const primaryFontPx = Math.max(MIN_PRIMARY_PX, Math.round(baseFont * scale));
    const subFontPx = Math.max(MIN_SUB_PX, Math.round(primaryFontPx * 0.82));
    const secondaryFontPx = Math.max(MIN_SECONDARY_PX, Math.round(primaryFontPx * 0.68));
    return {
      primaryFontPx,
      subFontPx,
      secondaryFontPx,
      primaryLines,
      subLines,
      showSecondary: showSecondary && hasSecondary,
      lineHeight,
      gapPx,
      padY,
    };
  };

  const tryScales = (
    maxScale: number,
    minScale: number,
    primaryLines: 1 | 2,
    subLines: 1 | 2,
    showSecondary: boolean,
  ): OverlayFitPlan | null => {
    for (let s = maxScale; s >= minScale - 0.001; s -= 0.04) {
      const clamped = Math.max(minScale, s);
      const plan = makePlan(clamped, primaryLines, subLines, showSecondary);
      if (estimatePlanHeight(input, contentW, plan) <= availH) {
        return plan;
      }
      if (clamped === minScale) break;
    }
    return null;
  };

  const minScale = Math.min(1, MIN_PRIMARY_PX / baseFont);

  // 1. Keep preview line when everything fits comfortably near configured size.
  if (hasSecondary) {
    const withPreview = tryScales(1.0, Math.max(minScale, bilingual ? 0.84 : 0.72), 2, 2, true);
    if (withPreview) return withPreview;
  }

  // 2. Drop preview line first; keep full 2-line primary + 2-line translation.
  const withoutPreview = tryScales(1.0, minScale, 2, 2, false);
  if (withoutPreview) return withoutPreview;

  // 3. Tighten translation clamp to 1 line, then both to 1 line.
  if (bilingual) {
    const subOneLine = tryScales(0.88, minScale, 2, 1, false);
    if (subOneLine) return subOneLine;
  }
  const bothOneLine = tryScales(0.88, minScale, 1, 1, false);
  if (bothOneLine) return bothOneLine;

  // 4. Extreme tiny-window fallback: scale down below 11px if needed so rows stay inside availH.
  const rows = bilingual ? 2 : 1;
  const maxPerRowPx = Math.max(9, Math.floor((availH - (rows > 1 ? gapPx : 0)) / (rows * lineHeight)));
  const primaryFontPx = Math.max(9, Math.min(MIN_PRIMARY_PX, maxPerRowPx));
  const subFontPx = Math.max(9, Math.min(MIN_SUB_PX, Math.floor(primaryFontPx * 0.9)));
  return {
    primaryFontPx,
    subFontPx,
    secondaryFontPx: MIN_SECONDARY_PX,
    primaryLines: 1,
    subLines: 1,
    showSecondary: false,
    lineHeight,
    gapPx,
    padY,
  };
}

/**
 * Steps down an already-computed plan by one increment when real DOM
 * measurement detects vertical overflow (e.g. taller system CJK glyph metrics).
 * Returns null if no further reduction is possible.
 */
export function shrinkOverlayFitPlan(plan: OverlayFitPlan, bilingual: boolean): OverlayFitPlan | null {
  if (plan.showSecondary) {
    return { ...plan, showSecondary: false };
  }
  if (plan.primaryFontPx > MIN_PRIMARY_PX) {
    const nextPrimary = Math.max(MIN_PRIMARY_PX, plan.primaryFontPx - Math.max(1, Math.ceil(plan.primaryFontPx * 0.1)));
    const nextSub = Math.max(MIN_SUB_PX, Math.round(nextPrimary * 0.82));
    return {
      ...plan,
      primaryFontPx: nextPrimary,
      subFontPx: nextSub,
      secondaryFontPx: Math.max(MIN_SECONDARY_PX, Math.round(nextPrimary * 0.68)),
    };
  }
  if (bilingual && plan.subLines > 1) {
    return { ...plan, subLines: 1 };
  }
  if (plan.primaryLines > 1) {
    return { ...plan, primaryLines: 1 };
  }
  if (plan.primaryFontPx > 9) {
    return {
      ...plan,
      primaryFontPx: plan.primaryFontPx - 1,
      subFontPx: Math.max(9, plan.subFontPx - 1),
    };
  }
  return null;
}
