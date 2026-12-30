import { useEffect, useMemo, useReducer } from "react";
import { useShallow } from "zustand/react/shallow";
import type { PodcastSubtitleState, PodcastTranscriptCue, PodcastTranslationState } from "../mygo";
import { useSettings } from "../settings";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import type { HighlightClockReading } from "../utils/wordHighlight";
import { composeCaptionAt, computeCueKey, getSubtitleIndex, normalizeTranslationMode, type SubtitleIndex, type TranslationDisplayMode } from "../utils/subtitles";
import { useCueBoundaryScheduler } from "./useCueBoundaryTick";

export const EMPTY_CAPTION_CUES: PodcastTranscriptCue[] = [];
const EMPTY_TRANSLATIONS: Record<string, string> = {};

export type CaptionModelStatus = "idle" | "loading" | "noSubtitles" | "loadingModel" | "generating" | "waiting" | "ready" | "error";

export interface CaptionSnapshot {
  status: CaptionModelStatus; activeIndices: number[]; anchorIndex: number;
  activeCue: PodcastTranscriptCue | null; showingOriginal: boolean;
  primaryText: string; primarySubText: string; secondaryPrevText: string; secondaryNextText: string;
  isActiveCue: boolean; progressPct?: number; isLoadingModel: boolean; isGenerating: boolean; jobActive: boolean;
}

const IDLE_SNAPSHOT: CaptionSnapshot = {
  status: "idle", activeIndices: [], anchorIndex: -1, activeCue: null, showingOriginal: true,
  primaryText: "", primarySubText: "", secondaryPrevText: "", secondaryNextText: "",
  isActiveCue: false, isLoadingModel: false, isGenerating: false, jobActive: false,
};

export function deriveCaptionSnapshot(
  cues: PodcastTranscriptCue[],
  positionMs: number,
  opts: { episodeId: string; loading: boolean; error: string; job: PodcastSubtitleState | null; index?: SubtitleIndex; translationMode?: TranslationDisplayMode; translationEntries?: Record<string, string> },
): CaptionSnapshot {
  const { episodeId, loading, error, job } = opts;
  if (!episodeId) return IDLE_SNAPSHOT;
  const translationMode = opts.translationMode ?? "off";
  const translationEntries = opts.translationEntries ?? EMPTY_TRANSLATIONS;
  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isLoadingModel = jobForThis?.status === "loading", isGenerating = jobForThis?.status === "generating", jobActive = isLoadingModel || isGenerating;
  const progressPct = jobForThis && jobForThis.totalWindows > 0 ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100)) : undefined;

  const composed = composeCaptionAt(
    cues,
    opts.index ?? getSubtitleIndex(cues),
    positionMs,
    translationMode,
    translationMode !== "off" ? (cue) => translationEntries[computeCueKey(cue)] : undefined,
  );

  let status: CaptionModelStatus = "ready";
  if (cues.length === 0) status = isLoadingModel ? "loadingModel" : isGenerating ? "generating" : loading ? "loading" : error ? "error" : "noSubtitles";
  else if (!composed.primaryText) status = isLoadingModel ? "loadingModel" : isGenerating ? "generating" : "waiting";

  return {
    status, activeIndices: composed.activeIndices, anchorIndex: composed.anchorIndex, activeCue: composed.activeCue,
    showingOriginal: composed.showingOriginal, primaryText: composed.primaryText, primarySubText: composed.primarySubText,
    secondaryPrevText: composed.secondaryPrevText, secondaryNextText: composed.secondaryNextText,
    isActiveCue: composed.isActive, progressPct, isLoadingModel, isGenerating, jobActive,
  };
}

const defaultReadClock = (): HighlightClockReading => ({ positionMs: Math.max(0, usePlaybackTime.getState().currentTime * 1000), advancing: false });

export function useCaptionModel(
  episodeId: string,
  opts: { autoLoad?: boolean; playing?: boolean; readClock?: () => HighlightClockReading; clockRevision?: number | string } = {},
) {
  const { autoLoad = false, playing = false, readClock = defaultReadClock, clockRevision = 0 } = opts;
  const { translationModeRaw, translationDirection, wordHighlight } = useSettings(
    useShallow((s) => ({ translationModeRaw: s.value.subtitleTranslationMode, translationDirection: s.value.subtitleTranslationDirection, wordHighlight: Boolean(s.value.subtitleWordHighlight) })),
  );
  const translationMode = normalizeTranslationMode(translationModeRaw);
  const playbackRate = usePlaybackTime((s) => s.playbackRate);
  const [boundaryTick, bumpBoundary] = useReducer((n: number) => n + 1, 0);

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
    if (autoLoad && episodeId && usePodcast.getState().transcriptEpisodeId !== episodeId) void usePodcast.getState().loadTranscript(episodeId);
  }, [autoLoad, episodeId]);

  const hasCues = cues.length > 0;
  useEffect(() => {
    if (episodeId && translationMode !== "off" && hasCues) void usePodcast.getState().syncTranslation(episodeId, Math.round(usePlaybackTime.getState().currentTime * 1000));
  }, [episodeId, translationMode, translationDirection, transcriptVersion, hasCues]);

  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const cueSig = usePlaybackTime((s) => {
    if (!episodeId || cues.length === 0) return "";
    const { activeIndices, anchorIndex } = index.query(s.currentTime * 1000);
    return `${activeIndices.join(",")}|${anchorIndex}`;
  });
  const snapshot = useMemo(
    () => deriveCaptionSnapshot(cues, readClock().positionMs, { episodeId, loading, error, job, index, translationMode, translationEntries }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [cues, cueSig, clockRevision, boundaryTick, episodeId, loading, error, job, index, translationMode, translationEntries, readClock],
  );

  useCueBoundaryScheduler({
    enabled: Boolean(wordHighlight && playing && episodeId),
    cues, index, activeIndices: snapshot.activeIndices, anchorIndex: snapshot.anchorIndex,
    rate: playbackRate, readClock, onBoundary: bumpBoundary, revision: `${clockRevision}|${boundaryTick}|${cueSig}`,
  });

  return { cues, index, loading, error, job: job?.episodeId === episodeId ? job : null, translationMode, translationDirection, translationEntries, translationJob, wordHighlight, playing, playbackRate, ...snapshot };
}
