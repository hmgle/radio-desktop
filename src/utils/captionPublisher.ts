import { useEffect, useRef, useState } from "react";
import { deriveCaptionSnapshot } from "../hooks/useCaptionModel";
import { readVodPositionMs } from "../hooks/useWordHighlight";
import { events, Service, type CaptionFrame, type PodcastSubtitleState, type PodcastTranscriptCue } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { isLiveAsrActive, useLiveSubtitles } from "../stores/liveSubtitles";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { computeCueKey, getSubtitleIndex, normalizeTranslationMode, type SubtitleIndex, type TranslationDisplayMode } from "./subtitles";
import { subscribeWithSnapshot } from "./subscribeWithSnapshot";

const LOOKAHEAD_BEFORE = 2, LOOKAHEAD_AFTER = 8, HEARTBEAT_MS = 1000;

export function sliceLookaheadCues(cues: PodcastTranscriptCue[], positionMs: number, index?: SubtitleIndex): PodcastTranscriptCue[] {
  if (!cues.length) return [];
  const { activeIndices, anchorIndex } = (index ?? getSubtitleIndex(cues)).query(positionMs);
  const pivot = activeIndices.length ? activeIndices[0]! : anchorIndex >= 0 ? anchorIndex : 0;
  return cues.slice(Math.max(0, pivot - LOOKAHEAD_BEFORE), Math.min(cues.length, pivot + LOOKAHEAD_AFTER + 1));
}

export function buildCaptionFrame(p: {
  publisherId: number; seq: number; episodeId: string; title: string; playing: boolean; advancing?: boolean;
  positionMs: number; rate: number; cues: PodcastTranscriptCue[]; loading: boolean; error: string;
  job: PodcastSubtitleState | null; index?: SubtitleIndex; translationMode?: TranslationDisplayMode;
  translationEntries?: Record<string, string>;
}): CaptionFrame {
  const index = p.index ?? getSubtitleIndex(p.cues);
  const translationMode = p.translationMode ?? "off", translationEntries = p.translationEntries ?? {};
  const snap = deriveCaptionSnapshot(p.cues, p.positionMs, { episodeId: p.episodeId, loading: p.loading, error: p.error, job: p.job, index, translationMode, translationEntries });
  const sliced = sliceLookaheadCues(p.cues, p.positionMs, index);
  return {
    publisherId: p.publisherId, seq: p.seq, episodeId: p.episodeId, title: p.title, status: snap.status, progressPct: snap.progressPct,
    clock: { positionMs: Math.max(0, Math.round(p.positionMs)), rate: Number.isFinite(p.rate) && p.rate > 0 ? p.rate : 1, playing: p.playing, advancing: p.advancing ?? p.playing },
    cues: sliced, translationMode,
    translatedCues: translationMode === "off" ? undefined : sliced.map((c) => translationEntries[computeCueKey(c)]?.trim() ?? ""),
  };
}

function subChanged<T>(subscribe: (cb: (s: T) => void) => () => void, pick: (s: T) => unknown[], initial: T, onChange: () => void) {
  let prev = pick(initial);
  return subscribe((s) => {
    const next = pick(s);
    if (next.some((v, i) => v !== prev[i])) { prev = next; onChange(); }
  });
}

