import { useEffect, useState } from "react";
import { messages as m } from "../locales";
import { events, Service, type UpdateState } from "../mygo";
import { notifyError } from "../notifications";
import { SettingsGroup, SettingsRow, SettingsSelectRow, settingsControl } from "./SettingsPage";

const initialUpdateState: UpdateState = {
  version: "",
  enabled: false,
  automaticChecks: false,
  automaticDownloads: false,
  lastCheckAt: 0,
  installed: false,
};

function statusHint(state: UpdateState): string {
  if (state.installed) return m.updateInstalledHint();
  if (state.availableVersion) return m.updateAvailableHint(state.availableVersion);
  if (!state.enabled) return m.updateUnavailableHint();
  return state.lastCheckAt > 0 ? m.updateLastChecked(new Date(state.lastCheckAt * 1000)) : m.updateNotChecked();
}

export function UpdateSettings() {
  const [state, setState] = useState<UpdateState>(initialUpdateState);
  const [loaded, setLoaded] = useState(false);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    let active = true;
    const apply = (next: UpdateState) => {
      if (active) {
        setState(next);
        setLoaded(true);
      }
    };
    const off = typeof events.updateStateChanged?.on === "function" ? events.updateStateChanged.on(apply) : undefined;
    if (typeof Service.getUpdateState === "function") {
      void Service.getUpdateState().then(apply).catch(() => active && setLoaded(true));
    } else {
      setLoaded(true);
    }
    return () => {
      active = false;
      off?.();
    };
  }, []);

  const toggle = async (fn: ((on: boolean) => Promise<UpdateState>) | undefined, on: boolean) => {
    if (typeof fn !== "function") return;
    setSaving(true);
    try {
      setState(await fn(on));
    } catch (e) {
      notifyError(e);
    } finally {
      setSaving(false);
    }
  };

  const boolOptions = [
    { value: "false", label: m.disabled() },
    { value: "true", label: m.enabled() },
  ] as const;

  return (
    <SettingsGroup id="updates-settings" title={m.updatesGroup()}>
      <SettingsRow
        label={state.version ? m.appVersion(state.version) : "Radio Desktop"}
        hint={loaded ? statusHint(state) : m.loading()}
      >
        <button
          type="button"
          className={settingsControl}
          disabled={!loaded}
          onClick={() => void Service.checkForUpdates?.().catch((e) => notifyError(e))}
        >
          {m.checkForUpdates()}
        </button>
      </SettingsRow>
      <SettingsSelectRow
        label={m.updateAutoCheck()}
        hint={m.updateAutoCheckHint()}
        disabled={!loaded || !state.enabled || saving}
        value={String(state.automaticChecks)}
        onChange={(v) => void toggle(Service.setUpdateAutomaticChecks, v === "true")}
        options={boolOptions}
      />
      <SettingsSelectRow
        label={m.updateAutoDownload()}
        hint={m.updateAutoDownloadHint()}
        disabled={!loaded || !state.enabled || !state.automaticChecks || saving}
        value={String(state.automaticDownloads)}
        onChange={(v) => void toggle(Service.setUpdateAutomaticDownloads, v === "true")}
        options={boolOptions}
      />
    </SettingsGroup>
  );
}
