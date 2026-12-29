import { useEffect, useRef, useState } from "react";
import { deriveCaptionSnapshot } from "../hooks/useCaptionModel";
import { readVodPositionMs } from "../hooks/useWordHighlight";
import { Service, events, type CaptionFrame, type PodcastSubtitleState, type PodcastTranscriptCue } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { useLiveSubtitles } from "../stores/liveSubtitles";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { computeCueKey, getSubtitleIndex, normalizeTranslationMode, type SubtitleIndex, type TranslationDisplayMode } from "./subtitles";
import { subscribeWithSnapshot } from "./subscribeWithSnapshot";

const LOOKAHEAD_BEFORE = 2;
const LOOKAHEAD_AFTER = 8;
const HEARTBEAT_MS = 1000;

export function sliceLookaheadCues(
  cues: PodcastTranscriptCue[],
  positionMs: number,
  index?: SubtitleIndex,
): PodcastTranscriptCue[] {
  if (cues.length === 0) return [];
  const idx = index ?? getSubtitleIndex(cues);
  const { activeIndices, anchorIndex } = idx.query(positionMs);
  const pivot = activeIndices.length > 0 ? activeIndices[0]! : anchorIndex >= 0 ? anchorIndex : 0;
  const start = Math.max(0, pivot - LOOKAHEAD_BEFORE);
  const end = Math.min(cues.length, pivot + LOOKAHEAD_AFTER + 1);
  return cues.slice(start, end);
}

export function buildCaptionFrame(params: {
  publisherId: number;
  seq: number;
  episodeId: string;
  title: string;
  playing: boolean;
  advancing?: boolean;
  positionMs: number;
  rate: number;
  cues: PodcastTranscriptCue[];
  loading: boolean;
  error: string;
  job: PodcastSubtitleState | null;
  index?: SubtitleIndex;
  translationMode?: TranslationDisplayMode;
  translationEntries?: Record<string, string>;
}): CaptionFrame {
  const index = params.index ?? getSubtitleIndex(params.cues);
  const translationMode = params.translationMode ?? "off";
  const translationEntries = params.translationEntries ?? {};
  const snap = deriveCaptionSnapshot(params.cues, params.positionMs, {
    episodeId: params.episodeId,
    loading: params.loading,
    error: params.error,
    job: params.job,
    index,
    translationMode,
    translationEntries,
  });
  const sliced = sliceLookaheadCues(params.cues, params.positionMs, index);
  const translatedCues =
    translationMode === "off"
      ? undefined
      : sliced.map((c) => translationEntries[computeCueKey(c)]?.trim() ?? "");
  return {
    publisherId: params.publisherId,
    seq: params.seq,
    episodeId: params.episodeId,
    title: params.title,
    status: snap.status,
    progressPct: snap.progressPct,
    clock: {
      positionMs: Math.max(0, Math.round(params.positionMs)),
      rate: Number.isFinite(params.rate) && params.rate > 0 ? params.rate : 1,
      playing: params.playing,
      advancing: params.advancing ?? params.playing,
    },
    cues: sliced,
    translationMode,
    translatedCues,
  };
}

/**
 * Publishes CaptionFrame updates from the main page (single source of truth)
 * to Go ONLY while the Desktop Caption Overlay is open. Uses store subscriptions
 * and a 1s drift-correction interval while playing — never rAF or visibility.
 */
