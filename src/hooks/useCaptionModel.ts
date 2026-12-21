import { useEffect, useMemo } from "react";
import { useShallow } from "zustand/react/shallow";
import type { PodcastSubtitleState, PodcastTranscriptCue } from "../mygo";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { getSubtitleIndex, type SubtitleIndex } from "../utils/subtitles";

export const EMPTY_CAPTION_CUES: PodcastTranscriptCue[] = [];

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
  primaryText: string;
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
  },
): CaptionSnapshot {
  const { episodeId, loading, error, job } = opts;
  if (!episodeId) {
    return {
      status: "idle",
      activeIndices: [],
      anchorIndex: -1,
      primaryText: "",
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

  let primaryText = "";
  let primaryAnchor = anchorIndex;
  const isActiveCue = activeIndices.length > 0;
  if (isActiveCue) {
    primaryText = activeIndices.map((i) => cues[i]!.text).join(" · ");
    primaryAnchor = activeIndices[activeIndices.length - 1]!;
  } else if (anchorIndex >= 0 && cues[anchorIndex]) {
    primaryText = cues[anchorIndex]!.text;
  }

  const firstIdx = isActiveCue ? activeIndices[0]! : primaryAnchor;
  const secondaryPrevText = firstIdx > 0 && cues[firstIdx - 1] ? cues[firstIdx - 1]!.text : "";
  const secondaryNextText =
    primaryAnchor >= 0 && primaryAnchor + 1 < cues.length && cues[primaryAnchor + 1]
      ? cues[primaryAnchor + 1]!.text
      : primaryAnchor < 0 && cues.length > 0
        ? cues[0]!.text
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
    primaryText,
    secondaryPrevText,
    secondaryNextText,
    isActiveCue,
    progressPct,
    isLoadingModel,
    isGenerating,
    jobActive,
  };
}

export function useCaptionModel(episodeId: string, opts: { autoLoad?: boolean } = {}) {
  const { autoLoad = false } = opts;
  const { cues, loading, error, job } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CAPTION_CUES,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
    })),
  );

  useEffect(() => {
    if (!autoLoad || !episodeId) return;
    const state = usePodcast.getState();
    if (state.transcriptEpisodeId !== episodeId) {
      void state.loadTranscript(episodeId);
    }
  }, [autoLoad, episodeId]);

  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  // Subscribe to derived active cue signature rather than raw 4-10Hz currentTime
  // so PodcastSubtitleBar only re-renders on actual cue transitions.
  const cueSig = usePlaybackTime((s) => {
    if (!episodeId || cues.length === 0) return "";
    const { activeIndices, anchorIndex } = index.query(s.currentTime * 1000);
    return `${activeIndices.join(",")}|${anchorIndex}`;
  });
  const snapshot = useMemo(() => {
    const posMs = usePlaybackTime.getState().currentTime * 1000;
    return deriveCaptionSnapshot(cues, posMs, { episodeId, loading, error, job, index });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cues, cueSig, episodeId, loading, error, job, index]);

  return {
    cues,
    index,
    loading,
    error,
    job: job?.episodeId === episodeId ? job : null,
    ...snapshot,
  };
}
