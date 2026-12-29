import { useEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { usePodcast } from "../stores/podcast";
import {
  clampSubtitleFontSize,
  normalizeSubtitleFontFamily,
  SUBTITLE_FONT_SIZE_MAX,
  SUBTITLE_FONT_SIZE_MIN,
  subtitleTextStyle,
} from "../utils/subtitles";
import { formatBytes } from "./podcast/format";
import { SettingsGroup, SettingsRow, settingsControl } from "./SettingsPage";

function modelDescription(id: string): string {
  switch (id) {
    case "sensevoice-small-int8":
      return m.subtitleModelDefault();
    case "qwen3-asr-0.6b-int8":
      return m.subtitleModelQwen3();
    default:
      return id;
  }
}

function diagnosticDetail(raw?: string): string {
  const trimmed = raw?.trim() ?? "";
  if (!trimmed) return "";
  const match = /^radio:\w+:\s*([\s\S]+)$/.exec(trimmed);
  if (match?.[1]) return match[1].trim();
  return errorText(trimmed);
}

function StatusBadge({
  ok,
  neutral,
  label,
  title,
}: {
  ok: boolean;
  neutral?: boolean;
  label: string;
  title?: string;
}) {
  return (
    <span
      title={title || undefined}
      className={`inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium ${
        ok
          ? "bg-emerald-500/15 text-emerald-700 dark:text-emerald-400"
          : neutral
            ? "bg-neutral-200/80 text-neutral-600 dark:bg-neutral-700/80 dark:text-neutral-300"
            : "bg-amber-500/15 text-amber-700 dark:text-amber-400"
      }`}
    >
      <span aria-hidden="true">{ok ? "✓" : neutral ? "·" : "!"}</span>
      {label}
    </span>
  );
}

export function SubtitleSettings() {
  const value = useSettings(
    useShallow((s) => ({
      subtitleModel: s.value.subtitleModel,
      subtitleFfmpegPath: s.value.subtitleFfmpegPath,
      translationModelMirror: s.value.translationModelMirror,
      liveSubtitleModel: s.value.liveSubtitleModel,
      subtitleFontSize: s.value.subtitleFontSize,
      subtitleFontFamily: s.value.subtitleFontFamily,
      subtitleWordHighlight: s.value.subtitleWordHighlight,
      subtitleLanguage: s.value.subtitleLanguage,
      subtitleThreads: s.value.subtitleThreads,
      subtitleMaxSegmentSecs: s.value.subtitleMaxSegmentSecs,
      subtitleVADProfile: s.value.subtitleVADProfile,
      subtitleModelMirror: s.value.subtitleModelMirror,
      captionOverlayOpacity: s.value.captionOverlayOpacity,
      captionOverlayBackground: s.value.captionOverlayBackground,
      captionOverlayFontSize: s.value.captionOverlayFontSize,
      captionOverlayLines: s.value.captionOverlayLines,
      captionOverlayEnabled: s.value.captionOverlayEnabled,
      captionOverlayLocked: s.value.captionOverlayLocked,
      zenKeepAwake: s.value.zenKeepAwake,
      captionOverlayToggleShortcut: s.value.captionOverlayToggleShortcut,
      captionOverlayLockShortcut: s.value.captionOverlayLockShortcut,
      subtitleTranslationMode: s.value.subtitleTranslationMode,
      subtitleTranslationDirection: s.value.subtitleTranslationDirection,
      liveSubtitleEnabled: s.value.liveSubtitleEnabled,
      liveSubtitleDelaySecs: s.value.liveSubtitleDelaySecs,
      liveSubtitlePauseBufferSecs: s.value.liveSubtitlePauseBufferSecs,
    })),
  );
  const update = (patch: Parameters<ReturnType<typeof useSettings.getState>["update"]>[0]) =>
    useSettings.getState().update(patch);
  const {
    doctor,
    doctorLoading,
    models,
    task,
    subtitleJob,
    translateDoctor,
    translateDoctorLoading,
    translateModels,
    translateTask,
  } = usePodcast(
    useShallow((s) => ({
      doctor: s.speechDoctor,
      doctorLoading: s.speechDoctorLoading,
      models: s.speechModels,
      task: s.speechTask,
      subtitleJob: s.subtitleJob,
      translateDoctor: s.translateDoctor,
      translateDoctorLoading: s.translateDoctorLoading,
      translateModels: s.translateModels,
      translateTask: s.translateTask,
    })),
  );

  const [threadsReset, setThreadsReset] = useState(0);
  const [segReset, setSegReset] = useState(0);
  const [mirrorReset, setMirrorReset] = useState(0);
  const [trMirrorReset, setTrMirrorReset] = useState(0);
  const [pathsReset, setPathsReset] = useState(0);
  const [verifiedId, setVerifiedId] = useState("");
  const [verifyingId, setVerifyingId] = useState("");
  const [verifiedTrId, setVerifiedTrId] = useState("");
  const [verifyingTrId, setVerifyingTrId] = useState("");
  const advancedRef = useRef<HTMLDetailsElement>(null);
  const ffmpegInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    void usePodcast.getState().refreshSpeechStatus();
  }, [value.subtitleModel, value.subtitleFfmpegPath]);

  useEffect(() => {
    void usePodcast.getState().refreshTranslateStatus();
  }, [value.translationModelMirror]);

  const taskRunning = Boolean(task?.running);
  useEffect(() => {
    if (taskRunning || !models.some((model) => model.id === verifiedId && model.present)) {
      setVerifiedId("");
    }
  }, [models, taskRunning, verifiedId]);
  const transcribing = subtitleJob?.status === "loading" || subtitleJob?.status === "generating";
  const busy = taskRunning || transcribing;
  const platformSupported = doctor ? doctor.platformSupported : true;
  const isQwen3 = value.subtitleModel === "qwen3-asr-0.6b-int8";
  const effectiveLiveModel = value.liveSubtitleModel || value.subtitleModel;
  const vadProfileActive =
    value.subtitleModel === "sensevoice-small-int8" || effectiveLiveModel === "sensevoice-small-int8";
  const selectedModel = models.find((item) => item.id === value.subtitleModel);
  const ffmpegCheckFailed = Boolean(doctor && doctor.platformSupported && !doctor.ffmpegOk);
  const ffmpegErrorDetail = doctor && !doctor.ffmpegOk ? diagnosticDetail(doctor.ffmpegDetail) : "";
  const runtimeBusy = Boolean(
    doctor && !doctor.runtimeOk && /^radio:subtitleBusy\b/.test(doctor.runtimeDetail ?? ""),
  );
  const runtimeUnchecked = Boolean(
    doctor && !doctor.runtimeOk && (doctor.runtimeUnchecked || runtimeBusy),
  );
  const runtimeInlineDetail = runtimeUnchecked ? diagnosticDetail(doctor?.runtimeDetail) : "";
  const needsPrepare = Boolean(
    doctor && doctor.platformSupported && !runtimeUnchecked && (!doctor.runtimeOk || !doctor.modelOk),
  );
  const showPrepareButton = Boolean(needsPrepare && !doctor?.modelOk);
  const showSeparateRuntimeNotice = Boolean(
    doctor &&
      doctor.platformSupported &&
      !doctor.runtimeOk &&
      !runtimeUnchecked &&
      !taskRunning &&
      doctor.modelOk,
  );
  const runtimeSizeLabel = doctor?.runtimeBytes ? formatBytes(doctor.runtimeBytes) : "~10 MB";
  const missingRuntimeBytes = doctor && !doctor.runtimeOk ? (doctor.runtimeBytes || 0) : 0;
  // ListModels().bytes already includes Silero VAD; omit size entirely until the
  // selected model metadata has loaded so runtimeBytes is never shown as the full total.
  const prepareDownloadBytes =
    showPrepareButton && selectedModel ? missingRuntimeBytes + selectedModel.bytes : 0;
  const prepareSizeLabel = prepareDownloadBytes > 0 ? formatBytes(prepareDownloadBytes) : "";
  const prepareTargetHint =
    showPrepareButton && prepareSizeLabel
      ? m.subtitlePrepareTargetHint(value.subtitleModel, prepareSizeLabel)
      : "";
  const runtimeReady = Boolean(doctor?.runtimeOk);

  const focusExecutablePaths = () => {
    if (advancedRef.current) {
      advancedRef.current.open = true;
      advancedRef.current.scrollIntoView?.({ behavior: "smooth", block: "nearest" });
    }
    ffmpegInputRef.current?.focus();
  };

  const progressPct =
    taskRunning && task?.totalBytes && task.totalBytes > 0
      ? Math.min(100, Math.round(((task.doneBytes ?? 0) / task.totalBytes) * 100))
      : null;

  const taskStageLabel = () => {
    if (!task) return "";
    if (task.stage === "extracting") return m.subtitleExtractingRuntime();
    if (task.stage === "verify" || task.stage === "verifying") return m.subtitleVerifying();
    if (task.file) return m.subtitleDownloadingFile(task.file);
    if (task.kind === "prepare") return m.subtitlePreparing();
    if (task.kind === "setup") return m.subtitleSettingUp();
    if (task.kind === "model-install") return m.loading();
    return "";
  };

  const retryFailedTask = () => {
    if (!task) return;
    if (task.kind === "prepare") {
      void usePodcast.getState().prepareSpeech(task.modelId || value.subtitleModel);
    } else if (task.kind === "setup") {
      void usePodcast.getState().setupSpeechRuntime();
    } else if (task.kind === "model-install") {
      void usePodcast.getState().installSpeechModel(task.modelId || value.subtitleModel);
    }
  };

  return (
    <div id="subtitle-settings">
      <SettingsGroup title={m.subtitleGroup()}>
        {/* Runtime & Environment Diagnostics */}
        <div className="px-4 py-3">
          <div className="space-y-2.5">
            <div>
              <div className="text-sm font-medium">{m.subtitleEnvTitle()}</div>
              <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
                {m.subtitleEnvHint()}
              </p>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {taskRunning && (task?.kind === "setup" || task?.kind === "prepare") ? (
                <button
                  type="button"
                  onClick={() => usePodcast.getState().cancelSpeechTask()}
                  className={settingsControl}
                >
                  {m.cancel()}
                </button>
              ) : (
                <>
                  {showPrepareButton && (
                    <button
                      type="button"
                      disabled={busy || runtimeBusy || !platformSupported}
                      title={prepareTargetHint || value.subtitleModel}
                      onClick={() => void usePodcast.getState().prepareSpeech(value.subtitleModel)}
                      className="rounded-lg bg-[var(--accent)] px-3 py-2 text-sm font-medium text-white disabled:opacity-40"
                    >
                      {prepareSizeLabel ? m.subtitlePrepareAllWithSize(prepareSizeLabel) : m.subtitlePrepareAll()}
                    </button>
                  )}
                  <button
                    type="button"
                    disabled={busy || runtimeBusy || !platformSupported || runtimeReady}
                    onClick={() => {
                      if (!runtimeReady) {
                        void usePodcast.getState().setupSpeechRuntime();
                      }
                    }}
                    className={
                      runtimeReady || showPrepareButton
                        ? settingsControl
                        : "rounded-lg bg-[var(--accent)] px-3 py-2 text-sm font-medium text-white disabled:opacity-40"
                    }
                  >
                    {runtimeReady ? m.subtitleReady() : m.subtitleSetupRuntime()}
                  </button>
                </>
              )}
              <button
                type="button"
                disabled={doctorLoading}
                onClick={() => void usePodcast.getState().refreshSpeechStatus()}
                className={settingsControl}
              >
                {m.subtitleRecheck()}
              </button>
            </div>
          </div>

          {doctor && (
            <div className="mt-3 grid grid-cols-1 gap-x-4 gap-y-2.5 rounded-lg bg-neutral-100/80 p-3 text-xs sm:grid-cols-2 dark:bg-neutral-800/60">
              <div className="flex min-w-0 items-center justify-between gap-2">
                <span className="truncate text-neutral-500 dark:text-neutral-400">{m.subtitlePlatformStatus()}</span>
                <StatusBadge ok={doctor.platformSupported} label={doctor.platform} />
              </div>
              <div className="min-w-0">
                <div className="flex min-w-0 items-center justify-between gap-2">
                  <span className="truncate text-neutral-500 dark:text-neutral-400">
                    sherpa-onnx 2.0.1
                    {!doctor.runtimeOk && doctor.runtimeBytes ? ` (${runtimeSizeLabel})` : ""}
                  </span>
                  <StatusBadge
                    ok={doctor.runtimeOk}
                    label={
                      doctor.runtimeOk
                        ? m.subtitleReady()
                        : runtimeBusy
                          ? m.subtitleRuntimeBusy()
                          : runtimeUnchecked
                            ? m.subtitleRuntimeUnchecked()
                            : m.subtitleNotReady()
                    }
                    title={doctor.runtimeOk ? doctor.runtimeDetail : diagnosticDetail(doctor.runtimeDetail)}
                  />
                </div>
                {runtimeInlineDetail && (
                  <p className="mt-1 break-all text-[11px] leading-snug text-neutral-600 dark:text-neutral-300">
                    {runtimeInlineDetail}
                  </p>
                )}
              </div>
              <div className="flex min-w-0 items-center justify-between gap-2">
                <span className="truncate text-neutral-500 dark:text-neutral-400">{m.subtitleAudioDecoder()}</span>
                <StatusBadge
                  ok
                  label={m.subtitleBuiltinDecoderReady()}
                  title="MP3 / M4A / WAV / OGG / FLAC"
                />
              </div>
              <div className="min-w-0">
                <div className="flex min-w-0 items-center justify-between gap-2">
                  <span className="truncate text-neutral-500 dark:text-neutral-400">FFmpeg</span>
                  <StatusBadge
                    ok={doctor.ffmpegOk}
                    neutral={!doctor.ffmpegOk}
                    label={doctor.ffmpegOk ? m.subtitleFfmpegOptionalReady() : m.subtitleFfmpegOptionalMissing()}
                    title={doctor.ffmpegOk ? doctor.ffmpegDetail : ffmpegErrorDetail}
                  />
                </div>
                {ffmpegErrorDetail && (
                  <p className="mt-1 break-all font-mono text-[11px] leading-snug text-neutral-600 dark:text-neutral-400">
                    {ffmpegErrorDetail}
                  </p>
                )}
              </div>
              {!doctor.platformSupported && (
                <p className="col-span-full text-amber-700 dark:text-amber-400">
                  {m.subtitlePlatformUnsupported()}
                </p>
              )}
              {ffmpegCheckFailed && (
                <div className="col-span-full flex flex-wrap items-center justify-between gap-2 border-t border-neutral-200/80 pt-2 text-neutral-700 dark:border-neutral-700/80 dark:text-neutral-300">
                  <p className="min-w-44 flex-1 leading-relaxed">{m.subtitleMissingToolsHint()}</p>
                  <button
                    type="button"
                    onClick={focusExecutablePaths}
                    className="shrink-0 rounded-md border border-neutral-300 px-2.5 py-1 text-xs font-medium text-neutral-700 hover:bg-neutral-200/70 dark:border-neutral-600 dark:text-neutral-200 dark:hover:bg-neutral-700"
                  >
                    {m.subtitleConfigurePaths()}
                  </button>
                </div>
              )}
              {showSeparateRuntimeNotice && (
                <p className="col-span-full border-t border-neutral-200/80 pt-2 leading-relaxed text-neutral-700 dark:border-neutral-700/80 dark:text-neutral-300">
                  {m.subtitleRuntimeSeparateHint(runtimeSizeLabel)}
                </p>
              )}
              {!taskRunning && prepareTargetHint && (
                <p className="col-span-full border-t border-neutral-200/80 pt-2 leading-relaxed text-neutral-700 dark:border-neutral-700/80 dark:text-neutral-300">
                  {prepareTargetHint}
                </p>
              )}
            </div>
          )}

          {taskRunning && (
            <div className="mt-3 rounded-lg border border-neutral-200 bg-neutral-50 p-3 text-xs dark:border-neutral-700 dark:bg-neutral-800/50">
              <div className="flex items-center justify-between gap-2">
                <span className="font-medium">{taskStageLabel()}</span>
                <div className="flex items-center gap-2">
                  {task?.totalBytes ? (
                    <span className="tabular-nums text-neutral-500">
                      {formatBytes(task.doneBytes)} / {formatBytes(task.totalBytes)}
                      {progressPct !== null ? ` (${progressPct}%)` : ""}
                    </span>
                  ) : null}
                  <button
                    type="button"
                    onClick={() => usePodcast.getState().cancelSpeechTask()}
                    className="rounded border border-neutral-300 px-2 py-0.5 text-[11px] hover:bg-neutral-200 dark:border-neutral-600 dark:hover:bg-neutral-700"
                  >
                    {m.cancel()}
                  </button>
                </div>
              </div>
              {progressPct !== null && (
                <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700">
                  <div
                    className="h-full rounded-full bg-[var(--accent)] transition-all"
                    style={{ width: `${progressPct}%` }}
                  />
                </div>
              )}
            </div>
          )}

          {!taskRunning && task?.stage === "failed" && task.error && (
            <div role="alert" className="mt-2 flex flex-wrap items-center justify-between gap-2 text-xs text-red-600 dark:text-red-400">
              <span className="min-w-44 flex-1">{errorText(task.error)}</span>
              {task.kind && (
                <button
                  type="button"
                  disabled={busy || !platformSupported}
                  onClick={retryFailedTask}
                  className="shrink-0 rounded-md border border-red-400/50 px-2.5 py-0.5 text-xs font-medium text-red-700 hover:bg-red-50 disabled:opacity-40 dark:border-red-500/40 dark:text-red-300 dark:hover:bg-red-950/40"
                >
                  {m.subtitleRetry()}
                </button>
              )}
            </div>
          )}
        </div>

        {/* Speech Models */}
        <div className="px-4 py-3">
          <div className="text-sm font-medium">{m.subtitleModelsTitle()}</div>
          <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
            {m.subtitleModelsHint()}
          </p>
          <div className="mt-3 space-y-2">
            {models.map((model) => {
              const active = value.subtitleModel === model.id;
              const installing =
                taskRunning &&
                (task?.kind === "model-install" || task?.kind === "prepare") &&
                task.modelId === model.id;
              return (
                <div
                  key={model.id}
                  className={`flex flex-wrap items-center justify-between gap-3 rounded-xl border px-3 py-2.5 text-xs ${
                    active
                      ? "border-[var(--accent)]/60 bg-[var(--accent)]/5"
                      : "border-neutral-200 dark:border-neutral-800"
                  }`}
                >
                  <div className="min-w-44 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-xs font-semibold">{model.id}</span>
                      <span className="tabular-nums text-neutral-500">{formatBytes(model.bytes)}</span>
                      {active && (
                        <span className="rounded-full bg-[var(--accent)]/15 px-2 py-0.5 text-[10px] font-medium text-[var(--accent)]">
                          {m.subtitleModelActive()}
                        </span>
                      )}
                      <StatusBadge
                        ok={model.present}
                        label={model.present ? m.subtitleModelInstalled() : m.subtitleModelNotInstalled()}
                      />
                    </div>
                    <p className="mt-1 text-neutral-500 dark:text-neutral-400">{modelDescription(model.id)}</p>
                    <div className="mt-1 flex items-center gap-2 text-[11px] text-neutral-400">
                      <span>{m.subtitleLicense()}: {model.license}</span>
                      {model.licenseUrl && (
                        <button
                          type="button"
                          onClick={() => void Service.openHomepage(model.licenseUrl).catch(() => {})}
                          className="text-[var(--accent)] hover:underline"
                        >
                          ↗
                        </button>
                      )}
                      {model.present && verifiedId === model.id && (
                        <span className="text-emerald-600 dark:text-emerald-400">{m.subtitleModelVerified()}</span>
                      )}
                    </div>
                  </div>
                  <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                    {!active && (
                      <button
                        type="button"
                        disabled={transcribing}
                        onClick={() => void update({ subtitleModel: model.id })}
                        className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
                      >
                        {m.subtitleModelUse()}
                      </button>
                    )}
                    {installing ? (
                      <button
                        type="button"
                        onClick={() => usePodcast.getState().cancelSpeechTask()}
                        className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                      >
                        {m.cancel()}
                      </button>
                    ) : !model.present ? (
                      <button
                        type="button"
                        disabled={busy || !platformSupported}
                        onClick={() => void usePodcast.getState().installSpeechModel(model.id)}
                        className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white disabled:opacity-40"
                      >
                        {m.subtitleModelInstall()}
                      </button>
                    ) : (
                      <>
                        <button
                          type="button"
                          disabled={busy || verifyingId === model.id}
                          onClick={async () => {
                            setVerifyingId(model.id);
                            setVerifiedId("");
                            const ok = await usePodcast.getState().verifySpeechModel(model.id);
                            setVerifyingId("");
                            if (ok) setVerifiedId(model.id);
                          }}
                          className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
                        >
                          {m.subtitleModelVerify()}
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => {
                            setVerifiedId("");
                            void usePodcast.getState().removeSpeechModel(model.id);
                          }}
                          className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs text-red-600 hover:bg-red-50 disabled:opacity-40 dark:border-neutral-700 dark:text-red-400 dark:hover:bg-red-950/40"
                        >
                          {m.subtitleModelRemove()}
                        </button>
                      </>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        </div>

        {/* Subtitle Display: Font Size & Font Family */}
        <SettingsRow label={m.subtitleFontSize()} hint={m.subtitleFontSizeHint()}>
          <div className="flex items-center gap-2">
            <button
              type="button"
              aria-label={m.subtitleFontSizeDecrease()}
              disabled={clampSubtitleFontSize(value.subtitleFontSize) <= SUBTITLE_FONT_SIZE_MIN}
              onClick={() =>
                void update({
                  subtitleFontSize: Math.max(
                    SUBTITLE_FONT_SIZE_MIN,
                    clampSubtitleFontSize(value.subtitleFontSize) - 1,
                  ),
                })
              }
              className={`${settingsControl} px-2 py-1 text-xs`}
            >
              A-
            </button>
            <input
              type="range"
              aria-label={m.subtitleFontSize()}
              min={SUBTITLE_FONT_SIZE_MIN}
              max={SUBTITLE_FONT_SIZE_MAX}
              step={1}
              value={clampSubtitleFontSize(value.subtitleFontSize)}
              onChange={(e) => void update({ subtitleFontSize: Number(e.target.value) })}
              className="h-1.5 w-24 cursor-pointer accent-[var(--accent)]"
            />
            <button
              type="button"
              aria-label={m.subtitleFontSizeIncrease()}
              disabled={clampSubtitleFontSize(value.subtitleFontSize) >= SUBTITLE_FONT_SIZE_MAX}
              onClick={() =>
                void update({
                  subtitleFontSize: Math.min(
                    SUBTITLE_FONT_SIZE_MAX,
                    clampSubtitleFontSize(value.subtitleFontSize) + 1,
                  ),
                })
              }
              className={`${settingsControl} px-2 py-1 text-xs`}
            >
              A+
            </button>
            <span className="w-10 text-right text-xs font-medium tabular-nums text-neutral-600 dark:text-neutral-300">
              {clampSubtitleFontSize(value.subtitleFontSize)}px
            </span>
          </div>
        </SettingsRow>

        <SettingsRow label={m.subtitleFontFamily()} hint={m.subtitleFontFamilyHint()}>
          <select
            aria-label={m.subtitleFontFamily()}
            className={settingsControl}
            value={normalizeSubtitleFontFamily(value.subtitleFontFamily)}
            onChange={(e) => void update({ subtitleFontFamily: e.target.value })}
          >
            <option value="system">{m.subtitleFontSystem()}</option>
            <option value="serif">{m.subtitleFontSerif()}</option>
            <option value="mono">{m.subtitleFontMono()}</option>
          </select>
        </SettingsRow>

        <div className="px-4 py-3">
          <div className="text-[11px] font-medium text-neutral-500 dark:text-neutral-400">
            {m.subtitleFontPreviewLabel()}
          </div>
          <div className="mt-1.5 rounded-lg border border-neutral-200 bg-neutral-100/80 px-3 py-2.5 text-center dark:border-neutral-800 dark:bg-neutral-950/70">
            <p
              data-testid="subtitle-style-preview"
              style={subtitleTextStyle(value.subtitleFontSize, value.subtitleFontFamily, "bar")}
              className="font-medium leading-snug text-neutral-900 dark:text-neutral-100"
            >
              {m.subtitleFontPreviewSample()}
            </p>
          </div>
        </div>

        {/* SenseVoice Word-level Highlight */}
        <SettingsRow label={m.subtitleWordHighlight()} hint={m.subtitleWordHighlightHint()}>
          <input
            type="checkbox"
            aria-label={m.subtitleWordHighlight()}
            checked={Boolean(value.subtitleWordHighlight)}
            onChange={(e) => void update({ subtitleWordHighlight: e.target.checked })}
            className="h-4 w-4 cursor-pointer accent-[var(--accent)]"
          />
        </SettingsRow>

        {/* Language */}
        <SettingsRow label={m.subtitleLanguage()} hint={m.subtitleLanguageHint()}>
          <select
            aria-label={m.subtitleLanguage()}
            className={settingsControl}
            disabled={isQwen3}
            value={isQwen3 ? "auto" : value.subtitleLanguage}
            onChange={(e) => void update({ subtitleLanguage: e.target.value })}
          >
            <option value="auto">{m.subtitleLangAuto()}</option>
            <option value="zh">{m.subtitleLangZh()}</option>
            <option value="yue">{m.subtitleLangYue()}</option>
            <option value="en">{m.subtitleLangEn()}</option>
            <option value="ja">{m.subtitleLangJa()}</option>
            <option value="ko">{m.subtitleLangKo()}</option>
          </select>
        </SettingsRow>

        {/* CPU Threads */}
        <SettingsRow label={m.subtitleThreads()} hint={m.subtitleThreadsHint()}>
          <form
            onSubmit={async (e) => {
              e.preventDefault();
              const input = e.currentTarget.elements.namedItem("subtitleThreads") as HTMLInputElement;
              if (!input.reportValidity()) return;
              await update({ subtitleThreads: Number(input.value) });
              if (useSettings.getState().error) setThreadsReset((n) => n + 1);
            }}
          >
            <input
              key={`${value.subtitleThreads}-${threadsReset}`}
              name="subtitleThreads"
              type="number"
              required
              min={0}
              max={32}
              step={1}
              aria-label={m.subtitleThreads()}
              defaultValue={value.subtitleThreads}
              className={`${settingsControl} w-20`}
            />
            <button type="submit" className={`${settingsControl} ml-2`}>
              {m.apply()}
            </button>
          </form>
        </SettingsRow>

        {/* Max VAD Segment */}
        <SettingsRow label={m.subtitleMaxSegmentSecs()} hint={m.subtitleMaxSegmentSecsHint()}>
          <form
            onSubmit={async (e) => {
              e.preventDefault();
              const input = e.currentTarget.elements.namedItem("subtitleMaxSegmentSecs") as HTMLInputElement;
              if (!input.reportValidity()) return;
              await update({ subtitleMaxSegmentSecs: Number(input.value) });
              if (useSettings.getState().error) setSegReset((n) => n + 1);
            }}
          >
            <input
              key={`${value.subtitleMaxSegmentSecs}-${segReset}`}
              name="subtitleMaxSegmentSecs"
              type="number"
              required
              min={2}
              max={8}
              step={1}
              aria-label={m.subtitleMaxSegmentSecs()}
              defaultValue={value.subtitleMaxSegmentSecs}
              className={`${settingsControl} w-20`}
            />
            <button type="submit" className={`${settingsControl} ml-2`}>
              {m.apply()}
            </button>
          </form>
        </SettingsRow>

        {/* VAD Detection Sensitivity */}
        <SettingsRow label={m.subtitleVADProfile()} hint={m.subtitleVADProfileHint()}>
          <select
            aria-label={m.subtitleVADProfile()}
            className={settingsControl}
            disabled={!vadProfileActive}
            value={vadProfileActive ? value.subtitleVADProfile : "standard"}
            onChange={(e) => void update({ subtitleVADProfile: e.target.value })}
          >
            <option value="high-recall">{m.subtitleVADProfileHighRecall()}</option>
            <option value="standard">{m.subtitleVADProfileStandard()}</option>
          </select>
        </SettingsRow>

        {/* Collapsible Advanced Paths & Mirror */}
        <details ref={advancedRef} className="px-4 py-3 text-sm">
          <summary className="cursor-pointer select-none font-medium text-neutral-600 dark:text-neutral-300">
            {m.subtitleAdvanced()}
          </summary>
          <div className="mt-3 space-y-4">
            <div>
              <div className="text-xs font-medium">{m.subtitleModelMirror()}</div>
              <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{m.subtitleModelMirrorHint()}</p>
              <form
                className="mt-2 flex gap-2"
                onSubmit={async (e) => {
                  e.preventDefault();
                  const input = e.currentTarget.elements.namedItem("subtitleModelMirror") as HTMLInputElement;
                  await update({ subtitleModelMirror: input.value.trim() });
                  if (useSettings.getState().error) setMirrorReset((n) => n + 1);
                }}
              >
                <input
                  key={`${value.subtitleModelMirror}-${mirrorReset}`}
                  name="subtitleModelMirror"
                  type="url"
                  placeholder="https://mirror.example.com/radio-models/"
                  aria-label={m.subtitleModelMirror()}
                  defaultValue={value.subtitleModelMirror}
                  className={`${settingsControl} min-w-0 flex-1`}
                />
                <button type="submit" className={settingsControl}>
                  {m.apply()}
                </button>
              </form>
            </div>

            <form
              className="space-y-3"
              onSubmit={async (e) => {
                e.preventDefault();
                const ffIn = e.currentTarget.elements.namedItem("subtitleFfmpegPath") as HTMLInputElement;
                await update({
                  subtitleFfmpegPath: ffIn.value.trim() || "ffmpeg",
                });
                if (useSettings.getState().error) setPathsReset((n) => n + 1);
              }}
            >
              <p className="text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
                {m.subtitleToolPathsHint()}
              </p>
              <div className="min-w-0">
                <label className="block">
                  <span className="text-xs font-medium">{m.subtitleFfmpegPath()}</span>
                  <div className="mt-1 flex gap-2">
                    <input
                      ref={ffmpegInputRef}
                      key={`ff-${value.subtitleFfmpegPath}-${pathsReset}`}
                      name="subtitleFfmpegPath"
                      type="text"
                      defaultValue={value.subtitleFfmpegPath}
                      className={`${settingsControl} min-w-0 flex-1`}
                    />
                    <button type="submit" className={settingsControl}>
                      {m.apply()}
                    </button>
                  </div>
                </label>
                {doctor?.ffmpegOk && doctor.ffmpegDetail && (
                  <p className="mt-1 break-all font-mono text-[11px] text-neutral-500 dark:text-neutral-400">
                    {m.subtitleDetectedTool(doctor.ffmpegDetail)}
                  </p>
                )}
              </div>
            </form>
          </div>
        </details>

        {/* Desktop Caption Overlay & Zen Mode */}
        <div className="px-4 py-3 space-y-3">
          <div>
            <div className="text-sm font-medium">{m.desktopCaptionsSettingsTitle()}</div>
            <p className="mt-0.5 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
              {m.desktopCaptionsSettingsHint()}
            </p>
          </div>

          {/* Live overlay preview */}
          <div
            className="flex flex-col items-center justify-center rounded-xl px-4 py-3 text-center text-white"
            style={{
              opacity: (value.captionOverlayOpacity ?? 90) / 100,
              backgroundColor:
                value.captionOverlayBackground === "solid"
                  ? "rgb(15, 17, 21)"
                  : value.captionOverlayBackground === "none"
                    ? "rgba(15, 17, 21, 0.25)"
                    : "rgba(15, 17, 21, 0.72)",
            }}
          >
            <p
              style={{ fontSize: `${Math.min(36, value.captionOverlayFontSize ?? 28)}px` }}
              className="line-clamp-1 font-semibold leading-snug"
            >
              {m.desktopCaptions()}
            </p>
            {value.captionOverlayLines !== "current" && (
              <p className="mt-0.5 line-clamp-1 text-xs text-white/65">{m.zenMode()}</p>
            )}
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsShow()}</span>
              <input
                type="checkbox"
                checked={Boolean(value.captionOverlayEnabled)}
                onChange={(e) => void update({ captionOverlayEnabled: e.target.checked })}
                className="h-4 w-4 accent-[var(--accent)]"
              />
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsLock()}</span>
              <input
                type="checkbox"
                checked={Boolean(value.captionOverlayLocked)}
                onChange={(e) => void update({ captionOverlayLocked: e.target.checked })}
                className="h-4 w-4 accent-[var(--accent)]"
              />
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsFontSize()} ({value.captionOverlayFontSize ?? 28}px)</span>
              <input
                type="range"
                min={16}
                max={64}
                value={value.captionOverlayFontSize ?? 28}
                onChange={(e) => void update({ captionOverlayFontSize: Number(e.target.value) })}
                className="w-28 accent-[var(--accent)]"
              />
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsOpacity()} ({value.captionOverlayOpacity ?? 90}%)</span>
              <input
                type="range"
                min={20}
                max={100}
                value={value.captionOverlayOpacity ?? 90}
                onChange={(e) => void update({ captionOverlayOpacity: Number(e.target.value) })}
                className="w-28 accent-[var(--accent)]"
              />
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsBackground()}</span>
              <select
                value={value.captionOverlayBackground ?? "translucent"}
                onChange={(e) => void update({ captionOverlayBackground: e.target.value })}
                className={settingsControl}
              >
                <option value="none">{m.desktopCaptionsBackgroundNone()}</option>
                <option value="translucent">{m.desktopCaptionsBackgroundTranslucent()}</option>
                <option value="solid">{m.desktopCaptionsBackgroundSolid()}</option>
              </select>
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsLines()}</span>
              <select
                value={value.captionOverlayLines ?? "currentNext"}
                onChange={(e) => void update({ captionOverlayLines: e.target.value })}
                className={settingsControl}
              >
                <option value="current">{m.desktopCaptionsLinesCurrent()}</option>
                <option value="currentNext">{m.desktopCaptionsLinesCurrentNext()}</option>
                <option value="prevCurrent">{m.desktopCaptionsLinesPrevCurrent()}</option>
              </select>
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.zenKeepAwake()}</span>
              <input
                type="checkbox"
                checked={Boolean(value.zenKeepAwake)}
                onChange={(e) => void update({ zenKeepAwake: e.target.checked })}
                className="h-4 w-4 accent-[var(--accent)]"
              />
            </label>
          </div>

          <form
            className="grid grid-cols-1 gap-2 sm:grid-cols-2"
            onSubmit={(e) => {
              e.preventDefault();
              const form = e.currentTarget;
              const toggleVal = (form.elements.namedItem("overlayToggleShortcut") as HTMLInputElement).value.trim();
              const lockVal = (form.elements.namedItem("overlayLockShortcut") as HTMLInputElement).value.trim();
              void update({
                captionOverlayToggleShortcut: toggleVal,
                captionOverlayLockShortcut: lockVal,
              });
            }}
          >
            <label className="block text-xs">
              <span className="font-medium">{m.desktopCaptionsToggleShortcut()}</span>
              <input
                key={`ot-${value.captionOverlayToggleShortcut}`}
                name="overlayToggleShortcut"
                type="text"
                defaultValue={value.captionOverlayToggleShortcut}
                placeholder={m.desktopCaptionsShortcutPlaceholder()}
                className={`${settingsControl} mt-1 w-full`}
              />
            </label>
            <label className="block text-xs">
              <span className="font-medium">{m.desktopCaptionsLockShortcut()}</span>
              <div className="mt-1 flex gap-2">
                <input
                  key={`ol-${value.captionOverlayLockShortcut}`}
                  name="overlayLockShortcut"
                  type="text"
                  defaultValue={value.captionOverlayLockShortcut}
                  placeholder={m.desktopCaptionsShortcutPlaceholder()}
                  className={`${settingsControl} min-w-0 flex-1`}
                />
                <button type="submit" className={settingsControl}>
                  {m.apply()}
                </button>
              </div>
            </label>
          </form>
        </div>

        {/* Offline Bilingual Subtitle Translation */}
        <div id="translation-settings" className="px-4 py-3 space-y-3">
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div>
              <div className="text-sm font-medium">{m.translationSectionTitle()}</div>
              <p className="mt-0.5 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
                {m.translationSectionHint()}
              </p>
            </div>
            <button
              type="button"
              disabled={translateDoctorLoading}
              onClick={() => void usePodcast.getState().refreshTranslateStatus()}
              className={settingsControl}
            >
              {m.refresh()}
            </button>
          </div>

          {translateDoctor && (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-neutral-100/80 px-3 py-2 text-xs dark:bg-neutral-800/60">
              <span className="text-neutral-500 dark:text-neutral-400">{m.translationWorkerStatus()}</span>
              <StatusBadge
                ok={translateDoctor.workerOk}
                label={
                  translateDoctor.workerOk
                    ? `${m.subtitleReady()} (${translateDoctor.workerBackend || "scalar"})`
                    : m.translationStatusMissingWorker()
                }
                title={translateDoctor.workerDetail}
              />
            </div>
          )}

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.translationMode()}</span>
              <select
                aria-label={m.translationMode()}
                value={value.subtitleTranslationMode || "off"}
                onChange={(e) => void update({ subtitleTranslationMode: e.target.value })}
                className={settingsControl}
              >
                <option value="off">{m.translationModeOff()}</option>
                <option value="bilingual">{m.translationModeBilingual()}</option>
                <option value="translated">{m.translationModeTranslated()}</option>
              </select>
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.translationDirection()}</span>
              <select
                aria-label={m.translationDirection()}
                value={value.subtitleTranslationDirection || "auto"}
                onChange={(e) => void update({ subtitleTranslationDirection: e.target.value })}
                className={settingsControl}
              >
                <option value="auto">{m.translationDirAuto()}</option>
                <option value="en-zh">{m.translationDirEnZh()}</option>
                <option value="zh-en">{m.translationDirZhEn()}</option>
              </select>
            </label>
          </div>

          <div>
            <div className="text-xs font-medium">{m.translationModelsTitle()}</div>
            <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{m.translationModelsHint()}</p>
            <div className="mt-2 space-y-2">
              {translateModels.map((pack) => {
                const trBusy = Boolean(translateTask?.running);
                const installing = trBusy && translateTask?.packId === pack.id;
                const trPct =
                  installing && translateTask?.totalBytes
                    ? Math.min(100, Math.round(((translateTask.doneBytes ?? 0) / translateTask.totalBytes) * 100))
                    : null;
                const packTitle =
                  pack.id === "en-zh"
                    ? m.translationPackEnZh()
                    : pack.id === "zh-en"
                      ? m.translationPackZhEn()
                      : pack.id;
                return (
                  <div
                    key={pack.id}
                    className="rounded-xl border border-neutral-200 px-3 py-2.5 text-xs dark:border-neutral-800"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <div className="min-w-44 flex-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="font-mono font-semibold">{pack.id}</span>
                          <span className="tabular-nums text-neutral-500">
                            {formatBytes(pack.downloadBytes)} → {formatBytes(pack.installedBytes)}
                          </span>
                          <StatusBadge
                            ok={pack.present}
                            label={pack.present ? m.subtitleModelInstalled() : m.subtitleModelNotInstalled()}
                          />
                        </div>
                        <p className="mt-1 text-neutral-500 dark:text-neutral-400">{packTitle}</p>
                        <div className="mt-1 flex items-center gap-2 text-[11px] text-neutral-400">
                          <span>
                            {m.subtitleLicense()}: {pack.license}
                          </span>
                          {pack.licenseUrl && (
                            <button
                              type="button"
                              onClick={() => void Service.openHomepage(pack.licenseUrl).catch(() => {})}
                              className="text-[var(--accent)] hover:underline"
                            >
                              ↗
                            </button>
                          )}
                          {pack.present && verifiedTrId === pack.id && (
                            <span className="text-emerald-600 dark:text-emerald-400">{m.subtitleModelVerified()}</span>
                          )}
                        </div>
                      </div>
                      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                        {installing ? (
                          <button
                            type="button"
                            onClick={() => usePodcast.getState().cancelTranslateTask()}
                            className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                          >
                            {m.cancel()}
                          </button>
                        ) : !pack.present ? (
                          <button
                            type="button"
                            disabled={trBusy}
                            onClick={() => void usePodcast.getState().installTranslateModel(pack.id)}
                            className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white disabled:opacity-40"
                          >
                            {m.subtitleModelInstall()}
                          </button>
                        ) : (
                          <>
                            <button
                              type="button"
                              disabled={trBusy || verifyingTrId === pack.id}
                              onClick={async () => {
                                setVerifyingTrId(pack.id);
                                setVerifiedTrId("");
                                const ok = await usePodcast.getState().verifyTranslateModel(pack.id);
                                setVerifyingTrId("");
                                if (ok) setVerifiedTrId(pack.id);
                              }}
                              className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
                            >
                              {m.subtitleModelVerify()}
                            </button>
                            <button
                              type="button"
                              disabled={trBusy}
                              onClick={() => {
                                setVerifiedTrId("");
                                void usePodcast.getState().removeTranslateModel(pack.id);
                              }}
                              className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs text-red-600 hover:bg-red-50 disabled:opacity-40 dark:border-neutral-700 dark:text-red-400 dark:hover:bg-red-950/40"
                            >
                              {m.subtitleModelRemove()}
                            </button>
                          </>
                        )}
                      </div>
                    </div>
                    {installing && (
                      <div className="mt-2">
                        <div className="flex items-center justify-between text-[11px] text-neutral-500">
                          <span>
                            {translateTask?.file
                              ? m.subtitleDownloadingFile(translateTask.file)
                              : translateTask?.stage === "verify"
                                ? m.subtitleVerifying()
                                : m.loading()}
                          </span>
                          {trPct !== null && <span className="tabular-nums">{trPct}%</span>}
                        </div>
                        {trPct !== null && (
                          <div className="mt-1 h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700">
                            <div
                              className="h-full rounded-full bg-[var(--accent)] transition-all"
                              style={{ width: `${trPct}%` }}
                            />
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
            {!translateTask?.running && translateTask?.stage === "failed" && translateTask.error && (
              <p role="alert" className="mt-2 text-xs text-red-600 dark:text-red-400">
                {errorText(translateTask.error)}
              </p>
            )}
          </div>

          <div>
            <div className="text-xs font-medium">{m.translationModelMirror()}</div>
            <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{m.translationModelMirrorHint()}</p>
            <form
              className="mt-1.5 flex gap-2"
              onSubmit={async (e) => {
                e.preventDefault();
                const input = e.currentTarget.elements.namedItem("translationModelMirror") as HTMLInputElement;
                await update({ translationModelMirror: input.value.trim() });
                if (useSettings.getState().error) setTrMirrorReset((n) => n + 1);
              }}
            >
              <input
                key={`${value.translationModelMirror}-${trMirrorReset}`}
                name="translationModelMirror"
                type="url"
                placeholder="https://hf-mirror.com/XXNEO/firefox-translations-models-v2/resolve/cefc51395452c9040c64ac25a9f0e31a2a8719ed/"
                aria-label={m.translationModelMirror()}
                defaultValue={value.translationModelMirror}
                className={`${settingsControl} min-w-0 flex-1`}
              />
              <button type="submit" className={settingsControl}>
                {m.apply()}
              </button>
            </form>
          </div>
        </div>
      </SettingsGroup>

      <SettingsGroup title={m.liveSubtitleGroup()}>
        <SettingsRow label={m.liveSubtitleEnable()} hint={m.liveSubtitleEnableHint()}>
          <input
            type="checkbox"
            aria-label={m.liveSubtitleEnable()}
            checked={value.liveSubtitleEnabled}
            onChange={(e) => void useRadio.getState().setLiveSubtitleEnabled(e.target.checked)}
            className="h-4 w-4 accent-[var(--accent)]"
          />
        </SettingsRow>
        <SettingsRow label={m.liveSubtitleDelay()} hint={m.liveSubtitleDelayHint()}>
          <select
            aria-label={m.liveSubtitleDelay()}
            value={value.liveSubtitleDelaySecs}
            onChange={(e) => void update({ liveSubtitleDelaySecs: Number(e.target.value) })}
            className={settingsControl}
          >
            {[4, 6, 8, 10, 12, 15, 20].map((secs) => (
              <option key={secs} value={secs}>
                {m.liveSubtitleSeconds(String(secs))}
              </option>
            ))}
          </select>
        </SettingsRow>
        <SettingsRow label={m.liveSubtitlePauseBuffer()} hint={m.liveSubtitlePauseBufferHint()}>
          <select
            aria-label={m.liveSubtitlePauseBuffer()}
            value={value.liveSubtitlePauseBufferSecs}
            onChange={(e) => void update({ liveSubtitlePauseBufferSecs: Number(e.target.value) })}
            className={settingsControl}
          >
            {[15, 30, 60, 90, 120].map((secs) => (
              <option key={secs} value={secs}>
                {m.liveSubtitleSeconds(String(secs))}
              </option>
            ))}
          </select>
        </SettingsRow>
        <SettingsRow label={m.liveSubtitleModel()}>
          <select
            aria-label={m.liveSubtitleModel()}
            value={value.liveSubtitleModel}
            onChange={(e) => void update({ liveSubtitleModel: e.target.value })}
            className={settingsControl}
          >
            <option value="">{m.liveSubtitleModelFollow()}</option>
            {models.map((item) => (
              <option key={item.id} value={item.id}>
                {modelDescription(item.id)}
              </option>
            ))}
          </select>
        </SettingsRow>
        {(value.liveSubtitleModel === "qwen3-asr-0.6b-int8" ||
          (!value.liveSubtitleModel && isQwen3)) && (
          <div className="px-4 pb-3">
            <p className="rounded-lg bg-amber-500/12 px-3 py-2 text-xs text-amber-800 dark:text-amber-300">
              {m.liveSubtitleSlowModelWarn()}
            </p>
          </div>
        )}
      </SettingsGroup>
    </div>
  );
}
