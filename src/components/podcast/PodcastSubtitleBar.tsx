import type { CSSProperties } from "react";
import { useEffect, useMemo } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../../i18n";
import { messages as m } from "../../locales";
import type { PodcastTranscriptCue } from "../../mygo";
import { useSettings } from "../../settings";
import { useRadio } from "../../store";
import { usePlaybackTime } from "../../stores/playbackTime";
import { usePodcast } from "../../stores/podcast";
import { isSpeechSetupError, SubtitleIndex, subtitleTextStyle } from "../../utils/subtitles";
import { formatTimeSec } from "./format";

const EMPTY_CUES: PodcastTranscriptCue[] = [];

function openSubtitleSettings() {
  useRadio.getState().openSettings(true);
  requestAnimationFrame(() => {
    document.getElementById("subtitle-settings")?.scrollIntoView?.({ behavior: "smooth", block: "start" });
  });
}

function ActiveCaptionLine({
  cues,
  isGenerating,
  isLoadingModel,
  captionStyle,
}: {
  cues: PodcastTranscriptCue[];
  isGenerating: boolean;
  isLoadingModel: boolean;
  captionStyle: CSSProperties;
}) {
  const currentTime = usePlaybackTime((s) => s.currentTime);
  const index = useMemo(() => new SubtitleIndex(cues), [cues]);
  const { activeIndices, anchorIndex } = index.query(currentTime * 1000);

  if (activeIndices.length > 0) {
    const text = activeIndices.map((i) => cues[i]!.text).join(" · ");
    return (
      <p
        style={captionStyle}
        className="line-clamp-2 text-center font-medium leading-snug text-neutral-900 dark:text-neutral-100"
        title={text}
      >
        {text}
      </p>
    );
  }
  if (anchorIndex >= 0 && cues[anchorIndex]) {
    const text = cues[anchorIndex]!.text;
    return (
      <p
        style={captionStyle}
        className="line-clamp-2 text-center leading-snug text-neutral-500 dark:text-neutral-400"
        title={text}
      >
        {text}
      </p>
    );
  }
  return (
    <p className="text-center text-xs text-neutral-500 dark:text-neutral-400">
      {isLoadingModel
        ? m.podcastSubtitleLoadingModel()
        : isGenerating
          ? m.podcastSubtitleWaitingSpeech()
          : m.podcastSubtitleWaitingSpeech()}
    </p>
  );
}

