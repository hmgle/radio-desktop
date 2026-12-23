import type { CSSProperties } from "react";
import { messages as m } from "../../locales";

export type CaptionLineMode = "current" | "currentNext" | "prevCurrent";

export interface CaptionLinesProps {
  primaryText: string;
  primarySubText?: string;
  secondaryPrevText?: string;
  secondaryNextText?: string;
  isActiveCue: boolean;
  isLoadingModel?: boolean;
  isGenerating?: boolean;
  lineMode?: CaptionLineMode;
  style?: CSSProperties;
  secondaryStyle?: CSSProperties;
  primaryClassName?: string;
  secondaryClassName?: string;
  emptyClassName?: string;
  live?: boolean;
}

export function CaptionLines({
  primaryText,
  primarySubText = "",
  secondaryPrevText = "",
  secondaryNextText = "",
  isActiveCue,
  isLoadingModel = false,
  isGenerating = false,
  lineMode = "current",
  style,
  secondaryStyle,
  primaryClassName,
  secondaryClassName,
  emptyClassName,
  live = false,
}: CaptionLinesProps) {
  if (!primaryText) {
    return (
      <p className={emptyClassName ?? "text-center text-xs text-neutral-500 dark:text-neutral-400"}>
        {isLoadingModel
          ? m.podcastSubtitleLoadingModel()
          : isGenerating
            ? m.podcastSubtitleWaitingSpeech()
            : m.podcastSubtitleWaitingSpeech()}
      </p>
    );
  }

  const resolvedPrimaryClass =
    primaryClassName ??
    (isActiveCue
      ? "line-clamp-2 text-center font-medium leading-snug text-neutral-900 dark:text-neutral-100"
      : "line-clamp-2 text-center leading-snug text-neutral-500 dark:text-neutral-400");
  const resolvedSecondaryClass =
    secondaryClassName ?? "line-clamp-1 text-center text-xs leading-snug text-neutral-400 dark:text-neutral-500";

  return (
    <div className="flex flex-col items-center gap-0.5" aria-live={live ? "polite" : undefined}>
      {lineMode === "prevCurrent" && secondaryPrevText && (
        <p style={secondaryStyle} className={resolvedSecondaryClass} title={secondaryPrevText}>
          {secondaryPrevText}
        </p>
      )}
      <p style={style} className={resolvedPrimaryClass} title={primaryText}>
        {primaryText}
      </p>
      {primarySubText && (
        <p
          style={secondaryStyle ?? (style ? { ...style, fontSize: `max(12px, calc(${style.fontSize ?? "14px"} - 1px))` } : undefined)}
          className="line-clamp-2 text-center leading-snug text-neutral-600 dark:text-neutral-300"
          title={primarySubText}
        >
          {primarySubText}
        </p>
      )}
      {lineMode === "currentNext" && secondaryNextText && (
        <p style={secondaryStyle} className={resolvedSecondaryClass} title={secondaryNextText}>
          {secondaryNextText}
        </p>
      )}
    </div>
  );
}
