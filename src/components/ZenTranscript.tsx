import { memo, useCallback, useMemo } from "react";
import { useVirtualizedTranscript } from "../hooks/useVirtualizedTranscript";
import { readVodClock } from "../hooks/useWordHighlight";
import { messages as m } from "../locales";
import type { PodcastTranscriptCue } from "../mygo";
import { estimateWrappedLines } from "../utils/subtitleCore";
import { buildStableCueKeys, computeCueKey, resolveCueTranslationDisplay, type TranslationDisplayMode } from "../utils/subtitles";
import { canHighlightCueWords, type HighlightClockReading } from "../utils/wordHighlight";
import { TimedCaptionText } from "./podcast/TimedCaptionText";
import { formatTimeSec } from "./podcast/format";

function ZenVodTimedText({ cue, playing, rate, clockRevision }: { cue: PodcastTranscriptCue; playing: boolean; rate: number; clockRevision: number | string }) {
  const readClock = useCallback(() => readVodClock(playing), [playing]);
  return <TimedCaptionText cue={cue} enabled rate={rate} readClock={readClock} clockRevision={clockRevision} variant="zen" />;
}

const ZenCueRow = memo(function ZenCueRow({
  cue, mainText, subText, isCurrent, isWordTimed, playing, playbackRate, readClock, clockRevision, showTimestamps, fontSizePx, onSelect, rowRef,
}: {
  cue: PodcastTranscriptCue; mainText: string; subText: string; isCurrent: boolean; isWordTimed: boolean; playing: boolean;
  playbackRate: number; readClock?: () => HighlightClockReading; clockRevision?: number | string; showTimestamps: boolean;
  fontSizePx: number; onSelect: (startMs: number) => void; rowRef: React.RefCallback<HTMLButtonElement>;
}) {
  return (
    <button
      ref={rowRef} type="button" aria-current={isCurrent ? "true" : undefined} aria-live={isCurrent ? "polite" : undefined}
      onClick={() => onSelect(cue.startMs)} style={{ fontSize: `${fontSizePx}px` }}
      className={`block w-full rounded-2xl px-4 py-2 text-left leading-snug transition-colors duration-200 motion-reduce:transition-none ${isCurrent ? "bg-white/10 font-semibold text-white" : "text-white/45 hover:bg-white/5 hover:text-white/80"}`}
    >
      {showTimestamps && <span className="mr-3 inline-block align-middle font-mono text-xs tabular-nums text-white/45">{formatTimeSec(cue.startMs / 1000)}</span>}
      <span className="align-middle">
        {isWordTimed ? (
          readClock
            ? <TimedCaptionText cue={cue} enabled rate={playbackRate} readClock={readClock} clockRevision={clockRevision ?? 0} variant="zen" />
            : <ZenVodTimedText cue={cue} playing={playing} rate={playbackRate} clockRevision={clockRevision ?? 0} />
        ) : mainText}
      </span>
      {subText && (
        <span data-testid="zen-cue-translation" style={{ fontSize: `${Math.max(13, Math.round(fontSizePx * 0.78))}px` }} className={`mt-1 block font-normal leading-snug ${isCurrent ? "text-white/85" : "text-white/45"}`}>{subText}</span>
      )}
    </button>
  );
});

const getZenPaddingY = () => window.innerHeight * 0.24;

interface ZenTranscriptProps {
  cues: PodcastTranscriptCue[]; activeIndices: number[]; anchorIndex: number; showTimestamps: boolean; basePx: number;
  fontStack: string; seekPodcast: (seconds: number) => void; translationMode?: TranslationDisplayMode;
  translationEntries?: Record<string, string>; wordHighlight?: boolean; playing?: boolean; playbackRate?: number;
  readClock?: () => HighlightClockReading; clockRevision?: number | string;
}

