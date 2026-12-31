import { useCallback, useMemo, useReducer, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { deriveCaptionSnapshot, useCaptionModel } from "../../hooks/useCaptionModel";
import { useCueBoundaryScheduler } from "../../hooks/useCueBoundaryTick";
import { readVodClock, useVodClockRevision } from "../../hooks/useWordHighlight";
import { errorText } from "../../i18n";
import { messages as m } from "../../locales";
import type { PodcastTranscriptCue } from "../../mygo";
import { useSettings } from "../../settings";
import { useRadio } from "../../store";
import { isLiveAsrActive, readLiveClock, useLiveSubtitles } from "../../stores/liveSubtitles";
import { usePlaybackTime } from "../../stores/playbackTime";
import { usePodcast } from "../../stores/podcast";
import { getSubtitleIndex, isSpeechSetupError, normalizeTranslationMode, subtitleTextStyle, type TranslationDisplayMode } from "../../utils/subtitles";
import { canHighlightCueWords } from "../../utils/wordHighlight";
import { CloseIcon, CLS, openSettingsSection, TranslationControls } from "../shared";
import { CaptionLines } from "./CaptionLines";
import { TimedCaptionText } from "./TimedCaptionText";
import { formatTimeSec } from "./format";

function VodBarTimedCaption({ cue, enabled, playing, rate, clockRevision, containerEl, layoutKey }: {
  cue: PodcastTranscriptCue; enabled: boolean; playing: boolean; rate: number; clockRevision: number; containerEl: HTMLParagraphElement | null; layoutKey: string;
}) {
  const readClock = useCallback(() => readVodClock(playing), [playing]);
  return <TimedCaptionText cue={cue} enabled={enabled} rate={rate} readClock={readClock} clockRevision={clockRevision} variant="bar" containerEl={containerEl} layoutKey={layoutKey} />;
}

function SubtitleBarShell({ ariaLabel, testId, left, center, showTranslation, translationMode, episodeId, extraRight, openZen }: {
  ariaLabel: string; testId: string; left?: React.ReactNode; center: React.ReactNode; showTranslation: boolean;
  translationMode: TranslationDisplayMode; episodeId?: string; extraRight?: React.ReactNode; openZen: (open: boolean) => void;
}) {
  return (
    <section aria-label={ariaLabel} data-testid={testId} className="flex shrink-0 items-center gap-3 border-t border-neutral-200 bg-neutral-100/90 px-4 py-2 backdrop-blur dark:border-neutral-800 dark:bg-neutral-950/85">
      {left}
      <div className="min-w-0 flex-1">{center}</div>
      <div className="flex shrink-0 items-center gap-1">
        {showTranslation && <TranslationControls mode={translationMode} episodeId={episodeId} variant="compact" />}
        <button type="button" onClick={() => void useSettings.getState().update({ captionOverlayEnabled: !useSettings.getState().value.captionOverlayEnabled })} className={CLS.btnGhost}>{m.desktopCaptions()}</button>
        <button type="button" onClick={() => openZen(true)} className={CLS.btnGhost}>{m.zenMode()}</button>
        {extraRight}
        <button type="button" onClick={() => void useSettings.getState().update({ subtitleShowBar: false })} aria-label={m.podcastCloseSubtitleBar()} title={m.podcastCloseSubtitleBar()} className="rounded-lg p-1 text-neutral-400 hover:bg-neutral-200/70 hover:text-neutral-700 dark:hover:bg-neutral-800 dark:hover:text-neutral-200">
          <CloseIcon className="h-3.5 w-3.5" />
        </button>
      </div>
    </section>
  );
}

function LiveRadioSubtitleBar() {
  const { showBar, fontSize, fontFamily, translationModeRaw, wordHighlight } = useSettings(
    useShallow((s) => ({ showBar: s.value.subtitleShowBar, fontSize: s.value.subtitleFontSize, fontFamily: s.value.subtitleFontFamily, translationModeRaw: s.value.subtitleTranslationMode, wordHighlight: Boolean(s.value.subtitleWordHighlight) })),
  );
  const { openZen, exitLiveSubtitles } = useRadio(useShallow((s) => ({ openZen: s.openZen, exitLiveSubtitles: s.exitLiveSubtitles })));
  const { state, timelineEpoch, cues, translations, overflowNoticeAt, jumpToLive, dismissOverflowNotice } = useLiveSubtitles(
    useShallow((s) => ({ state: s.state, timelineEpoch: s.timelineEpoch, cues: s.cues, translations: s.translations, overflowNoticeAt: s.overflowNoticeAt, jumpToLive: s.jumpToLive, dismissOverflowNotice: s.dismissOverflowNotice })),
  );
  const [liveCaptionEl, setLiveCaptionEl] = useState<HTMLParagraphElement | null>(null);
  const [liveBoundaryTick, bumpLiveBoundary] = useReducer((n: number) => n + 1, 0);

  const captionStyle = useMemo(() => subtitleTextStyle(fontSize, fontFamily, "bar"), [fontSize, fontFamily]);
  const translationMode = normalizeTranslationMode(translationModeRaw);
  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const livePosMs = wordHighlight && showBar && state.active ? readLiveClock().positionMs : state.positionMs;
  const snap = useMemo(() => deriveCaptionSnapshot(cues, livePosMs, {
    episodeId: state.active ? `live:${state.sessionId}` : "", loading: state.state === "connecting" || state.state === "buffering",
    error: state.asrError || "", job: null, index, translationMode, translationEntries: translations,
  }), [cues, livePosMs, state.active, state.sessionId, state.state, state.asrError, index, translationMode, translations]);

  useCueBoundaryScheduler({
    enabled: Boolean(showBar && state.active && wordHighlight && state.state === "playing"),
    cues, index, activeIndices: snap.activeIndices, anchorIndex: snap.anchorIndex, rate: 1,
    readClock: readLiveClock, onBoundary: bumpLiveBoundary, revision: `${timelineEpoch}:${state.revision}:${liveBoundaryTick}`,
  });

  if (!showBar || !state.active) return null;
  const targetSec = Math.max(1, Math.round(state.targetDelayMs / 1000)), bufSec = Math.min(targetSec, Math.round(state.bufferedMs / 1000));
  const lagSec = Math.round(state.lagMs / 1000), isBuffering = state.state === "connecting" || state.state === "buffering";
  const isBehind = !isBuffering && lagSec > targetSec + 3, asrLoading = state.asrStatus === "loading";

  return (
    <SubtitleBarShell
      ariaLabel={m.liveSubtitleGroup()} testId="live-subtitle-bar" showTranslation translationMode={translationMode} openZen={openZen}
      left={
        <div className="flex shrink-0 items-center gap-2">
          <div className={`flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[11px] font-medium tabular-nums ${isBehind ? "bg-amber-500/15 text-amber-700 dark:text-amber-300" : "bg-[var(--accent)]/12 text-[var(--accent)]"}`}>
            <span className={`h-1.5 w-1.5 rounded-full ${isBehind ? "bg-amber-500" : "animate-pulse bg-[var(--accent)]"}`} aria-hidden="true" />
            <span>{isBuffering ? m.liveSubtitleBuffering(String(bufSec), String(targetSec)) : isBehind ? m.liveSubtitleBehindBadge(String(lagSec)) : m.liveSubtitleDelayBadge(String(targetSec))}</span>
          </div>
          {isBehind && <button type="button" onClick={() => void jumpToLive()} className="rounded-lg bg-[var(--accent)] px-2 py-1 text-[11px] font-medium text-white hover:opacity-90">{m.liveSubtitleJumpToLive()}</button>}
          {overflowNoticeAt > 0 && <button type="button" onClick={dismissOverflowNotice} className="rounded-lg bg-amber-500/15 px-2 py-1 text-[11px] text-amber-700 hover:bg-amber-500/25 dark:text-amber-300">{m.liveSubtitleOverflowNotice()}</button>}
        </div>
      }
      center={
        state.asrStatus === "failed" ? (
          <div className="flex flex-wrap items-center justify-center gap-2 text-xs">
            <span className="text-amber-700 dark:text-amber-300">{errorText(state.asrError || "radio:subtitleModel")}</span>
            <button type="button" onClick={() => openSettingsSection("subtitle-settings")} className={CLS.btnPrimary}>{m.podcastSubtitleConfigure()}</button>
          </div>
        ) : cues.length > 0 ? (
          <CaptionLines
            primaryText={snap.primaryText} primaryRef={setLiveCaptionEl}
            primaryNode={canHighlightCueWords({ enabled: wordHighlight, reducedMotion: false, activeCount: snap.activeIndices.length, showingOriginal: snap.showingOriginal, cue: snap.activeCue }) && snap.activeCue
              ? <TimedCaptionText cue={snap.activeCue} enabled={wordHighlight} rate={1} readClock={readLiveClock} clockRevision={`${timelineEpoch}:${state.revision}`} variant="bar" containerEl={liveCaptionEl} layoutKey={`${fontSize}:${fontFamily}`} />
              : undefined}
            primarySubText={snap.primarySubText} isActiveCue={snap.isActiveCue}
            isGenerating={state.asrStatus === "decoding" || state.asrStatus === "listening"} isLoadingModel={asrLoading} style={captionStyle}
          />
        ) : (
          <p className="text-center text-xs text-neutral-500 dark:text-neutral-400">
            {asrLoading ? m.podcastSubtitleLoadingModel() : isBuffering ? m.liveSubtitleBuffering(String(bufSec), String(targetSec)) : m.liveSubtitleListening()}
          </p>
        )
      }
      extraRight={<button type="button" onClick={() => void exitLiveSubtitles()} className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-500 hover:bg-neutral-200/70 hover:text-neutral-800 dark:text-neutral-400 dark:hover:bg-neutral-800 dark:hover:text-neutral-200">{m.liveSubtitleExitDelay()}</button>}
    />
  );
}

export function PodcastSubtitleBar() {
  const showBar = useSettings((s) => s.value.subtitleShowBar);
  const { mediaKind, episodeId } = useRadio(useShallow((s) => ({ mediaKind: s.mediaKind, episodeId: s.mediaKind === "podcast" && s.episode && !s.podcastEphemeral ? s.episode.id : "" })));
  const liveActive = useLiveSubtitles((s) => isLiveAsrActive(s.state));
  if (!showBar) return null;
  if (mediaKind === "radio" && liveActive) return <LiveRadioSubtitleBar />;
  return episodeId ? <VodPodcastSubtitleBar episodeId={episodeId} /> : null;
}

function VodPodcastSubtitleBar({ episodeId }: { episodeId: string }) {
  const { fontSize, fontFamily } = useSettings(useShallow((s) => ({ fontSize: s.value.subtitleFontSize, fontFamily: s.value.subtitleFontFamily })));
  const captionStyle = useMemo(() => subtitleTextStyle(fontSize, fontFamily, "bar"), [fontSize, fontFamily]);
  const { playState, openNowPlaying, openZen } = useRadio(useShallow((s) => ({ playState: s.playState, openNowPlaying: s.openNowPlaying, openZen: s.openZen })));
  const [primaryCaptionEl, setPrimaryCaptionEl] = useState<HTMLParagraphElement | null>(null);
  const vodPlaying = playState === "playing", vodClockRev = useVodClockRevision(true, vodPlaying);
  const readBarVodClock = useCallback(() => readVodClock(vodPlaying), [vodPlaying]);
  const model = useCaptionModel(episodeId, { autoLoad: true, playing: vodPlaying, readClock: readBarVodClock, clockRevision: vodClockRev });
  const pct = model.progressPct ?? null;

  return (
    <SubtitleBarShell
      ariaLabel={m.podcastSubtitles()} testId="podcast-subtitle-bar" showTranslation={model.cues.length > 0} translationMode={model.translationMode} episodeId={episodeId} openZen={openZen}
      left={model.jobActive ? (
        <div className="flex shrink-0 items-center gap-2 rounded-full bg-[var(--accent)]/12 px-2.5 py-1 text-[11px] font-medium text-[var(--accent)]">
          <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-[var(--accent)]" aria-hidden="true" />
          <span className="tabular-nums">{model.isLoadingModel ? m.podcastSubtitleLoadingModel() : `${m.podcastSubtitleGenerating()} · ${formatTimeSec((model.job?.positionMs ?? 0) / 1000)}${pct !== null ? ` · ${pct}%` : ""}`}</span>
          <button type="button" onClick={() => void usePodcast.getState().cancelTranscription(episodeId)} className="rounded px-1 text-[10px] underline hover:opacity-80">{m.cancel()}</button>
        </div>
      ) : undefined}
      center={
        model.cues.length > 0 || model.jobActive ? (
          <CaptionLines
            primaryText={model.primaryText} primaryRef={setPrimaryCaptionEl}
            primaryNode={canHighlightCueWords({ enabled: model.wordHighlight, reducedMotion: false, activeCount: model.activeIndices.length, showingOriginal: model.showingOriginal, cue: model.activeCue }) && model.activeCue
              ? <VodBarTimedCaption cue={model.activeCue} enabled={model.wordHighlight} playing={model.playing} rate={model.playbackRate} clockRevision={vodClockRev} containerEl={primaryCaptionEl} layoutKey={`${fontSize}:${fontFamily}`} />
              : undefined}
            primarySubText={model.primarySubText} isActiveCue={model.isActiveCue} isGenerating={model.isGenerating} isLoadingModel={model.isLoadingModel} style={captionStyle}
          />
        ) : model.loading ? (
          <p className="text-center text-xs text-neutral-500">{m.loading()}</p>
        ) : (
          <div className="flex flex-wrap items-center justify-center gap-2 text-xs">
            <span className="text-neutral-500 dark:text-neutral-400">{model.error ? errorText(model.error) : m.podcastSubtitleMissing()}</span>
            {model.error && isSpeechSetupError(model.error)
              ? <button type="button" onClick={() => openSettingsSection("subtitle-settings")} className={CLS.btnPrimary}>{m.podcastSubtitleConfigure()}</button>
              : <button type="button" onClick={() => void usePodcast.getState().startTranscription(episodeId, Math.round(usePlaybackTime.getState().currentTime * 1000))} className={CLS.btnPrimary}>{m.podcastGenerateSubtitles()}</button>}
            <button type="button" disabled={model.jobActive} onClick={() => void usePodcast.getState().importTranscriptDialog(episodeId)} className="rounded-lg border border-neutral-300 px-2 py-1 text-xs text-neutral-700 hover:bg-neutral-200/70 disabled:opacity-40 dark:border-neutral-700 dark:text-neutral-200 dark:hover:bg-neutral-800">{m.podcastImportSubtitles()}</button>
          </div>
        )
      }
      extraRight={
        <>
          {model.translationMode !== "off" && model.translationJob?.status === "model_missing" && (
            <button type="button" onClick={() => openSettingsSection("subtitle-settings")} className="rounded-lg bg-amber-500/15 px-2 py-1 text-[11px] font-medium text-amber-700 hover:bg-amber-500/25 dark:text-amber-300">{m.translationStatusMissingModel()}</button>
          )}
          <button type="button" onClick={() => openNowPlaying(true, "subtitles")} className={CLS.btnGhost}>{m.podcastOpenFullSubtitles()}</button>
        </>
      }
    />
  );
}
