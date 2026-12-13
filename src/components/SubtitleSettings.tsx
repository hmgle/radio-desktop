import { useEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { useSettings } from "../settings";
import { usePodcast } from "../stores/podcast";
import { formatBytes } from "./podcast/format";
import { SettingsGroup, SettingsRow, settingsControl } from "./SettingsPage";

function modelDescription(id: string): string {
  switch (id) {
    case "sensevoice-small-int8":
      return m.subtitleModelDefault();
    case "sensevoice-small-yue-int8":
      return m.subtitleModelYue();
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

function StatusBadge({ ok, label, title }: { ok: boolean; label: string; title?: string }) {
  return (
    <span
      title={title || undefined}
      className={`inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium ${
        ok
          ? "bg-emerald-500/15 text-emerald-700 dark:text-emerald-400"
          : "bg-amber-500/15 text-amber-700 dark:text-amber-400"
      }`}
    >
      <span aria-hidden="true">{ok ? "✓" : "!"}</span>
      {label}
    </span>
  );
}

export function SubtitleSettings() {
  const { value, update } = useSettings();
  const { doctor, doctorLoading, models, task, subtitleJob } = usePodcast(
    useShallow((s) => ({
      doctor: s.speechDoctor,
      doctorLoading: s.speechDoctorLoading,
      models: s.speechModels,
      task: s.speechTask,
      subtitleJob: s.subtitleJob,
    })),
  );

  const [threadsReset, setThreadsReset] = useState(0);
  const [segReset, setSegReset] = useState(0);
  const [mirrorReset, setMirrorReset] = useState(0);
  const [pathsReset, setPathsReset] = useState(0);
  const [verifiedId, setVerifiedId] = useState("");
  const [verifyingId, setVerifyingId] = useState("");
  const advancedRef = useRef<HTMLDetailsElement>(null);
  const uvInputRef = useRef<HTMLInputElement>(null);
  const ffmpegInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    void usePodcast.getState().refreshSpeechStatus();
  }, [value.subtitleModel, value.subtitleUvPath, value.subtitleFfmpegPath]);

  const taskRunning = Boolean(task?.running);
  const transcribing = subtitleJob?.status === "loading" || subtitleJob?.status === "generating";
  const busy = taskRunning || transcribing;
  const platformSupported = doctor ? doctor.platformSupported : true;
  const isQwen3 = value.subtitleModel === "qwen3-asr-0.6b-int8";
  const isYueOnly = value.subtitleModel === "sensevoice-small-yue-int8";
  const hasInstalledModel = Boolean(doctor?.modelOk || models.some((item) => item.present));
  const toolCheckFailed = Boolean(doctor && doctor.platformSupported && (!doctor.uvOk || !doctor.ffmpegOk));
  const uvOnlyOptional = Boolean(
    doctor && doctor.platformSupported && doctor.runtimeOk && !doctor.uvOk && doctor.ffmpegOk,
  );
  const uvErrorDetail = doctor && !doctor.uvOk ? diagnosticDetail(doctor.uvDetail) : "";
  const ffmpegErrorDetail = doctor && !doctor.ffmpegOk ? diagnosticDetail(doctor.ffmpegDetail) : "";
  const runtimeBusy = Boolean(
    doctor && !doctor.runtimeOk && /^radio:subtitleBusy\b/.test(doctor.runtimeDetail ?? ""),
  );
  const runtimeUnchecked = Boolean(
    doctor && !doctor.runtimeOk && (doctor.runtimeUnchecked || runtimeBusy),
  );
  const runtimeInlineDetail = runtimeUnchecked ? diagnosticDetail(doctor?.runtimeDetail) : "";
  const showSeparateRuntimeNotice = Boolean(
    doctor &&
      doctor.platformSupported &&
      !doctor.runtimeOk &&
      !runtimeUnchecked &&
      !taskRunning &&
      hasInstalledModel,
  );

  const focusExecutablePaths = () => {
    if (advancedRef.current) {
      advancedRef.current.open = true;
      advancedRef.current.scrollIntoView?.({ behavior: "smooth", block: "nearest" });
    }
    const focusFfmpeg = Boolean(doctor && !doctor.ffmpegOk && (doctor.uvOk || doctor.runtimeOk));
    const target = focusFfmpeg ? ffmpegInputRef.current : uvInputRef.current;
    target?.focus();
  };

  const progressPct =
    taskRunning && task?.totalBytes && task.totalBytes > 0
      ? Math.min(100, Math.round(((task.doneBytes ?? 0) / task.totalBytes) * 100))
      : null;

  const taskStageLabel = () => {
    if (!task) return "";
    if (task.kind === "setup") {
      if (task.stage === "venv") return m.subtitleSetupVenv();
      if (task.stage === "packages") return m.subtitleSetupPackages();
      if (task.stage === "verify") return m.subtitleVerifying();
      return m.subtitleSettingUp();
    }
    if (task.kind === "model-install") {
      if (task.stage === "verifying") return m.subtitleVerifying();
      if (task.file) return m.subtitleDownloadingFile(task.file);
      return m.loading();
    }
    return "";
  };

  return (
    <div id="subtitle-settings">
      <SettingsGroup title={m.subtitleGroup()}>
        {/* Runtime & Environment Diagnostics */}
        <div className="px-4 py-3">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="min-w-40 flex-1">
              <div className="text-sm font-medium">{m.subtitleEnvTitle()}</div>
              <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
                {m.subtitleEnvHint()}
              </p>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {taskRunning && task?.kind === "setup" ? (
                <button
                  type="button"
                  onClick={() => usePodcast.getState().cancelSpeechTask()}
                  className={settingsControl}
                >
                  {m.cancel()}
                </button>
              ) : (
                <button
                  type="button"
                  disabled={busy || runtimeBusy || !platformSupported || (doctor !== null && !doctor.uvOk)}
                  onClick={() => void usePodcast.getState().setupSpeechRuntime()}
                  className="rounded-lg bg-[var(--accent)] px-3 py-2 text-sm font-medium text-white disabled:opacity-40"
                >
                  {doctor?.runtimeOk ? m.subtitleReady() : m.subtitleSetupRuntime()}
                </button>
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
            <div className="mt-3 grid grid-cols-1 gap-2 rounded-lg bg-neutral-100/80 p-3 text-xs sm:grid-cols-2 dark:bg-neutral-800/60">
              <div className="flex items-center justify-between gap-2">
                <span className="text-neutral-500 dark:text-neutral-400">{m.subtitlePlatformStatus()}</span>
                <StatusBadge
                  ok={doctor.platformSupported}
                  label={doctor.platformSupported ? doctor.platform : `${doctor.platform}`}
                />
              </div>
              <div className="min-w-0">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-neutral-500 dark:text-neutral-400">uv</span>
                  <StatusBadge
                    ok={doctor.uvOk}
                    label={doctor.uvOk ? m.subtitleReady() : m.subtitleMissingTool()}
                    title={doctor.uvOk ? doctor.uvDetail : uvErrorDetail}
                  />
                </div>
                {uvErrorDetail && (
                  <p className="mt-1 break-all font-mono text-[11px] leading-snug text-amber-800 dark:text-amber-300">
                    {uvErrorDetail}
                  </p>
                )}
              </div>
              <div className="min-w-0">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-neutral-500 dark:text-neutral-400">FFmpeg</span>
                  <StatusBadge
                    ok={doctor.ffmpegOk}
                    label={doctor.ffmpegOk ? m.subtitleReady() : m.subtitleMissingTool()}
                    title={doctor.ffmpegOk ? doctor.ffmpegDetail : ffmpegErrorDetail}
                  />
                </div>
                {ffmpegErrorDetail && (
                  <p className="mt-1 break-all font-mono text-[11px] leading-snug text-amber-800 dark:text-amber-300">
                    {ffmpegErrorDetail}
                  </p>
                )}
              </div>
              <div className="min-w-0">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-neutral-500 dark:text-neutral-400">Python 3.12 · sherpa-onnx</span>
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
              {!doctor.platformSupported && (
                <p className="col-span-full text-amber-700 dark:text-amber-400">
                  {m.subtitlePlatformUnsupported()}
                </p>
              )}
              {toolCheckFailed && (
                <div
                  className={`col-span-full flex flex-wrap items-center justify-between gap-2 border-t border-neutral-200/80 pt-2 dark:border-neutral-700/80 ${
                    uvOnlyOptional
                      ? "text-neutral-700 dark:text-neutral-300"
                      : "text-amber-800 dark:text-amber-300"
                  }`}
                >
                  <p className="min-w-44 flex-1 leading-relaxed">
                    {uvOnlyOptional ? m.subtitleUvCheckOptionalHint() : m.subtitleMissingToolsHint()}
                  </p>
                  <button
                    type="button"
                    onClick={focusExecutablePaths}
                    className={
                      uvOnlyOptional
                        ? "shrink-0 rounded-md border border-neutral-300 px-2.5 py-1 text-xs font-medium text-neutral-700 hover:bg-neutral-200/70 dark:border-neutral-600 dark:text-neutral-200 dark:hover:bg-neutral-700"
                        : "shrink-0 rounded-md border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-xs font-medium text-amber-900 hover:bg-amber-500/20 dark:text-amber-200"
                    }
                  >
                    {m.subtitleConfigurePaths()}
                  </button>
                </div>
              )}
              {showSeparateRuntimeNotice && (
                <p className="col-span-full border-t border-neutral-200/80 pt-2 leading-relaxed text-neutral-700 dark:border-neutral-700/80 dark:text-neutral-300">
                  {doctor.uvOk ? m.subtitleRuntimeSeparateHint() : m.subtitleRuntimeSeparateNeedsUvHint()}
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
            <p role="alert" className="mt-2 text-xs text-red-600 dark:text-red-400">
              {errorText(task.error)}
            </p>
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
              const installing = taskRunning && task?.kind === "model-install" && task.modelId === model.id;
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
                      {verifiedId === model.id && (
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

        {/* Language */}
        <SettingsRow label={m.subtitleLanguage()} hint={m.subtitleLanguageHint()}>
          <select
            aria-label={m.subtitleLanguage()}
            className={settingsControl}
            disabled={isQwen3 || isYueOnly}
            value={isQwen3 ? "auto" : isYueOnly ? "yue" : value.subtitleLanguage}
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
              className="grid grid-cols-1 gap-3 sm:grid-cols-2"
              onSubmit={async (e) => {
                e.preventDefault();
                const uvIn = e.currentTarget.elements.namedItem("subtitleUvPath") as HTMLInputElement;
                const ffIn = e.currentTarget.elements.namedItem("subtitleFfmpegPath") as HTMLInputElement;
                await update({
                  subtitleUvPath: uvIn.value.trim() || "uv",
                  subtitleFfmpegPath: ffIn.value.trim() || "ffmpeg",
                });
                if (useSettings.getState().error) setPathsReset((n) => n + 1);
              }}
            >
              <p className="text-xs leading-relaxed text-neutral-500 dark:text-neutral-400 sm:col-span-2">
                {m.subtitleToolPathsHint()}
              </p>
              <div className="min-w-0">
                <label className="block">
                  <span className="text-xs font-medium">{m.subtitleUvPath()}</span>
                  <input
                    ref={uvInputRef}
                    key={`uv-${value.subtitleUvPath}-${pathsReset}`}
                    name="subtitleUvPath"
                    type="text"
                    defaultValue={value.subtitleUvPath}
                    className={`${settingsControl} mt-1 w-full`}
                  />
                </label>
                {doctor?.uvOk && doctor.uvDetail && (
                  <p className="mt-1 break-all font-mono text-[11px] text-neutral-500 dark:text-neutral-400">
                    {m.subtitleDetectedTool(doctor.uvDetail)}
                  </p>
                )}
              </div>
              <div className="min-w-0">
                <label className="block">
                  <span className="text-xs font-medium">{m.subtitleFfmpegPath()}</span>
                  <input
                    ref={ffmpegInputRef}
                    key={`ff-${value.subtitleFfmpegPath}-${pathsReset}`}
                    name="subtitleFfmpegPath"
                    type="text"
                    defaultValue={value.subtitleFfmpegPath}
                    className={`${settingsControl} mt-1 w-full`}
                  />
                </label>
                {doctor?.ffmpegOk && doctor.ffmpegDetail && (
                  <p className="mt-1 break-all font-mono text-[11px] text-neutral-500 dark:text-neutral-400">
                    {m.subtitleDetectedTool(doctor.ffmpegDetail)}
                  </p>
                )}
              </div>
              <div className="sm:col-span-2">
                <button type="submit" className={settingsControl}>
                  {m.apply()}
                </button>
              </div>
            </form>
          </div>
        </details>
      </SettingsGroup>
    </div>
  );
}