export const ZenTranscript = memo(function ZenTranscript({
  cues, activeIndices, anchorIndex, showTimestamps, basePx, fontStack, seekPodcast,
  translationMode = "off", translationEntries, wordHighlight = false, playing = false, playbackRate = 1, readClock, clockRevision,
}: ZenTranscriptProps) {
  const focus = activeIndices[0] ?? anchorIndex;
  const active = useMemo(() => new Set(activeIndices.length ? activeIndices : focus >= 0 ? [focus] : []), [activeIndices, focus]);
  const inactivePx = Math.max(15, Math.round(basePx * 0.68));
  const keys = useMemo(() => buildStableCueKeys(cues), [cues]);
  const items = useMemo(() => cues.map((cue, idx) => ({ cue, idx, key: keys[idx]! })), [cues, keys]);

  const estimateRow = useCallback((cue: PodcastTranscriptCue, bold: boolean, width: number, entries: Record<string, string> | undefined) => {
    const px = bold ? basePx : inactivePx;
    const display = resolveCueTranslationDisplay(cue.text, translationMode !== "off" ? entries?.[computeCueKey(cue)] : undefined, translationMode);
    const indent = showTimestamps ? formatTimeSec(cue.startMs / 1000).length * 7.2 + 12 : 0;
    const maxW = Math.max(1, width - 32);
    let total = 16 + Math.max(1, estimateWrappedLines(display.main, px, maxW, { bold, firstLineIndent: indent })) * px * 1.375;
    if (display.sub) { const subPx = Math.max(13, Math.round(px * 0.78)); total += 4 + Math.max(1, estimateWrappedLines(display.sub, subPx, maxW)) * subPx * 1.375; }
    return total;
  }, [basePx, inactivePx, showTimestamps, translationMode]);

  const { listRef, innerRef, rowRef, range, padding, isFollowing, resumeFollow, listProps } = useVirtualizedTranscript({
    items, activeSet: active, focusIndex: focus, gap: 16, getPaddingY: getZenPaddingY, fallbackWidth: 768, fallbackHeight: 480,
    measureInnerWidth: true, layoutKey: `${basePx}|${inactivePx}|${fontStack}|${showTimestamps}`, highlightChangesHeight: true,
    estimateRow, translationMode, translationEntries, roundTarget: true, keyboardMode: "window",
  });

  const select = useCallback((startMs: number) => { seekPodcast(startMs / 1000); resumeFollow(); }, [seekPodcast, resumeFollow]);
  const style = useMemo(() => ({ fontFamily: fontStack, overflowAnchor: "none" }) as const, [fontStack]);

  return (
    <>
      <div ref={listRef} tabIndex={0} {...listProps} className="relative z-10 min-h-0 flex-1 overflow-y-auto px-6 sm:px-14" style={style}>
        <div ref={innerRef} className="mx-auto max-w-3xl space-y-4" style={{ paddingTop: padding + range.paddingTop, paddingBottom: padding + range.paddingBottom }}>
          {items.slice(range.start, range.end).map(({ cue, idx, key }) => {
            const current = active.has(idx);
            const isWordTimed = activeIndices.length === 1 && activeIndices[0] === idx && canHighlightCueWords({ enabled: wordHighlight, reducedMotion: false, activeCount: activeIndices.length, showingOriginal: translationMode !== "translated", cue });
            const display = resolveCueTranslationDisplay(cue.text, translationMode !== "off" ? translationEntries?.[computeCueKey(cue)] : undefined, translationMode);
            return (
              <ZenCueRow
                key={key} cue={cue} mainText={display.main} subText={display.sub} isCurrent={current} isWordTimed={isWordTimed}
                playing={isWordTimed ? playing : false} playbackRate={isWordTimed ? playbackRate : 1}
                readClock={isWordTimed ? readClock : undefined} clockRevision={isWordTimed ? clockRevision : undefined}
                showTimestamps={showTimestamps} fontSizePx={current ? basePx : inactivePx} onSelect={select} rowRef={rowRef}
              />
            );
          })}
        </div>
      </div>
      {!isFollowing && (
        <div className="pointer-events-none relative z-20 flex justify-center pb-2">
          <button type="button" onClick={() => { listRef.current?.focus({ preventScroll: true }); resumeFollow(); }} className="pointer-events-auto rounded-full bg-[var(--accent)] px-4 py-1.5 text-xs font-medium text-white shadow-lg">{m.zenBackToCurrent()}</button>
        </div>
      )}
    </>
  );
});
