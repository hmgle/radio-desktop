import { useEffect, useState } from "react";
import { messages as m } from "../locales";
import { Service, type LocalControlSetup } from "../mygo";
import { copyToClipboard } from "../utils/shareLink";
import { SettingsGroup, SettingsRow, settingsControl } from "./SettingsPage";

type CopyResult = { field: keyof LocalControlSetup; copied: boolean };

export function LocalControlSettings() {
  const [setup, setSetup] = useState<LocalControlSetup | null>(null);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<CopyResult | null>(null);

  useEffect(() => {
    if (typeof Service.getLocalControlSetup !== "function") return;
    let active = true;
    void Service.getLocalControlSetup()
      .then((data) => {
        if (active) setSetup(data);
      })
      .catch(() => {
        if (active) setFailed(true);
      });
    return () => {
      active = false;
    };
  }, []);

  if (failed) {
    return (
      <SettingsGroup id="local-control-settings" title={m.localControlGroup()}>
        <p role="alert" className="px-4 py-3 text-sm text-red-600 dark:text-red-400">{m.localControlSetupFailed()}</p>
      </SettingsGroup>
    );
  }
  if (!setup) return null;

  const copy = async (field: keyof LocalControlSetup) => {
    setBusy(true);
    setResult(null);
    const copied = await copyToClipboard(setup[field]);
    setResult({ field, copied });
    setBusy(false);
  };

  return (
    <SettingsGroup id="local-control-settings" title={m.localControlGroup()}>
      <SettingsRow label={m.localControlCLI()} hint={m.localControlCLIHint()}>
        <button type="button" className={settingsControl} disabled={busy} onClick={() => void copy("cliCommand")}>
          {m.copyCLICommand()}
        </button>
      </SettingsRow>
      <SettingsRow label={m.localControlMCP()} hint={m.localControlMCPHint()}>
        <button type="button" className={settingsControl} disabled={busy} onClick={() => void copy("mcpConfig")}>
          {m.copyMCPConfig()}
        </button>
      </SettingsRow>
      {result && (
        <div className="px-4 py-3 text-sm">
          {result.copied ? (
            <p role="status" className="text-neutral-600 dark:text-neutral-300">
              {result.field === "cliCommand" ? m.cliCommandCopied() : m.mcpConfigCopied()}
            </p>
          ) : (
            <>
              <p role="alert" className="text-red-600 dark:text-red-400">{m.localControlCopyFailed()}</p>
              <textarea
                readOnly
                spellCheck={false}
                aria-label={result.field === "cliCommand" ? m.copyCLICommand() : m.copyMCPConfig()}
                className={`${settingsControl} mt-2 w-full font-mono`}
                rows={result.field === "cliCommand" ? 2 : 8}
                value={setup[result.field]}
                onFocus={(event) => event.currentTarget.select()}
              />
            </>
          )}
        </div>
      )}
    </SettingsGroup>
  );
}
