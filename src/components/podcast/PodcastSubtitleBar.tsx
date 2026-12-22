import { useMemo } from "react";
import { useShallow } from "zustand/react/shallow";
import { useCaptionModel } from "../../hooks/useCaptionModel";
import { errorText } from "../../i18n";
import { messages as m } from "../../locales";
import { useSettings } from "../../settings";
import { useRadio } from "../../store";
import { usePlaybackTime } from "../../stores/playbackTime";
import { usePodcast } from "../../stores/podcast";
import { isSpeechSetupError, subtitleTextStyle } from "../../utils/subtitles";
import { CaptionLines } from "./CaptionLines";
import { formatTimeSec } from "./format";

function openSubtitleSettings() {
  useRadio.getState().openSettings(true);
  requestAnimationFrame(() => {
    document.getElementById("subtitle-settings")?.scrollIntoView?.({ behavior: "smooth", block: "start" });
  });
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
  const { mediaKind, episode, podcastEphemeral, openNowPlaying, openZen } = useRadio(
    useShallow((s) => ({
      mediaKind: s.mediaKind,
      episode: s.episode,
      podcastEphemeral: s.podcastEphemeral,
      openNowPlaying: s.openNowPlaying,
      openZen: s.openZen,
    })),
  );

  const episodeId = mediaKind === "podcast" && episode && !podcastEphemeral ? episode.id : "";
  const {
    cues,
    loading,
    error,
    job: jobForThis,
    primaryText,
    primarySubText,
    isActiveCue,
    isLoadingModel,
    isGenerating,
    jobActive,
    progressPct,
    translationMode,
    translationJob,
  } = useCaptionModel(episodeId, { autoLoad: Boolean(showBar && episodeId) });

  if (!showBar || !episodeId) return null;
  const pct = progressPct ?? null;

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
          <CaptionLines
            primaryText={primaryText}
            primarySubText={primarySubText}
            isActiveCue={isActiveCue}
            isGenerating={isGenerating}
            isLoadingModel={isLoadingModel}
            style={captionStyle}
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
        {cues.length > 0 && (
          <select
            aria-label={m.translationMode()}
            value={translationMode}
            onChange={(e) => {
              const next = e.target.value;
              void useSettings.getState().update({ subtitleTranslationMode: next });
              if (next === "off") {
                void usePodcast.getState().cancelTranslation(episodeId);
              }
            }}
            className="rounded-lg border border-neutral-300 bg-white px-1.5 py-1 text-xs text-neutral-700 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-200"
          >
            <option value="off">{m.translationModeOff()}</option>
            <option value="bilingual">{m.translationModeBilingual()}</option>
            <option value="translated">{m.translationModeTranslated()}</option>
          </select>
        )}
        {translationMode !== "off" && translationJob?.status === "model_missing" && (
          <button
            type="button"
            onClick={openSubtitleSettings}
            className="rounded-lg bg-amber-500/15 px-2 py-1 text-[11px] font-medium text-amber-700 hover:bg-amber-500/25 dark:text-amber-300"
          >
            {m.translationStatusMissingModel()}
          </button>
        )}
        <button
          type="button"
          onClick={() => {
            const cur = useSettings.getState().value.captionOverlayEnabled;
            void useSettings.getState().update({ captionOverlayEnabled: !cur });
          }}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.desktopCaptions()}
        </button>
        <button
          type="button"
          onClick={() => openZen(true)}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.zenMode()}
        </button>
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
