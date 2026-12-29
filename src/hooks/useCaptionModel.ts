import { useEffect, useMemo, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import type { PodcastSubtitleState, PodcastTranscriptCue, PodcastTranslationState } from "../mygo";
import { useSettings } from "../settings";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import {
  nextSortedCueBoundaryDelayMs,
  type HighlightClockReading,
} from "../utils/wordHighlight";
import {
  computeCueKey,
  getSubtitleIndex,
  normalizeTranslationMode,
  resolveCueTranslationDisplay,
  type SubtitleIndex,
  type TranslationDisplayMode,
} from "../utils/subtitles";

export const EMPTY_CAPTION_CUES: PodcastTranscriptCue[] = [];
const EMPTY_TRANSLATIONS: Record<string, string> = {};

export type CaptionModelStatus =
  | "idle"
  | "loading"
  | "noSubtitles"
  | "loadingModel"
  | "generating"
  | "waiting"
  | "ready"
  | "error";

export interface CaptionSnapshot {
  status: CaptionModelStatus;
  activeIndices: number[];
  anchorIndex: number;
  /** Non-null only when exactly one cue is strictly active (startMs <= posMs < endMs). */
  activeCue: PodcastTranscriptCue | null;
  /** True when the primary caption line displays the original transcript text (not translated-only). */
  showingOriginal: boolean;
  primaryText: string;
  primarySubText: string;
  secondaryPrevText: string;
  secondaryNextText: string;
  isActiveCue: boolean;
  progressPct?: number;
  isLoadingModel: boolean;
  isGenerating: boolean;
  jobActive: boolean;
}

export function deriveCaptionSnapshot(
  cues: PodcastTranscriptCue[],
  positionMs: number,
  opts: {
    episodeId: string;
    loading: boolean;
    error: string;
    job: PodcastSubtitleState | null;
    index?: SubtitleIndex;
    translationMode?: TranslationDisplayMode;
    translationEntries?: Record<string, string>;
  },
): CaptionSnapshot {
  const { episodeId, loading, error, job } = opts;
  const translationMode = opts.translationMode ?? "off";
  const translationEntries = opts.translationEntries ?? EMPTY_TRANSLATIONS;
  if (!episodeId) {
    return {
      status: "idle",
      activeIndices: [],
      anchorIndex: -1,
      activeCue: null,
      showingOriginal: true,
      primaryText: "",
      primarySubText: "",
      secondaryPrevText: "",
      secondaryNextText: "",
      isActiveCue: false,
      isLoadingModel: false,
      isGenerating: false,
      jobActive: false,
    };
  }

  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isLoadingModel = jobForThis?.status === "loading";
  const isGenerating = jobForThis?.status === "generating";
  const jobActive = isLoadingModel || isGenerating;
  const progressPct =
    jobForThis && jobForThis.totalWindows > 0
      ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100))
      : undefined;

  const idx = opts.index ?? getSubtitleIndex(cues);
  const { activeIndices, anchorIndex } = idx.query(positionMs);

  let primaryOrig = "";
  let primaryTrans = "";
  let primaryAnchor = anchorIndex;
  const isActiveCue = activeIndices.length > 0;
  if (isActiveCue) {
    primaryOrig = activeIndices.map((i) => cues[i]!.text).join(" · ");
    if (translationMode !== "off") {
      const trParts = activeIndices.map((i) => {
        const c = cues[i]!;
        return translationEntries[computeCueKey(c)]?.trim() || "";
      });
      if (trParts.some(Boolean)) {
        primaryTrans = activeIndices
          .map((i, k) => trParts[k] || cues[i]!.text)
          .join(" · ");
      }
    }
    primaryAnchor = activeIndices[activeIndices.length - 1]!;
  } else if (anchorIndex >= 0 && cues[anchorIndex]) {
    const c = cues[anchorIndex]!;
    primaryOrig = c.text;
    if (translationMode !== "off") {
      primaryTrans = translationEntries[computeCueKey(c)]?.trim() || "";
    }
  }

  const primaryDisplay = resolveCueTranslationDisplay(primaryOrig, primaryTrans, translationMode);
  const primaryText = primaryDisplay.main;
  const primarySubText = primaryDisplay.sub;

  const formatSecondary = (cue: PodcastTranscriptCue | undefined) => {
    if (!cue) return "";
    if (translationMode === "translated") {
      return translationEntries[computeCueKey(cue)]?.trim() || cue.text;
    }
    return cue.text;
  };

  const firstIdx = isActiveCue ? activeIndices[0]! : primaryAnchor;
  const secondaryPrevText = firstIdx > 0 ? formatSecondary(cues[firstIdx - 1]) : "";
  const secondaryNextText =
    primaryAnchor >= 0 && primaryAnchor + 1 < cues.length
      ? formatSecondary(cues[primaryAnchor + 1])
      : primaryAnchor < 0 && cues.length > 0
        ? formatSecondary(cues[0])
        : "";

  let status: CaptionModelStatus = "ready";
  if (cues.length === 0) {
    if (isLoadingModel) status = "loadingModel";
    else if (isGenerating) status = "generating";
    else if (loading) status = "loading";
    else if (error) status = "error";
    else status = "noSubtitles";
  } else if (!primaryText) {
    status = isLoadingModel ? "loadingModel" : isGenerating ? "generating" : "waiting";
  }

  return {
    status,
    activeIndices,
    anchorIndex,
    activeCue: activeIndices.length === 1 ? (cues[activeIndices[0]!] ?? null) : null,
    showingOriginal: translationMode !== "translated",
    primaryText,
    primarySubText,
    secondaryPrevText,
    secondaryNextText,
    isActiveCue,
    progressPct,
    isLoadingModel,
    isGenerating,
    jobActive,
  };
}