export function CaptionPublisher() {
  const [overlayOpen, setOverlayOpen] = useState(false);
  const [publisherId, setPublisherId] = useState(0);
  const seq = useRef(0);

  useEffect(() => {
    let active = true;
    void Service.nextCaptionPublisher().then((id) => active && setPublisherId(id)).catch(() => {});
    const off = subscribeWithSnapshot(events.overlayState, Service.getCaptionOverlayState, (st) => setOverlayOpen(st.open));
    return () => { active = false; off(); };
  }, []);

  useEffect(() => {
    if (!overlayOpen || !publisherId) return;
    let lastLoadedEpId = "";

    const publish = () => {
      const r = useRadio.getState(), pt = usePlaybackTime.getState(), pod = usePodcast.getState(), live = useLiveSubtitles.getState();
      const translationMode = normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode);

      if (r.mediaKind === "radio" && isLiveAsrActive(live.state)) {
        const cues = live.cues, ls = live.state;
        const isLoading = ls.asrStatus === "loading" || ls.state === "buffering" || ls.state === "connecting";
        const isGen = ls.asrStatus === "listening" || ls.asrStatus === "decoding";
        const epId = `live:${ls.sessionId}`;
        void Service.publishCaptionFrame?.(buildCaptionFrame({
          publisherId, seq: ++seq.current, episodeId: epId, title: r.title || r.station?.name || ls.stationName || "",
          playing: ls.state === "playing", advancing: ls.state === "playing" && !live.clockAnchor.stalled,
          positionMs: ls.positionMs, rate: 1, cues, loading: false, error: ls.asrError || "",
          job: isLoading || isGen ? { revision: ls.revision, episodeId: epId, episodeTitle: ls.stationName, status: isLoading ? "loading" : "generating", positionMs: ls.positionMs, coveredWindows: 0, totalWindows: 0, cueCount: cues.length } : null,
          index: getSubtitleIndex(cues), translationMode, translationEntries: live.translations,
        }))?.catch(() => {});
        return;
      }

      const episodeId = r.mediaKind === "podcast" && r.episode && !r.podcastEphemeral ? r.episode.id : "";
      if (episodeId && pod.transcriptEpisodeId !== episodeId && !pod.transcriptLoading && lastLoadedEpId !== episodeId) {
        lastLoadedEpId = episodeId;
        void pod.loadTranscript(episodeId);
      } else if (!episodeId) lastLoadedEpId = "";
      const cues = episodeId && pod.transcriptEpisodeId === episodeId ? pod.transcript : [];
      void Service.publishCaptionFrame?.(buildCaptionFrame({
        publisherId, seq: ++seq.current, episodeId, title: episodeId && r.episode ? r.episode.title : "",
        playing: r.playState === "playing", advancing: r.playState === "playing" && !pt.seeking && !pt.buffering,
        positionMs: readVodPositionMs(), rate: pt.playbackRate, cues,
        loading: episodeId !== "" && pod.transcriptEpisodeId === episodeId && pod.transcriptLoading,
        error: episodeId !== "" && pod.transcriptEpisodeId === episodeId ? pod.transcriptError : "",
        job: pod.subtitleJob, index: getSubtitleIndex(cues), translationMode,
        translationEntries: episodeId && pod.translationEpisodeId === episodeId ? pod.translationEntries : {},
      }))?.catch(() => {});
    };

    publish();
    const unsubs = [
      subChanged(useRadio.subscribe, (s) => [s.episode?.id ?? "", s.episode?.title ?? "", s.podcastEphemeral, s.playState, s.mediaKind], useRadio.getState(), publish),
      subChanged(usePodcast.subscribe, (p) => [p.transcript, p.transcriptEpisodeId, p.transcriptLoading, p.transcriptError, p.subtitleJob, p.translationEntries, p.translationEpisodeId], usePodcast.getState(), publish),
      subChanged(useLiveSubtitles.subscribe, (l) => [l.state.revision, l.cuesVersion, l.translations], useLiveSubtitles.getState(), publish),
      subChanged(useSettings.subscribe, (s) => [s.value.subtitleTranslationMode], useSettings.getState(), publish),
    ];

    const initT = usePlaybackTime.getState();
    let lastRate = initT.playbackRate, lastTimeSec = initT.currentTime, lastWallMs = performance.now();
    let lastSeeking = initT.seeking, lastBuffering = Boolean(initT.buffering);
    unsubs.push(usePlaybackTime.subscribe((t) => {
      const nowWall = performance.now(), elapsed = Math.max(0, (nowWall - lastWallMs) / 1000);
      const playing = useRadio.getState().playState === "playing";
      const expected = playing && !lastSeeking && !lastBuffering ? elapsed * lastRate : 0;
      const changed = t.playbackRate !== lastRate || t.seeking !== lastSeeking || Boolean(t.buffering) !== lastBuffering ||
        (t.currentTime !== lastTimeSec && (!playing || Math.abs(t.currentTime - lastTimeSec - expected) > 0.35));
      lastRate = t.playbackRate; lastSeeking = t.seeking; lastBuffering = Boolean(t.buffering); lastTimeSec = t.currentTime; lastWallMs = nowWall;
      if (changed) publish();
    }));

    const timer = window.setInterval(() => { if (useRadio.getState().playState === "playing") publish(); }, HEARTBEAT_MS);
    return () => { unsubs.forEach((u) => u()); window.clearInterval(timer); };
  }, [overlayOpen, publisherId]);

  return null;
}
