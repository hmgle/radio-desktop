import { useEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { isLiveAsrActive, isLiveTimeshiftActive, useLiveSubtitles } from "../stores/liveSubtitles";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { useRecording } from "../stores/recording";
import { formatDurationMs, SPEED_PRESETS } from "./podcast/format";
import { MediaCover, PlayPauseIcon, PodcastScrubber, StopIcon } from "./shared";
import { SleepTimerStatus } from "./SleepTimerControl";
import { CountryFlag, EqBars, HeartIcon } from "./ui";

function PodcastSpeedButton() {
  const rate = usePlaybackTime((s) => s.playbackRate), setPodcastRate = useRadio((s) => s.setPodcastRate);
  return (
    <button type="button" onClick={() => setPodcastRate(SPEED_PRESETS[(SPEED_PRESETS.findIndex((r) => r >= rate - 0.01) + 1) % SPEED_PRESETS.length] ?? 1.0)} aria-label={m.podcastSpeed()} title={m.podcastSpeed()} className="rounded-lg border border-neutral-300 px-2 py-1 text-xs font-medium tabular-nums text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800">
      {rate}x
    </button>
  );
}

const SubtitleToggleButton = ({ pressed, subtleActive = false, busy, label, onClick }: { pressed: boolean; subtleActive?: boolean; busy: boolean; label: string; onClick: () => void }) => (
  <button type="button" onClick={onClick} aria-label={label} aria-pressed={pressed} title={label} className={`relative rounded-lg border px-2 py-1 text-xs font-semibold transition-colors ${pressed ? "border-[var(--accent)] bg-[var(--accent)]/12 text-[var(--accent)]" : subtleActive ? "border-[var(--accent)]/50 text-[var(--accent)] hover:bg-[var(--accent)]/10" : "border-neutral-300 text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800"}`}>
    CC{busy && <span aria-hidden="true" className="absolute -right-0.5 -top-0.5 h-2 w-2 animate-pulse rounded-full bg-[var(--accent)]" />}
  </button>
);

function PodcastSubtitleButton({ episodeId }: { episodeId: string }) {
  const showBar = useSettings((s) => s.value.subtitleShowBar);
  const generating = usePodcast((s) => s.subtitleJob?.episodeId === episodeId && (s.subtitleJob.status === "loading" || s.subtitleJob.status === "generating"));
  return <SubtitleToggleButton pressed={showBar} busy={generating} label={m.podcastSubtitleBarToggle()} onClick={() => void useSettings.getState().update({ subtitleShowBar: !showBar })} />;
}

function LiveRadioSubtitleButton() {
  const { liveEnabled, showBar } = useSettings(useShallow((s) => ({ liveEnabled: s.value.liveSubtitleEnabled, showBar: s.value.subtitleShowBar })));
  const { liveActive, liveBusy } = useLiveSubtitles(useShallow((s) => {
    const asrOn = isLiveAsrActive(s.state);
    return { liveActive: asrOn, liveBusy: asrOn && (s.state.state === "buffering" || s.state.asrStatus === "loading" || s.state.asrStatus === "decoding") };
  }));
  const active = liveEnabled && liveActive;
  return <SubtitleToggleButton pressed={liveEnabled && (showBar || !liveActive)} subtleActive={active} busy={active && liveBusy} label={m.liveSubtitleToggle()} onClick={() => void useRadio.getState().toggleLiveSubtitles()} />;
}

const TIMESHIFT_STEP_SEC = 15;
const CLIP_DEFAULT_SEC = 30;

function RadioRecordControl({ active, timeshiftActive, bufferedSec, clipAvailSec, isBehindLive }: {
  active: boolean; timeshiftActive: boolean; bufferedSec: number; clipAvailSec: number; isBehindLive: boolean;
}) {
  const { recState, clipBusy } = useRecording(useShallow((s) => ({ recState: s.state, clipBusy: s.clipBusy })));
  const [menuOpen, setMenuOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!menuOpen) return;
    const onDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) setMenuOpen(false);
    };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setMenuOpen(false); };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => { document.removeEventListener("mousedown", onDown); document.removeEventListener("keydown", onKey); };
  }, [menuOpen]);

  const recording = recState.active && (recState.status === "recording" || recState.status === "starting" || recState.status === "saving");
  if (recording) {
    return (
      <button
        type="button"
        disabled={recState.status === "saving"}
        onClick={() => void useRadio.getState().stopRadioRecording()}
        aria-label={m.recordingStop()}
        title={m.recordingStop()}
        className="flex items-center gap-1.5 rounded-lg border border-red-500/50 bg-red-500/12 px-2 py-1 text-xs font-semibold tabular-nums text-red-600 hover:bg-red-500/20 disabled:opacity-50 dark:text-red-400"
      >
        <span aria-hidden="true" className="h-2 w-2 animate-pulse rounded-full bg-red-500" />
        <span>{formatDurationMs(recState.durationMs)}</span>
      </button>
    );
  }

  const preRollOptions = [15, 30, 60].filter((sec) => bufferedSec >= sec);
  const clipSecs = Math.min(CLIP_DEFAULT_SEC, Math.max(0, Math.floor(clipAvailSec)));
  const clipLabelSec = clipSecs >= 2 ? clipSecs : CLIP_DEFAULT_SEC;

  return (
    <div ref={rootRef} className="relative flex items-center">
      <button
        type="button"
        disabled={!active}
        onClick={() => void useRadio.getState().startRadioRecording("now", 0)}
        aria-label={m.recordingStart()}
        title={m.recordingStart()}
        className={`flex items-center gap-1 border border-neutral-300 px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-100 disabled:opacity-35 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800 ${timeshiftActive ? "rounded-l-lg border-r-0" : "rounded-lg"}`}
      >
        <span aria-hidden="true" className="h-2.5 w-2.5 rounded-full bg-red-500" />
      </button>
      {timeshiftActive && (
        <button
          type="button"
          disabled={!active}
          onClick={() => setMenuOpen((v) => !v)}
          aria-label={m.recordingMenu()}
          aria-expanded={menuOpen}
          title={m.recordingMenu()}
          className="rounded-r-lg border border-neutral-300 px-1.5 py-1 text-[10px] text-neutral-500 hover:bg-neutral-100 disabled:opacity-35 dark:border-neutral-700 dark:text-neutral-400 dark:hover:bg-neutral-800"
        >
          ▾
        </button>
      )}
      {menuOpen && timeshiftActive && (
        <div role="menu" className="absolute bottom-full right-0 z-30 mb-2 w-56 rounded-xl border border-neutral-200 bg-white p-1.5 text-xs shadow-lg dark:border-neutral-700 dark:bg-neutral-900">
          <button
            type="button"
            role="menuitem"
            onClick={() => { setMenuOpen(false); void useRadio.getState().startRadioRecording("now", 0); }}
            className="flex w-full items-center rounded-lg px-2.5 py-1.5 text-left hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {m.recordingFromNow()}
          </button>
          {preRollOptions.map((sec) => (
            <button
              key={sec}
              type="button"
              role="menuitem"
              onClick={() => { setMenuOpen(false); void useRadio.getState().startRadioRecording("preroll", sec); }}
              className="flex w-full items-center rounded-lg px-2.5 py-1.5 text-left hover:bg-neutral-100 dark:hover:bg-neutral-800"
            >
              {m.recordingFromPreRoll(String(sec))}
            </button>
          ))}
          {isBehindLive && (
            <button
              type="button"
              role="menuitem"
              onClick={() => { setMenuOpen(false); void useRadio.getState().startRadioRecording("playback", 0); }}
              className="flex w-full items-center rounded-lg px-2.5 py-1.5 text-left hover:bg-neutral-100 dark:hover:bg-neutral-800"
            >
              {m.recordingFromPlayback()}
            </button>
          )}
          <div className="my-1 border-t border-neutral-200 dark:border-neutral-800" />
          <button
            type="button"
            role="menuitem"
            disabled={clipBusy || clipSecs < 2}
            onClick={() => { setMenuOpen(false); void useRadio.getState().saveRadioClip(clipLabelSec); }}
            className="flex w-full items-center rounded-lg px-2.5 py-1.5 text-left font-medium text-[var(--accent)] hover:bg-[var(--accent)]/10 disabled:opacity-40"
          >
            {m.recordingSaveClip(String(clipLabelSec))}
          </button>
        </div>
      )}
    </div>
  );
}

