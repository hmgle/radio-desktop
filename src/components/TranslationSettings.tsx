import { useEffect, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { useSettings } from "../settings";
import { usePodcast } from "../stores/podcast";
import { formatBytes } from "./podcast/format";
import { SettingInputForm, SettingsGroup, settingsControl } from "./SettingsPage";
import { CLS } from "./shared";
import { ModelPackCard, StatusBadge } from "./SubtitleSettings";

export function TranslationSettings() {
  const value = useSettings(
    useShallow((s) => ({
      subtitleTranslationMode: s.value.subtitleTranslationMode,
      subtitleTranslationDirection: s.value.subtitleTranslationDirection,
      translationModelMirror: s.value.translationModelMirror,
    })),
  );
  const update = (patch: Parameters<ReturnType<typeof useSettings.getState>["update"]>[0]) => useSettings.getState().update(patch);
  const { translateDoctor, translateDoctorLoading, translateModels, translateTask } = usePodcast(
    useShallow((s) => ({
      translateDoctor: s.translateDoctor,
      translateDoctorLoading: s.translateDoctorLoading,
      translateModels: s.translateModels,
      translateTask: s.translateTask,
    })),
  );

  const [verifiedTrId, setVerifiedTrId] = useState("");
  const [verifyingTrId, setVerifyingTrId] = useState("");

  useEffect(() => {
    void usePodcast.getState().refreshTranslateStatus();
  }, [value.translationModelMirror]);

  return (
    <SettingsGroup id="translation-settings" title={m.translationSectionTitle()}>
      <div className="space-y-3 px-4 py-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div>
            <div className="text-sm font-medium">{m.translationSectionTitle()}</div>
            <p className="mt-0.5 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{m.translationSectionHint()}</p>
          </div>
          <button type="button" disabled={translateDoctorLoading} onClick={() => void usePodcast.getState().refreshTranslateStatus()} className={settingsControl}>{m.refresh()}</button>
        </div>
        {translateDoctor && (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-neutral-100/80 px-3 py-2 text-xs dark:bg-neutral-800/60">
            <span className="text-neutral-500 dark:text-neutral-400">{m.translationWorkerStatus()}</span>
            <StatusBadge ok={translateDoctor.workerOk} label={translateDoctor.workerOk ? `${m.subtitleReady()} (${translateDoctor.workerBackend || "scalar"})` : m.translationStatusMissingWorker()} title={translateDoctor.workerDetail} />
          </div>
        )}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="flex items-center justify-between gap-2 text-xs">
            <span>{m.translationMode()}</span>
            <select aria-label={m.translationMode()} value={value.subtitleTranslationMode || "off"} onChange={(e) => void update({ subtitleTranslationMode: e.target.value })} className={settingsControl}>
              <option value="off">{m.translationModeOff()}</option>
              <option value="bilingual">{m.translationModeBilingual()}</option>
              <option value="translated">{m.translationModeTranslated()}</option>
            </select>
          </label>
          <label className="flex items-center justify-between gap-2 text-xs">
            <span>{m.translationDirection()}</span>
            <select aria-label={m.translationDirection()} value={value.subtitleTranslationDirection || "auto"} onChange={(e) => void update({ subtitleTranslationDirection: e.target.value })} className={settingsControl}>
              <option value="auto">{m.translationDirAuto()}</option>
              <option value="en-zh">{m.translationDirEnZh()}</option>
              <option value="zh-en">{m.translationDirZhEn()}</option>
            </select>
          </label>
        </div>
        <div>
          <div className="text-xs font-medium">{m.translationModelsTitle()}</div>
          <p className={`mt-0.5 ${CLS.muted}`}>{m.translationModelsHint()}</p>
          <div className="mt-2 space-y-2">
            {translateModels.map((pack) => {
              const trBusy = Boolean(translateTask?.running), installing = trBusy && translateTask?.packId === pack.id;
              const trPct = installing && translateTask?.totalBytes ? Math.min(100, Math.round(((translateTask.doneBytes ?? 0) / translateTask.totalBytes) * 100)) : null;
              return (
                <ModelPackCard
                  key={pack.id} id={pack.id} sizeLabel={`${formatBytes(pack.downloadBytes)} → ${formatBytes(pack.installedBytes)}`}
                  description={pack.id === "en-zh" ? m.translationPackEnZh() : pack.id === "zh-en" ? m.translationPackZhEn() : pack.id}
                  license={pack.license} licenseUrl={pack.licenseUrl} present={pack.present}
                  verified={verifiedTrId === pack.id} verifying={verifyingTrId === pack.id}
                  installing={installing} installDisabled={trBusy} actionBusy={trBusy}
                  onInstall={() => void usePodcast.getState().installTranslateModel(pack.id)}
                  onCancel={() => usePodcast.getState().cancelTranslateTask()}
                  onVerify={async () => { setVerifyingTrId(pack.id); setVerifiedTrId(""); const ok = await usePodcast.getState().verifyTranslateModel(pack.id); setVerifyingTrId(""); if (ok) setVerifiedTrId(pack.id); }}
                  onRemove={() => { setVerifiedTrId(""); void usePodcast.getState().removeTranslateModel(pack.id); }}
                  progressLabel={installing ? (translateTask?.file ? m.subtitleDownloadingFile(translateTask.file) : translateTask?.stage === "verify" ? m.subtitleVerifying() : m.loading()) : undefined}
                  progressPct={trPct}
                />
              );
            })}
          </div>
          {!translateTask?.running && translateTask?.stage === "failed" && translateTask.error && <p role="alert" className="mt-2 text-xs text-red-600 dark:text-red-400">{errorText(translateTask.error)}</p>}
        </div>
        <div>
          <div className="text-xs font-medium">{m.translationModelMirror()}</div>
          <p className={`mt-0.5 ${CLS.muted}`}>{m.translationModelMirrorHint()}</p>
          <SettingInputForm name="translationModelMirror" type="url" placeholder="https://hf-mirror.com/XXNEO/firefox-translations-models-v2/resolve/cefc51395452c9040c64ac25a9f0e31a2a8719ed/" ariaLabel={m.translationModelMirror()} defaultValue={value.translationModelMirror} formClassName="mt-1.5 flex gap-2" inputClassName="min-w-0 flex-1" onSubmitValue={(v) => update({ translationModelMirror: v.trim() })} />
        </div>
      </div>
    </SettingsGroup>
  );
}