export function CaptionPublisher() {
  const [overlayOpen, setOverlayOpen] = useState(false);
  const [publisherId, setPublisherId] = useState(0);
  const seq = useRef(0);

  useEffect(() => {
    let active = true;
    void Service.nextCaptionPublisher().then((id) => {
      if (active) setPublisherId(id);
    }).catch(() => {});
    const off = subscribeWithSnapshot(events.overlayState, Service.getCaptionOverlayState, (st) => setOverlayOpen(st.open));
    return () => {
      active = false;
      off();
    };
  }, []);

  useEffect(() => {
    if (!overlayOpen || !publisherId) return;

    let lastLoadedEpisodeId = "";
    const publish = () => {
      const r = useRadio.getState();
      const pt = usePlaybackTime.getState();
      const pod = usePodcast.getState();
      const live = useLiveSubtitles.getState();
      const st = useSettings.getState().value;
      const translationMode = normalizeTranslationMode(st.subtitleTranslationMode);

      if (r.mediaKind === "radio" && live.state.active) {
        const cues = live.cues;
        const isLoading = live.state.asrStatus === "loading" || live.state.state === "buffering" || live.state.state === "connecting";
        const isGenerating = live.state.asrStatus === "listening" || live.state.asrStatus === "decoding";
        const frame = buildCaptionFrame({
          publisherId,
          seq: ++seq.current,
          episodeId: `live:${live.state.sessionId}`,
          title: r.title || r.station?.name || live.state.stationName || "",
          playing: live.state.state === "playing",
          advancing: live.state.state === "playing" && !live.clockAnchor.stalled,
          positionMs: live.state.positionMs,
          rate: 1,
          cues,
          loading: false,
          error: live.state.asrError || "",
          job: isLoading || isGenerating
            ? {
                revision: live.state.revision,
                episodeId: `live:${live.state.sessionId}`,
                episodeTitle: live.state.stationName,
                status: isLoading ? "loading" : "generating",
                positionMs: live.state.positionMs,
                coveredWindows: 0,
                totalWindows: 0,
                cueCount: cues.length,
              }
            : null,
          index: getSubtitleIndex(cues),
          translationMode,
          translationEntries: live.translations,
        });
        void Service.publishCaptionFrame?.(frame)?.catch(() => {});
        return;
      }

      const episodeId = r.mediaKind === "podcast" && r.episode && !r.podcastEphemeral ? r.episode.id : "";
      if (episodeId && pod.transcriptEpisodeId !== episodeId && !pod.transcriptLoading && lastLoadedEpisodeId !== episodeId) {
        lastLoadedEpisodeId = episodeId;
        void pod.loadTranscript(episodeId);
      } else if (!episodeId) {
        lastLoadedEpisodeId = "";
      }
      const cues = episodeId && pod.transcriptEpisodeId === episodeId ? pod.transcript : [];
      const translationEntries = episodeId && pod.translationEpisodeId === episodeId ? pod.translationEntries : {};
      const frame = buildCaptionFrame({
        publisherId,
        seq: ++seq.current,
        episodeId,
        title: episodeId && r.episode ? r.episode.title : "",
        // Keep playing reflecting playback intent (for Play/Pause button), while
        // advancing stops overlay extrapolation during seeking or buffering.
        playing: r.playState === "playing",
        advancing: r.playState === "playing" && !pt.seeking && !pt.buffering,
        positionMs: readVodPositionMs(),
        rate: pt.playbackRate,
        cues,
        loading: episodeId !== "" && pod.transcriptEpisodeId === episodeId && pod.transcriptLoading,
        error: episodeId !== "" && pod.transcriptEpisodeId === episodeId ? pod.transcriptError : "",
        job: pod.subtitleJob,
        index: getSubtitleIndex(cues),
        translationMode,
        translationEntries,
      });
      void Service.publishCaptionFrame?.(frame)?.catch(() => {});
    };

    publish();

    let lastEpisodeId = useRadio.getState().episode?.id ?? "";
    let lastEpisodeTitle = useRadio.getState().episode?.title ?? "";
    let lastEphemeral = useRadio.getState().podcastEphemeral;
    let lastPlayState = useRadio.getState().playState;
    let lastMediaKind = useRadio.getState().mediaKind;
    let lastRate = usePlaybackTime.getState().playbackRate;
    let lastTimeSec = usePlaybackTime.getState().currentTime;
    let lastTimeWallMs = performance.now();
    let lastSeeking = usePlaybackTime.getState().seeking;
    let lastBuffering = Boolean(usePlaybackTime.getState().buffering);

    const initPod = usePodcast.getState();
    let lastTranscript = initPod.transcript;
    let lastTranscriptEp = initPod.transcriptEpisodeId;
    let lastTranscriptLoading = initPod.transcriptLoading;
    let lastTranscriptError = initPod.transcriptError;
    let lastSubtitleJob = initPod.subtitleJob;
    let lastTransEntries = initPod.translationEntries;
    let lastTransEp = initPod.translationEpisodeId;
    let lastTransMode = useSettings.getState().value.subtitleTranslationMode;
    const initLive = useLiveSubtitles.getState();
    let lastLiveRev = initLive.state.revision;
    let lastLiveCuesVer = initLive.cuesVersion;
    let lastLiveTranslations = initLive.translations;

    const unsubRadio = useRadio.subscribe((s) => {
      const epId = s.episode?.id ?? "";
      const epTitle = s.episode?.title ?? "";
      if (
        epId !== lastEpisodeId ||
        epTitle !== lastEpisodeTitle ||
        s.podcastEphemeral !== lastEphemeral ||
        s.playState !== lastPlayState ||
        s.mediaKind !== lastMediaKind
      ) {
        lastEpisodeId = epId;
        lastEpisodeTitle = epTitle;
        lastEphemeral = s.podcastEphemeral;
        lastPlayState = s.playState;
        lastMediaKind = s.mediaKind;
        publish();
      }
    });

    const unsubPod = usePodcast.subscribe((p) => {
      if (
        p.transcript !== lastTranscript ||
        p.transcriptEpisodeId !== lastTranscriptEp ||
        p.transcriptLoading !== lastTranscriptLoading ||
        p.transcriptError !== lastTranscriptError ||
        p.subtitleJob !== lastSubtitleJob ||
        p.translationEntries !== lastTransEntries ||
        p.translationEpisodeId !== lastTransEp
      ) {
        lastTranscript = p.transcript;
        lastTranscriptEp = p.transcriptEpisodeId;
        lastTranscriptLoading = p.transcriptLoading;
        lastTranscriptError = p.transcriptError;
        lastSubtitleJob = p.subtitleJob;
        lastTransEntries = p.translationEntries;
        lastTransEp = p.translationEpisodeId;
        publish();
      }
    });

    const unsubLive = useLiveSubtitles.subscribe((l) => {
      if (
        l.state.revision !== lastLiveRev ||
        l.cuesVersion !== lastLiveCuesVer ||
        l.translations !== lastLiveTranslations
      ) {
        lastLiveRev = l.state.revision;
        lastLiveCuesVer = l.cuesVersion;
        lastLiveTranslations = l.translations;
        publish();
      }
    });

    const unsubSettings = useSettings.subscribe((s) => {
      if (s.value.subtitleTranslationMode !== lastTransMode) {
        lastTransMode = s.value.subtitleTranslationMode;
        publish();
      }
    });

    const unsubTime = usePlaybackTime.subscribe((t) => {
      const nowWallMs = performance.now();
      const elapsedWallSec = Math.max(0, (nowWallMs - lastTimeWallMs) / 1000);
      const rateChanged = t.playbackRate !== lastRate;
      const seekingChanged = t.seeking !== lastSeeking;
      const bufferingChanged = Boolean(t.buffering) !== lastBuffering;
      const timeChanged = t.currentTime !== lastTimeSec;
      const playingNow = useRadio.getState().playState === "playing";
      // Compare actual media advancement against expected wall-time advancement so
      // 1.5x–3.0x normal playback does not trigger false seek IPC bursts, while
      // fine scrubs (>0.35s off expected) still sync immediately.
      const deltaMedia = t.currentTime - lastTimeSec;
      const expectedMedia = playingNow && !lastSeeking && !lastBuffering ? elapsedWallSec * lastRate : 0;
      const jumped = timeChanged && Math.abs(deltaMedia - expectedMedia) > 0.35;
      const pausedSeek = timeChanged && !playingNow;
      lastRate = t.playbackRate;
      lastSeeking = t.seeking;
      lastBuffering = Boolean(t.buffering);
      lastTimeSec = t.currentTime;
      lastTimeWallMs = nowWallMs;
      if (rateChanged || seekingChanged || bufferingChanged || jumped || pausedSeek) {
        publish();
      }
    });

    // Periodic drift correction while playing (runs even when main window is hidden).
    const timer = window.setInterval(() => {
      if (useRadio.getState().playState === "playing") {
        publish();
      }
    }, HEARTBEAT_MS);

    return () => {
      unsubRadio();
      unsubPod();
      unsubLive();
      unsubSettings();
      unsubTime();
      window.clearInterval(timer);
    };
  }, [overlayOpen, publisherId]);

  return null;
}