export function PlayerBar() {
  const STATE_LABEL: Record<string, string> = { connecting: m.connecting(), ready: m.ready(), paused: m.paused(), idle: m.notPlaying(), failed: m.failed() };
  const { mediaKind, station, episode, podcastOffline, podcastEphemeral, skipBack, skipForward, title, icyName, playState, playbackError, artworkUrl, volume, muted, togglePlay, setVolume, toggleMute, toggleFavorite, skipPodcast, seekPodcast, openNowPlaying } = useRadio(
    useShallow((s) => ({
      mediaKind: s.mediaKind, station: s.station, episode: s.episode, podcastOffline: s.podcastOffline, podcastEphemeral: s.podcastEphemeral,
      skipBack: s.skipBack, skipForward: s.skipForward, title: s.title, icyName: s.icyName, playState: s.playState, playbackError: s.playbackError,
      artworkUrl: s.artworkUrl, volume: s.volume, muted: s.muted, togglePlay: s.togglePlay, setVolume: s.setVolume, toggleMute: s.toggleMute,
      toggleFavorite: s.toggleFavorite, skipPodcast: s.skipPodcast, seekPodcast: s.seekPodcast, openNowPlaying: s.openNowPlaying,
    })),
  );
  const { liveBadgeToken, timeshiftActive, canRewind, isBehindLive, bufferedWindowSec, clipAvailSec } = useLiveSubtitles(useShallow((s) => {
    const st = s.state;
    if (!st.active || st.pendingTakeover) return { liveBadgeToken: "", timeshiftActive: false, canRewind: false, isBehindLive: false, bufferedWindowSec: 0, clipAvailSec: 0 };
    const asrOn = isLiveAsrActive(st), tsOn = isLiveTimeshiftActive(st);
    const targetSec = Math.max(1, Math.round(st.targetDelayMs / 1000));
    const lagSec = Math.round(st.lagMs / 1000);
    const behind = st.state !== "connecting" && st.state !== "buffering" && lagSec > targetSec + 2;
    const oldest = st.oldestMs ?? 0;
    const rewindable = st.state !== "connecting" && st.state !== "buffering" && (st.positionMs - oldest >= 1000);
    const winSec = Math.max(0, Math.floor(((st.writtenMs ?? 0) - oldest) / 1000));
    const heardSec = Math.max(0, Math.floor((st.positionMs - oldest) / 1000));
    let token = "";
    if (st.state === "buffering") token = `${asrOn ? "b" : "tb"}:${Math.round(st.bufferedMs / 1000)}:${targetSec}`;
    else if (behind) token = `${asrOn ? "l" : "tl"}:${lagSec}`;
    else if (asrOn) token = `d:${targetSec}`;
    return { liveBadgeToken: token, timeshiftActive: tsOn, canRewind: rewindable, isBehindLive: behind, bufferedWindowSec: winSec, clipAvailSec: heardSec };
  }));

  const isPodcast = mediaKind === "podcast" && episode !== null, playing = playState === "playing", active = playing || playState === "connecting", disabled = isPodcast ? !episode : !station;
  const parts = !isPodcast && liveBadgeToken ? liveBadgeToken.split(":") : null;
  const liveSuffix = !parts ? ""
    : parts[0] === "b" ? m.liveSubtitleBuffering(parts[1]!, parts[2]!)
    : parts[0] === "tb" ? m.timeshiftBuffering(parts[1]!, parts[2]!)
    : parts[0] === "l" ? m.liveSubtitleBehindBadge(parts[1]!)
    : parts[0] === "tl" ? m.timeshiftBehind(parts[1]!)
    : m.liveSubtitleDelayBadge(parts[1]!);
  const headline = isPodcast ? episode.title : station?.name || m.noStation();
  const baseRadio = (playState === "failed" ? errorText(playbackError) : "") || (active ? title || (icyName && station && icyName !== station.name ? icyName : "") || "" : STATE_LABEL[playState] || "");
  const subtitle = isPodcast
    ? playState === "failed" ? errorText(playbackError) || m.failed() : [episode?.feedTitle, podcastEphemeral ? m.podcastPreviewBadge() : podcastOffline ? m.podcastOffline() : ""].filter(Boolean).join(" · ") || "—"
    : [baseRadio, liveSuffix].filter(Boolean).join(" · ") || "—";
  const skipCls = "rounded-lg px-2 py-1.5 text-xs font-medium tabular-nums text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800";

  return (
    <footer className="flex shrink-0 flex-col border-t border-neutral-200 bg-white/80 backdrop-blur dark:border-neutral-800 dark:bg-neutral-900/70">
      {isPodcast && <PodcastScrubber key={episode.id} variant="bar" episodeDurationMs={episode.observedDurationMs || episode.durationMs} seekPodcast={seekPodcast} />}
      <div className="flex h-16 items-center gap-3 px-4">
        <button type="button" onClick={() => openNowPlaying(true)} disabled={disabled} title={isPodcast ? m.podcastEpisodeDetails() : m.viewArtwork()} className="flex min-w-0 flex-1 cursor-pointer items-center gap-3 rounded-xl px-1 py-1 text-left transition-colors hover:bg-neutral-200/40 disabled:cursor-default disabled:hover:bg-transparent dark:hover:bg-neutral-800/40">
          <MediaCover sources={isPodcast ? [episode.feedImage] : [active ? artworkUrl : "", station?.favicon]} isPodcast={isPodcast} playing={playing} className="relative flex h-11 w-11 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400" imgClassName="metadata-in h-11 w-11 object-cover" />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              {playing && <EqBars className="shrink-0" />}
              <p title={headline} className="truncate text-sm font-medium">
                {headline}
                {!isPodcast && station?.countrycode && (
                  <span className="ml-1.5 text-[11px] font-normal text-neutral-400"><CountryFlag code={station.countrycode} className="mr-1" />{station.country || station.countrycode}</span>
                )}
              </p>
            </div>
            <div className="mt-0.5 overflow-hidden">
              <p key={subtitle} className={`${!isPodcast && title && playing ? "metadata-in" : ""} truncate text-xs text-neutral-500 dark:text-neutral-400 ${playState === "failed" ? "text-red-500" : ""}`} title={subtitle}>{subtitle}</p>
            </div>
          </div>
        </button>

        <SleepTimerStatus />

        <div className="flex shrink-0 items-center gap-1.5">
          {!isPodcast && station?.stationuuid && (
            <button type="button" onClick={() => void toggleFavorite(station)} aria-label={station.favorite ? m.unfavorite() : m.favorite()} aria-pressed={station.favorite} title={station.favorite ? m.unfavorite() : m.favorite()} className={`rounded-full p-2 transition-colors ${station.favorite ? "text-[var(--accent)]" : "text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200"}`}><HeartIcon filled={station.favorite} /></button>
          )}
          {isPodcast && <button type="button" onClick={() => skipPodcast(-skipBack)} aria-label={m.podcastSkipBack(skipBack)} title={m.podcastSkipBack(skipBack)} className={skipCls}>-{skipBack}s</button>}
          {!isPodcast && timeshiftActive && (
            <button type="button" disabled={!canRewind} onClick={() => void useRadio.getState().seekLiveByMs(-TIMESHIFT_STEP_SEC * 1000)} aria-label={m.timeshiftRewind(String(TIMESHIFT_STEP_SEC))} title={m.timeshiftRewind(String(TIMESHIFT_STEP_SEC))} className={`${skipCls} disabled:opacity-35`}>-{TIMESHIFT_STEP_SEC}s</button>
          )}
          <button type="button" onClick={togglePlay} disabled={disabled} aria-label={active ? m.pause() : m.play()} title={active ? m.pause() : m.play()} className="flex h-10 w-10 items-center justify-center rounded-full bg-[var(--accent)] text-white shadow transition-transform hover:scale-105 active:scale-95 disabled:opacity-30">
            <PlayPauseIcon playing={active} className={active ? "h-4.5 w-4.5" : "ml-0.5 h-4.5 w-4.5"} />
          </button>
          {!isPodcast && timeshiftActive && isBehindLive && (
            <>
              <button type="button" onClick={() => void useRadio.getState().seekLiveByMs(TIMESHIFT_STEP_SEC * 1000)} aria-label={m.timeshiftForward(String(TIMESHIFT_STEP_SEC))} title={m.timeshiftForward(String(TIMESHIFT_STEP_SEC))} className={skipCls}>+{TIMESHIFT_STEP_SEC}s</button>
              <button type="button" onClick={() => void useRadio.getState().jumpLiveToLive()} aria-label={m.timeshiftJumpToLive()} title={m.timeshiftJumpToLive()} className="rounded-lg bg-[var(--accent)]/15 px-2 py-1 text-xs font-semibold text-[var(--accent)] hover:bg-[var(--accent)]/25">{m.timeshiftJumpToLive()}</button>
            </>
          )}
          {isPodcast && (
            <>
              <button type="button" onClick={() => skipPodcast(skipForward)} aria-label={m.podcastSkipForward(skipForward)} title={m.podcastSkipForward(skipForward)} className={skipCls}>+{skipForward}s</button>
              <PodcastSpeedButton />
              {!podcastEphemeral && <PodcastSubtitleButton episodeId={episode.id} />}
            </>
          )}
          {!isPodcast && station && (
            <>
              <RadioRecordControl active={active || playState === "paused"} timeshiftActive={timeshiftActive} bufferedSec={bufferedWindowSec} clipAvailSec={clipAvailSec} isBehindLive={isBehindLive} />
              <LiveRadioSubtitleButton />
            </>
          )}
          <button type="button" onClick={() => useRadio.getState().handleUICommand("stop")} disabled={disabled || playState === "idle" || playState === "ready"} aria-label={m.stop()} title={m.stop()} className="rounded-full p-2 text-neutral-500 hover:bg-neutral-200 disabled:opacity-30 dark:hover:bg-neutral-800"><StopIcon /></button>
          <div className="flex items-center gap-1.5 pl-1">
            <button type="button" onClick={toggleMute} aria-label={muted || volume === 0 ? m.unmute() : m.mute()} title={muted || volume === 0 ? m.unmute() : m.mute()} className="rounded-lg p-1 text-neutral-400 hover:bg-neutral-200/60 hover:text-neutral-600 dark:hover:bg-neutral-800 dark:hover:text-neutral-200">
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" className="h-4 w-4">
                <path d="M4 9.5v5h3.2L12 18.7V5.3L7.2 9.5H4z" fill="currentColor" stroke="none" />
                {muted || volume === 0 ? <path d="m15.5 9.5 5 5m0-5-5 5" strokeLinecap="round" /> : <path d="M15.5 8.8a4.8 4.8 0 0 1 0 6.4M18 6.5a8 8 0 0 1 0 11" strokeLinecap="round" />}
              </svg>
            </button>
            <input aria-label={m.volume()} type="range" min={0} max={100} value={muted ? 0 : volume} onChange={(e) => setVolume(Number(e.target.value))} className="h-1 w-24 cursor-pointer appearance-none rounded-full bg-neutral-300 accent-[var(--accent)] dark:bg-neutral-700" />
          </div>
        </div>
      </div>
    </footer>
  );
}
