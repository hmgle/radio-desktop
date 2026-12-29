import { estimateWrappedLines } from "../utils/subtitleCore";

export interface OverlayFitInput { viewportWidth: number; viewportHeight: number; baseFontSize: number; primaryText: string; primarySubText: string; secondaryText: string; }
export interface OverlayFitPlan { primaryFontPx: number; subFontPx: number; secondaryFontPx: number; primaryLines: 1 | 2; subLines: 1 | 2; showSecondary: boolean; lineHeight: number; gapPx: number; padY: number; }

const MIN_PRIMARY_PX = 11, MIN_SUB_PX = 10, MIN_SECONDARY_PX = 10;

const overlayWrappedLines = (text: string, fontPx: number, maxWidth: number, maxLines: number, bold: boolean) =>
  estimateWrappedLines(text, fontPx, maxWidth, { bold, cjkFactor: 1.04, latinFactor: bold ? 0.58 : 0.55, safety: 1.08, minWidth: 80, maxLines });

function estimatePlanHeight(input: OverlayFitInput, contentWidth: number, plan: OverlayFitPlan): number {
  let height = 0, blocks = 0;
  if (plan.showSecondary && input.secondaryText) { height += plan.secondaryFontPx * plan.lineHeight; blocks++; }
  if (input.primaryText) { height += overlayWrappedLines(input.primaryText, plan.primaryFontPx, contentWidth, plan.primaryLines, true) * plan.primaryFontPx * plan.lineHeight; blocks++; }
  if (input.primarySubText) { height += overlayWrappedLines(input.primarySubText, plan.subFontPx, contentWidth, plan.subLines, false) * plan.subFontPx * plan.lineHeight; blocks++; }
  return height + (blocks > 1 ? (blocks - 1) * plan.gapPx : 0);
}

export function computeOverlayFitPlan(input: OverlayFitInput): OverlayFitPlan {
  const vw = Math.max(240, input.viewportWidth || 768), vh = Math.max(40, input.viewportHeight || 112);
  const baseFont = Math.max(12, Math.min(64, input.baseFontSize || 28));
  const bilingual = Boolean(input.primarySubText), hasSecondary = Boolean(input.secondaryText);
  const padY = vh <= 104 ? 6 : 8, gapPx = vh <= 104 || bilingual ? 2 : 3, lineHeight = bilingual || vh <= 104 ? 1.24 : 1.3;
  const availH = Math.max(24, vh - padY * 2), contentW = Math.max(120, vw - 32);

  const makePlan = (scale: number, primaryLines: 1 | 2, subLines: 1 | 2, showSecondary: boolean): OverlayFitPlan => {
    const primaryFontPx = Math.max(MIN_PRIMARY_PX, Math.round(baseFont * scale));
    return {
      primaryFontPx, subFontPx: Math.max(MIN_SUB_PX, Math.round(primaryFontPx * 0.82)),
      secondaryFontPx: Math.max(MIN_SECONDARY_PX, Math.round(primaryFontPx * 0.68)),
      primaryLines, subLines, showSecondary: showSecondary && hasSecondary, lineHeight, gapPx, padY,
    };
  };

  const tryScales = (maxS: number, minS: number, pL: 1 | 2, sL: 1 | 2, showSec: boolean): OverlayFitPlan | null => {
    for (let s = maxS; s >= minS - 0.001; s -= 0.04) {
      const clamped = Math.max(minS, s), plan = makePlan(clamped, pL, sL, showSec);
      if (estimatePlanHeight(input, contentW, plan) <= availH) return plan;
      if (clamped === minS) break;
    }
    return null;
  };

  const minScale = Math.min(1, MIN_PRIMARY_PX / baseFont);
  if (hasSecondary) { const p = tryScales(1.0, Math.max(minScale, bilingual ? 0.84 : 0.72), 2, 2, true); if (p) return p; }
  const withoutPreview = tryScales(1.0, minScale, 2, 2, false);
  if (withoutPreview) return withoutPreview;
  if (bilingual) { const p = tryScales(0.88, minScale, 2, 1, false); if (p) return p; }
  const bothOneLine = tryScales(0.88, minScale, 1, 1, false);
  if (bothOneLine) return bothOneLine;

  const rows = bilingual ? 2 : 1;
  const primaryFontPx = Math.max(9, Math.min(MIN_PRIMARY_PX, Math.max(9, Math.floor((availH - (rows > 1 ? gapPx : 0)) / (rows * lineHeight)))));
  return { primaryFontPx, subFontPx: Math.max(9, Math.min(MIN_SUB_PX, Math.floor(primaryFontPx * 0.9))), secondaryFontPx: MIN_SECONDARY_PX, primaryLines: 1, subLines: 1, showSecondary: false, lineHeight, gapPx, padY };
}

export function shrinkOverlayFitPlan(plan: OverlayFitPlan, bilingual: boolean): OverlayFitPlan | null {
  if (plan.showSecondary) return { ...plan, showSecondary: false };
  if (plan.primaryFontPx > MIN_PRIMARY_PX) {
    const nextPrimary = Math.max(MIN_PRIMARY_PX, plan.primaryFontPx - Math.max(1, Math.ceil(plan.primaryFontPx * 0.1)));
    return { ...plan, primaryFontPx: nextPrimary, subFontPx: Math.max(MIN_SUB_PX, Math.round(nextPrimary * 0.82)), secondaryFontPx: Math.max(MIN_SECONDARY_PX, Math.round(nextPrimary * 0.68)) };
  }
  if (bilingual && plan.subLines > 1) return { ...plan, subLines: 1 };
  if (plan.primaryLines > 1) return { ...plan, primaryLines: 1 };
  if (plan.primaryFontPx > 9) return { ...plan, primaryFontPx: plan.primaryFontPx - 1, subFontPx: Math.max(9, plan.subFontPx - 1) };
  return null;
}
