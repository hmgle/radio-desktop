import { useCallback, useEffect, useMemo, useReducer, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { EMPTY_CAPTION_CUES } from "../hooks/useCaptionModel";
import { useCueBoundaryScheduler } from "../hooks/useCueBoundaryTick";
import { readVodClock, useVodClockRevision } from "../hooks/useWordHighlight";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { isLiveAsrActive, readLiveClock, useLiveSubtitles } from "../stores/liveSubtitles";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { getSubtitleIndex, normalizeSubtitleFontFamily, normalizeTranslationMode, SUBTITLE_FONT_STACKS } from "../utils/subtitles";
import { PodcastScrubber, TranslationControls } from "./shared";
import { ZenTranscript } from "./ZenTranscript";

const CHROME_IDLE_MS = 3000;

export function ZenMode() {
  return useRadio((s) => s.zenOpen) ? <ZenModeContent /> : null;
}

function ZenModeContent() {
  const { openZen, mediaKind, station, title: radioTitle, artworkUrl: radioArtworkUrl, episode, podcastEphemeral, playState, skipBack, skipForward, togglePlay, seekPodcast, skipPodcast } = useRadio(
    useShallow((s) => ({
      openZen: s.openZen, mediaKind: s.mediaKind, station: s.station, title: s.title, artworkUrl: s.artworkUrl,
      episode: s.episode, podcastEphemeral: s.podcastEphemeral, playState: s.playState, skipBack: s.skipBack,
      skipForward: s.skipForward, togglePlay: s.togglePlay, seekPodcast: s.seekPodcast, skipPodcast: s.skipPodcast,
    })),
  );
  const { liveState, liveTimelineEpoch, liveCues, liveTranslations, jumpToLive } = useLiveSubtitles(
    useShallow((s) => ({ liveState: s.state, liveTimelineEpoch: s.timelineEpoch, liveCues: s.cues, liveTranslations: s.translations, jumpToLive: s.jumpToLive })),
  );
  const { zenFontScale, zenKeepAwake, fontFamily, subtitleTranslationMode, subtitleTranslationDirection, subtitleWordHighlight } = useSettings(
    useShallow((s) => ({
      zenFontScale: s.value.zenFontScale, zenKeepAwake: s.value.zenKeepAwake, fontFamily: s.value.subtitleFontFamily,
      subtitleTranslationMode: s.value.subtitleTranslationMode, subtitleTranslationDirection: s.value.subtitleTranslationDirection,
      subtitleWordHighlight: Boolean(s.value.subtitleWordHighlight),
    })),
  );
  const playbackRate = usePlaybackTime((s) => s.playbackRate);
  const [boundaryTick, bumpBoundary] = useReducer((n: number) => n + 1, 0);

  const translationMode = normalizeTranslationMode(subtitleTranslationMode);
  const isLiveRadioZen = Boolean(mediaKind === "radio" && station && isLiveAsrActive(liveState));
  const zenVisible = Boolean((episode && mediaKind === "podcast") || isLiveRadioZen);
  const episodeId = !isLiveRadioZen && zenVisible && episode && !podcastEphemeral ? episode.id : "";

  const { cues: podCues, transcriptVersion, loading: podLoading, error: podError, job, translationEntries: podTranslations } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CAPTION_CUES,
      transcriptVersion: s.transcriptEpisodeId === episodeId ? s.transcriptVersion : 0,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
      translationEntries: s.translationEpisodeId === episodeId ? s.translationEntries : undefined,
    })),
  );

  const cues = isLiveRadioZen ? liveCues : podCues;
  const loading = isLiveRadioZen ? liveState.state === "connecting" || liveState.state === "buffering" : podLoading;
  const error = isLiveRadioZen ? liveState.asrError || "" : podError;
  const translationEntries = isLiveRadioZen ? liveTranslations : podTranslations;

  useEffect(() => { if (episodeId && usePodcast.getState().transcriptEpisodeId !== episodeId) void usePodcast.getState().loadTranscript(episodeId); }, [episodeId]);
  const hasCues = cues.length > 0;
  useEffect(() => {
    if (zenVisible && episodeId && translationMode !== "off" && hasCues) void usePodcast.getState().syncTranslation(episodeId, Math.round(usePlaybackTime.getState().currentTime * 1000));
  }, [zenVisible, episodeId, translationMode, subtitleTranslationDirection, transcriptVersion, hasCues]);

  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const cueKey = usePlaybackTime((s) => {
    if (!zenVisible || !cues.length) return "";
    const { activeIndices, anchorIndex } = index.query(s.currentTime * 1000);
    return `${activeIndices.join(",")}:${anchorIndex}`;
  });
  const vodPlaying = Boolean(zenVisible && !isLiveRadioZen && playState === "playing");
  const vodClockRev = useVodClockRevision(Boolean(zenVisible && !isLiveRadioZen), vodPlaying);
  const liveClockRev = `${liveTimelineEpoch}:${liveState.revision}`;
  const readZenClock = useCallback(() => (isLiveRadioZen ? readLiveClock() : readVodClock(vodPlaying)), [isLiveRadioZen, vodPlaying]);

  const { activeIndices, anchorIndex } = useMemo(() => {
    if (!zenVisible || !cues.length) return { activeIndices: [] as number[], anchorIndex: -1 };
    if (subtitleWordHighlight) return index.query(readZenClock().positionMs);
    if (!cueKey) return { activeIndices: [] as number[], anchorIndex: -1 };
    const [activePart, anchorPart] = cueKey.split(":"), anchor = Number(anchorPart ?? -1);
    return { activeIndices: activePart ? activePart.split(",").map(Number) : [], anchorIndex: Number.isNaN(anchor) ? -1 : anchor };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [zenVisible, cues.length, subtitleWordHighlight, readZenClock, vodClockRev, liveClockRev, index, cueKey, boundaryTick]);

  useCueBoundaryScheduler({
    enabled: Boolean(zenVisible && subtitleWordHighlight && (isLiveRadioZen ? liveState.state === "playing" : vodPlaying)),
    cues, index, activeIndices, anchorIndex, rate: isLiveRadioZen ? 1 : playbackRate, readClock: readZenClock, onBoundary: bumpBoundary,
    revision: `${vodClockRev}|${liveClockRev}|${boundaryTick}|${cueKey}`,
  });

  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isLoadingModel = isLiveRadioZen ? liveState.asrStatus === "loading" : jobForThis?.status === "loading";
  const isGenerating = isLiveRadioZen ? liveState.asrStatus === "listening" || liveState.asrStatus === "decoding" : jobForThis?.status === "generating";
  const progressPct = !isLiveRadioZen && jobForThis && jobForThis.totalWindows > 0 ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100)) : undefined;

  const [showTimestamps, setShowTimestamps] = useState(true), [chromeVisible, setChromeVisible] = useState(true), [isFullScreen, setIsFullScreen] = useState(false);
  const idleTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null), enteredFullScreenRef = useRef(false);

  const bumpChrome = useCallback(() => {
    setChromeVisible(true);
    if (idleTimerRef.current) clearTimeout(idleTimerRef.current);
    idleTimerRef.current = setTimeout(() => setChromeVisible(false), CHROME_IDLE_MS);
  }, []);

  useEffect(() => {
    const active = Boolean(zenVisible && (episodeId || isLiveRadioZen) && zenKeepAwake && playState === "playing");
    void Service.setZenKeepAwake?.(active)?.catch(() => {});
    return () => { if (active) void Service.setZenKeepAwake?.(false)?.catch(() => {}); };
  }, [zenVisible, episodeId, isLiveRadioZen, zenKeepAwake, playState]);

  useEffect(() => {
    if (!zenVisible) {
      setChromeVisible(true);
      if (enteredFullScreenRef.current) { enteredFullScreenRef.current = false; setIsFullScreen(false); void Service.setFullScreen?.(false)?.catch(() => {}); }
      return;
    }
    bumpChrome();
    void Service.isFullScreen?.().then((fs) => setIsFullScreen(Boolean(fs))).catch(() => {});
    return () => { if (idleTimerRef.current) clearTimeout(idleTimerRef.current); };
  }, [zenVisible, bumpChrome]);

  useEffect(() => () => { if (enteredFullScreenRef.current) { enteredFullScreenRef.current = false; void Service.setFullScreen?.(false)?.catch(() => {}); } }, []);

  const toggleFullScreen = useCallback(() => {
    const next = !isFullScreen;
    setIsFullScreen(next); enteredFullScreenRef.current = next;
    void Service.setFullScreen?.(next)?.catch(() => {});
    bumpChrome();
  }, [isFullScreen, bumpChrome]);

  const leaveZen = useCallback(() => {
    if (isFullScreen) { setIsFullScreen(false); enteredFullScreenRef.current = false; void Service.setFullScreen?.(false)?.catch(() => {}); return bumpChrome(); }
    void Service.setZenKeepAwake?.(false)?.catch(() => {});
    openZen(false);
  }, [isFullScreen, openZen, bumpChrome]);

  useEffect(() => {
    if (!zenVisible) return;
    const onKey = (e: KeyboardEvent) => {
      bumpChrome();
      const target = e.target as HTMLElement | null;
      if (e.key === "Escape") {
        if (target?.dataset?.scrubberKeyPreview === "true") return;
        e.preventDefault(); e.stopPropagation(); return leaveZen();
      }
      if (target?.closest?.("input, textarea, select")) return;
      if (e.code === "Space" && !target?.closest?.("button")) { e.preventDefault(); e.stopPropagation(); togglePlay(); }
      else if (!isLiveRadioZen && (e.key === "ArrowLeft" || e.key === "ArrowRight")) { e.preventDefault(); skipPodcast(e.key === "ArrowLeft" ? -skipBack : skipForward); }
      else if (e.key.toLowerCase() === "f" && !e.metaKey && !e.ctrlKey && !e.altKey) { e.preventDefault(); toggleFullScreen(); }
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [zenVisible, isLiveRadioZen, leaveZen, togglePlay, skipPodcast, skipBack, skipForward, toggleFullScreen, bumpChrome]);

  const noopSeek = useCallback(() => {}, []);
  if (!zenVisible || (!episode && !isLiveRadioZen)) return null;

  const zenTitle = isLiveRadioZen ? station?.name || liveState.stationName : episode!.title;
  const zenSubtitle = isLiveRadioZen ? radioTitle || station?.country || "" : episode!.feedTitle;
  const zenBackdrop = isLiveRadioZen ? radioArtworkUrl || station?.favicon || "" : episode!.feedImage;
  const zenKey = isLiveRadioZen ? `live:${liveState.sessionId}` : episode!.id;
  const liveTargetSec = Math.max(1, Math.round(liveState.targetDelayMs / 1000)), liveLagSec = Math.round(liveState.lagMs / 1000);
  const liveBehind = isLiveRadioZen && liveLagSec > liveTargetSec + 3;
  const basePx = Math.round(28 * (zenFontScale / 100));
  const fontStack = SUBTITLE_FONT_STACKS[normalizeSubtitleFontFamily(fontFamily)];
  const chromeCls = `transition-opacity duration-300 motion-reduce:transition-none ${chromeVisible ? "opacity-100" : "pointer-events-none opacity-0"}`;
  const pillBtn = "rounded-lg bg-white/10 px-2.5 py-1 hover:bg-white/20";

  return (
    <div role="dialog" aria-modal="true" aria-label={m.zenMode()} data-testid="zen-mode" onMouseMove={bumpChrome} onDoubleClick={(e) => { if (!(e.target as HTMLElement).closest("button, input")) toggleFullScreen(); }} className="fixed inset-0 z-50 flex flex-col overflow-hidden bg-neutral-950 text-white select-none">
      {zenBackdrop && <div aria-hidden="true" className="pointer-events-none absolute inset-0 scale-110 bg-cover bg-center opacity-25 blur-3xl motion-reduce:hidden" style={{ backgroundImage: `url(${zenBackdrop})` }} />}
      <div aria-hidden="true" className="pointer-events-none absolute inset-0 bg-gradient-to-b from-black/75 via-black/55 to-black/85" />

      <header className={`relative z-10 flex items-center justify-between gap-4 px-6 py-4 ${chromeCls}`}>
        <div className="min-w-0">
          <h2 className="truncate text-base font-semibold">{zenTitle}</h2>
          <p className="truncate text-xs text-neutral-300">{zenSubtitle}</p>
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2 text-xs">
          {(episodeId || isLiveRadioZen) && <TranslationControls mode={translationMode} direction={subtitleTranslationDirection} showDirection episodeId={episodeId || undefined} variant="dark" />}
          <button type="button" onClick={() => void useSettings.getState().update({ zenFontScale: Math.max(75, zenFontScale - 15) })} className="rounded-lg bg-white/10 px-2 py-1 hover:bg-white/20" aria-label="Decrease Zen font size">A−</button>
          <button type="button" onClick={() => void useSettings.getState().update({ zenFontScale: Math.min(200, zenFontScale + 15) })} className="rounded-lg bg-white/10 px-2 py-1 hover:bg-white/20" aria-label="Increase Zen font size">A+</button>
          <button type="button" aria-pressed={showTimestamps} onClick={() => setShowTimestamps((v) => !v)} className={`rounded-lg px-2.5 py-1 ${showTimestamps ? "bg-white/25" : "bg-white/10 hover:bg-white/20"}`}>{m.zenShowTimestamps()}</button>
          <button type="button" aria-pressed={zenKeepAwake} onClick={() => void useSettings.getState().update({ zenKeepAwake: !zenKeepAwake })} className={`rounded-lg px-2.5 py-1 ${zenKeepAwake ? "bg-[var(--accent)] text-white" : "bg-white/10 hover:bg-white/20"}`}>{m.zenKeepAwake()}</button>
          <button type="button" onClick={toggleFullScreen} className={pillBtn}>{isFullScreen ? m.zenExitFullScreen() : m.zenFullScreen()}</button>
          <button type="button" onClick={leaveZen} aria-label={m.zenExit()} className={pillBtn}>{m.zenExit()}</button>
        </div>
      </header>

      {cues.length > 0 ? (
        <ZenTranscript key={zenKey} cues={cues} activeIndices={activeIndices} anchorIndex={anchorIndex} showTimestamps={showTimestamps} basePx={basePx} fontStack={fontStack} seekPodcast={isLiveRadioZen ? noopSeek : seekPodcast} translationMode={translationMode} translationEntries={translationEntries} wordHighlight={Boolean(subtitleWordHighlight)} playing={isLiveRadioZen ? liveState.state === "playing" : vodPlaying} playbackRate={isLiveRadioZen ? 1 : playbackRate} readClock={isLiveRadioZen ? readLiveClock : undefined} clockRevision={isLiveRadioZen ? liveClockRev : vodClockRev} />
      ) : (
        <div className="relative z-10 flex-1 overflow-y-auto px-6 py-[24vh] sm:px-14" style={{ fontFamily: fontStack }}>
          <div className="mx-auto flex max-w-3xl flex-col items-center justify-center gap-3 py-16 text-center text-white/75">
            <p className="text-lg">
              {isLoadingModel ? m.podcastSubtitleLoadingModel() : isLiveRadioZen ? (error ? errorText(error) : m.liveSubtitleListening()) : isGenerating ? `${m.podcastSubtitleGenerating()}${progressPct !== undefined ? ` · ${progressPct}%` : ""}` : loading ? m.loading() : error ? errorText(error) : m.podcastSubtitleMissing()}
            </p>
            {!isLiveRadioZen && !isLoadingModel && !isGenerating && !loading && !podcastEphemeral && episode && (
              <button type="button" onClick={() => void usePodcast.getState().startTranscription(episode.id, Math.round(usePlaybackTime.getState().currentTime * 1000))} className="rounded-xl bg-[var(--accent)] px-4 py-2 text-sm font-medium text-white hover:opacity-90">{m.podcastGenerateSubtitles()}</button>
            )}
          </div>
        </div>
      )}

      <footer className={`relative z-10 mx-auto w-full max-w-2xl px-6 pb-6 pt-2 ${chromeCls}`}>
        {isLiveRadioZen ? (
          <div className="mt-3 flex items-center justify-center gap-4">
            <span className="rounded-full bg-white/10 px-3 py-1 text-xs tabular-nums text-white/80">{liveBehind ? m.liveSubtitleBehindBadge(String(liveLagSec)) : m.liveSubtitleDelayBadge(String(liveTargetSec))}</span>
            <button type="button" onClick={togglePlay} aria-label={playState === "playing" ? m.pause() : m.play()} className="rounded-full bg-[var(--accent)] px-5 py-2 text-sm font-medium text-white hover:opacity-90">{playState === "playing" ? m.pause() : m.play()}</button>
            {liveBehind && <button type="button" onClick={() => void jumpToLive()} className="rounded-full bg-white/15 px-3 py-1.5 text-xs font-medium text-white hover:bg-white/25">{m.liveSubtitleJumpToLive()}</button>}
          </div>
        ) : (
          <>
            <PodcastScrubber key={episode!.id} variant="zen" episodeDurationMs={episode!.observedDurationMs || episode!.durationMs} seekPodcast={seekPodcast} />
            <div className="mt-3 flex items-center justify-center gap-4">
              <button type="button" onClick={() => skipPodcast(-skipBack)} className="rounded-full bg-white/10 px-3 py-1.5 text-xs tabular-nums hover:bg-white/20">-{skipBack}s</button>
              <button type="button" onClick={togglePlay} aria-label={playState === "playing" ? m.pause() : m.play()} className="rounded-full bg-[var(--accent)] px-5 py-2 text-sm font-medium text-white hover:opacity-90">{playState === "playing" ? m.pause() : m.play()}</button>
              <button type="button" onClick={() => skipPodcast(skipForward)} className="rounded-full bg-white/10 px-3 py-1.5 text-xs tabular-nums hover:bg-white/20">+{skipForward}s</button>
            </div>
          </>
        )}
      </footer>
    </div>
  );
}
