import { useEffect, useState } from "react";
import { messages as m } from "../locales";
import { events, Service, type UpdateState } from "../mygo";
import { notifyError } from "../notifications";
import { SettingsGroup, SettingsRow, settingsControl } from "./SettingsPage";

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
  if (state.lastCheckAt > 0) return m.updateLastChecked(new Date(state.lastCheckAt * 1000));
  return m.updateNotChecked();
}

export function UpdateSettings() {
  const [state, setState] = useState<UpdateState>(initialUpdateState);
  const [loaded, setLoaded] = useState(false);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    let active = true;
    const off = typeof events.updateStateChanged?.on === "function"
      ? events.updateStateChanged.on((next) => {
          if (active) {
            setState(next);
            setLoaded(true);
          }
        })
      : undefined;
    if (typeof Service.getUpdateState === "function") {
      void Service.getUpdateState()
        .then((next) => {
          if (active) {
            setState(next);
            setLoaded(true);
          }
        })
        .catch(() => {
          if (active) setLoaded(true);
        });
    } else {
      setLoaded(true);
    }
    return () => {
      active = false;
      off?.();
    };
  }, []);

  const updateChecks = async (on: boolean) => {
    if (typeof Service.setUpdateAutomaticChecks !== "function") return;
    setSaving(true);
    try {
      setState(await Service.setUpdateAutomaticChecks(on));
    } catch (e) {
      notifyError(e);
    } finally {
      setSaving(false);
    }
  };

  const updateDownloads = async (on: boolean) => {
    if (typeof Service.setUpdateAutomaticDownloads !== "function") return;
    setSaving(true);
    try {
      setState(await Service.setUpdateAutomaticDownloads(on));
    } catch (e) {
      notifyError(e);
    } finally {
      setSaving(false);
    }
  };

  const checkNow = () => {
    if (typeof Service.checkForUpdates !== "function") return;
    void Service.checkForUpdates().catch((e) => notifyError(e));
  };

  const versionLabel = state.version ? m.appVersion(state.version) : "Radio Desktop";

  return (
    <SettingsGroup title={m.updatesGroup()}>
      <SettingsRow label={versionLabel} hint={loaded ? statusHint(state) : m.loading()}>
        <button type="button" className={settingsControl} disabled={!loaded} onClick={checkNow}>
          {m.checkForUpdates()}
        </button>
      </SettingsRow>
      <SettingsRow label={m.updateAutoCheck()} hint={m.updateAutoCheckHint()}>
        <select
          aria-label={m.updateAutoCheck()}
          className={settingsControl}
          disabled={!loaded || !state.enabled || saving}
          value={String(state.automaticChecks)}
          onChange={(e) => void updateChecks(e.target.value === "true")}
        >
          <option value="false">{m.disabled()}</option>
          <option value="true">{m.enabled()}</option>
        </select>
      </SettingsRow>
      <SettingsRow label={m.updateAutoDownload()} hint={m.updateAutoDownloadHint()}>
        <select
          aria-label={m.updateAutoDownload()}
          className={settingsControl}
          disabled={!loaded || !state.enabled || !state.automaticChecks || saving}
          value={String(state.automaticDownloads)}
          onChange={(e) => void updateDownloads(e.target.value === "true")}
        >
          <option value="false">{m.disabled()}</option>
          <option value="true">{m.enabled()}</option>
        </select>
      </SettingsRow>
    </SettingsGroup>
  );
}