export function PodcastSubtitleBar() {
  const { showBar, fontSize, fontFamily } = useSettings(
    useShallow((s) => ({
      showBar: s.value.subtitleShowBar,
      fontSize: s.value.subtitleFontSize,
      fontFamily: s.value.subtitleFontFamily,
    })),
  );
  const captionStyle = useMemo(
    () => subtitleTextStyle(fontSize, fontFamily, "bar"),
    [fontSize, fontFamily],
  );
  const { mediaKind, episode, podcastEphemeral, openNowPlaying } = useRadio(
    useShallow((s) => ({
      mediaKind: s.mediaKind,
      episode: s.episode,
      podcastEphemeral: s.podcastEphemeral,
      openNowPlaying: s.openNowPlaying,
    })),
  );

  const episodeId = mediaKind === "podcast" && episode && !podcastEphemeral ? episode.id : "";
  const { cues, loading, error, job } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CUES,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
    })),
  );

  useEffect(() => {
    if (!showBar || !episodeId) return;
    const state = usePodcast.getState();
    if (state.transcriptEpisodeId !== episodeId) {
      void state.loadTranscript(episodeId);
    }
  }, [showBar, episodeId]);

  if (!showBar || !episodeId) return null;

  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isLoadingModel = jobForThis?.status === "loading";
  const isGenerating = jobForThis?.status === "generating";
  const jobActive = isLoadingModel || isGenerating;
  const pct =
    jobForThis && jobForThis.totalWindows > 0
      ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100))
      : null;

  const handleGenerate = () => {
    const posMs = Math.round(usePlaybackTime.getState().currentTime * 1000);
    void usePodcast.getState().startTranscription(episodeId, posMs);
  };

  const handleClose = () => {
    void useSettings.getState().update({ subtitleShowBar: false });
  };

  return (
    <section
      aria-label={m.podcastSubtitles()}
      data-testid="podcast-subtitle-bar"
      className="flex shrink-0 items-center gap-3 border-t border-neutral-200 bg-neutral-100/90 px-4 py-2 backdrop-blur dark:border-neutral-800 dark:bg-neutral-950/85"
    >
      {/* Left live generation status pill */}
      {jobActive && (
        <div className="flex shrink-0 items-center gap-2 rounded-full bg-[var(--accent)]/12 px-2.5 py-1 text-[11px] font-medium text-[var(--accent)]">
          <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-[var(--accent)]" aria-hidden="true" />
          <span className="tabular-nums">
            {isLoadingModel
              ? m.podcastSubtitleLoadingModel()
              : `${m.podcastSubtitleGenerating()} · ${formatTimeSec((jobForThis?.positionMs ?? 0) / 1000)}${pct !== null ? ` · ${pct}%` : ""}`}
          </span>
          <button
            type="button"
            onClick={() => void usePodcast.getState().cancelTranscription(episodeId)}
            className="rounded px-1 text-[10px] underline hover:opacity-80"
          >
            {m.cancel()}
          </button>
        </div>
      )}

      {/* Center: live caption or empty-state quick actions */}
      <div className="min-w-0 flex-1">
        {cues.length > 0 || jobActive ? (
          <ActiveCaptionLine
            cues={cues}
            isGenerating={isGenerating}
            isLoadingModel={isLoadingModel}
            captionStyle={captionStyle}
          />
        ) : loading ? (
          <p className="text-center text-xs text-neutral-500">{m.loading()}</p>
        ) : (
          <div className="flex flex-wrap items-center justify-center gap-2 text-xs">
            <span className="text-neutral-500 dark:text-neutral-400">
              {error ? errorText(error) : m.podcastSubtitleMissing()}
            </span>
            {error && isSpeechSetupError(error) ? (
              <button
                type="button"
                onClick={openSubtitleSettings}
                className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white hover:opacity-90"
              >
                {m.podcastSubtitleConfigure()}
              </button>
            ) : (
              <button
                type="button"
                onClick={handleGenerate}
                className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white hover:opacity-90"
              >
                {m.podcastGenerateSubtitles()}
              </button>
            )}
            <button
              type="button"
              disabled={jobActive}
              onClick={() => void usePodcast.getState().importTranscriptDialog(episodeId)}
              className="rounded-lg border border-neutral-300 px-2 py-1 text-xs text-neutral-700 hover:bg-neutral-200/70 disabled:opacity-40 dark:border-neutral-700 dark:text-neutral-200 dark:hover:bg-neutral-800"
            >
              {m.podcastImportSubtitles()}
            </button>
          </div>
        )}
      </div>

      {/* Right quick controls */}
      <div className="flex shrink-0 items-center gap-1">
        <button
          type="button"
          onClick={() => openNowPlaying(true, "subtitles")}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.podcastOpenFullSubtitles()}
        </button>
        <button
          type="button"
          onClick={handleClose}
          aria-label={m.podcastCloseSubtitleBar()}
          title={m.podcastCloseSubtitleBar()}
          className="rounded-lg p-1 text-neutral-400 hover:bg-neutral-200/70 hover:text-neutral-700 dark:hover:bg-neutral-800 dark:hover:text-neutral-200"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" className="h-3.5 w-3.5" aria-hidden="true">
            <path d="M6 6l12 12M18 6L6 18" strokeLinecap="round" />
          </svg>
        </button>
      </div>
    </section>
  );
}