const defaultReadClock = (): HighlightClockReading => ({
  positionMs: Math.max(0, usePlaybackTime.getState().currentTime * 1000),
  advancing: false,
});

function sameCueSelection(a: number[], aAnchor: number, b: number[], bAnchor: number): boolean {
  if (aAnchor !== bAnchor || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

export function useCaptionModel(
  episodeId: string,
  opts: {
    autoLoad?: boolean;
    playing?: boolean;
    readClock?: () => HighlightClockReading;
    clockRevision?: number | string;
  } = {},
) {
  const {
    autoLoad = false,
    playing = false,
    readClock = defaultReadClock,
    clockRevision = 0,
  } = opts;
  const { translationModeRaw, translationDirection, wordHighlight } = useSettings(
    useShallow((s) => ({
      translationModeRaw: s.value.subtitleTranslationMode,
      translationDirection: s.value.subtitleTranslationDirection,
      wordHighlight: Boolean(s.value.subtitleWordHighlight),
    })),
  );
  const translationMode = normalizeTranslationMode(translationModeRaw);
  const playbackRate = usePlaybackTime((s) => s.playbackRate);
  const [boundaryTick, setBoundaryTick] = useState(0);

  const { cues, transcriptVersion, loading, error, job, translationEntries, translationJob } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CAPTION_CUES,
      transcriptVersion: s.transcriptEpisodeId === episodeId ? s.transcriptVersion : 0,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
      translationEntries: s.translationEpisodeId === episodeId ? s.translationEntries : EMPTY_TRANSLATIONS,
      translationJob: (s.translationJob?.episodeId === episodeId ? s.translationJob : null) as PodcastTranslationState | null,
    })),
  );

  useEffect(() => {
    if (!autoLoad || !episodeId) return;
    const state = usePodcast.getState();
    if (state.transcriptEpisodeId !== episodeId) {
      void state.loadTranscript(episodeId);
    }
  }, [autoLoad, episodeId]);

  const hasCues = cues.length > 0;
  useEffect(() => {
    if (!episodeId || translationMode === "off" || !hasCues) return;
    const posMs = Math.round(usePlaybackTime.getState().currentTime * 1000);
    void usePodcast.getState().syncTranslation(episodeId, posMs);
  }, [episodeId, translationMode, translationDirection, transcriptVersion, hasCues]);

  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  // Subscribe to derived active cue signature rather than raw 4-10Hz currentTime
  // so PodcastSubtitleBar only re-renders on actual cue transitions.
  const cueSig = usePlaybackTime((s) => {
    if (!episodeId || cues.length === 0) return "";
    const { activeIndices, anchorIndex } = index.query(s.currentTime * 1000);
    return `${activeIndices.join(",")}|${anchorIndex}`;
  });
  const snapshot = useMemo(() => {
    const posMs = readClock().positionMs;
    return deriveCaptionSnapshot(cues, posMs, {
      episodeId,
      loading,
      error,
      job,
      index,
      translationMode,
      translationEntries,
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cues, cueSig, clockRevision, boundaryTick, episodeId, loading, error, job, index, translationMode, translationEntries, readClock]);

  // When word-level highlighting is enabled, schedule a single timer at the exact
  // next cue boundary while advancing so new cues start immediately instead of
  // waiting up to ~250ms for the next timeupdate event. Also catches boundaries
  // crossed between render and effect execution.
  useEffect(() => {
    if (!wordHighlight || !playing || !episodeId || cues.length === 0) return;
    const nowReading = readClock();
    const nowLookup = index.query(nowReading.positionMs);
    if (!sameCueSelection(nowLookup.activeIndices, nowLookup.anchorIndex, snapshot.activeIndices, snapshot.anchorIndex)) {
      const id = window.setTimeout(() => setBoundaryTick((n) => n + 1), 0);
      return () => window.clearTimeout(id);
    }
    const delay = nextSortedCueBoundaryDelayMs(
      cues,
      snapshot.activeIndices,
      nowReading.positionMs,
      playbackRate,
      nowReading.advancing,
    );
    if (delay === null) return;
    const id = window.setTimeout(() => setBoundaryTick((n) => n + 1), delay);
    return () => window.clearTimeout(id);
  }, [
    wordHighlight,
    playing,
    episodeId,
    cues,
    index,
    snapshot.activeIndices,
    snapshot.anchorIndex,
    playbackRate,
    clockRevision,
    boundaryTick,
    cueSig,
    readClock,
  ]);

  return {
    cues,
    index,
    loading,
    error,
    job: job?.episodeId === episodeId ? job : null,
    translationMode,
    translationDirection,
    translationEntries,
    translationJob,
    wordHighlight,
    playing,
    playbackRate,
    ...snapshot,
  };
}
