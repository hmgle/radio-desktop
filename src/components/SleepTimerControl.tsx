import { useEffect, useState } from "react";
import { messages as m } from "../locales";
import { useRadio } from "../store";
import { ErrorDetails } from "./ErrorDetails";

function remainingMinutes(deadline: number, now: number): number {
  return Math.max(0, Math.ceil((deadline - now) / 60_000));
}

function useSleepRemaining() {
  const deadline = useRadio((s) => s.sleepTimer.deadline);
  const mode = useRadio((s) => s.sleepTimer.mode);
  const [minutes, setMinutes] = useState(() => (deadline ? remainingMinutes(deadline, Date.now()) : 0));

  useEffect(() => {
    if (!deadline) {
      setMinutes(0);
      return;
    }
    let timer: ReturnType<typeof setTimeout> | null = null;
    const schedule = () => {
      const now = Date.now();
      const remMs = deadline - now;
      setMinutes(remainingMinutes(deadline, now));
      if (remMs <= 0) return;
      // Align next wakeup to the exact minute boundary instead of polling every second.
      const nextTick = (remMs % 60_000) || 60_000;
      timer = setTimeout(schedule, nextTick + 50);
    };
    schedule();
    return () => {
      if (timer !== null) clearTimeout(timer);
    };
  }, [deadline]);

  return { deadline, mode, minutes };
}

export function SleepTimerControl() {
  const { deadline, mode, minutes } = useSleepRemaining();
  const canSleepEnd = useRadio(
    (s) =>
      s.mediaKind === "podcast" &&
      s.episode !== null &&
      (s.playState === "playing" || s.playState === "paused" || s.playState === "connecting"),
  );
  const error = useRadio((s) => s.sleepError);
  const [busy, setBusy] = useState(false);

  const selectValue = mode === "end" ? "end" : deadline ? "active" : "0";

  return (
    <div className="flex flex-col items-end gap-1">
      <select
        aria-label={m.sleepTimer()}
        value={selectValue}
        disabled={busy}
        className="rounded-lg border border-neutral-300 bg-white px-2.5 py-2 text-sm dark:border-neutral-700 dark:bg-neutral-800"
        onChange={async (e) => {
          setBusy(true);
          if (e.target.value === "end") {
            await useRadio.getState().setSleepTimerEnd();
          } else {
            await useRadio.getState().setSleepTimer(Number(e.target.value));
          }
          setBusy(false);
        }}
      >
        {deadline > 0 && (
          <option value="active" disabled>
            {m.sleepRemaining(minutes, new Date(deadline))}
          </option>
        )}
        <option value="0">{m.sleepOff()}</option>
        {[15, 30, 60, 120].map((v) => (
          <option key={v} value={v}>
            {m.minutes(v)}
          </option>
        ))}
        {(canSleepEnd || mode === "end") && <option value="end">{m.sleepEndOfEpisode()}</option>}
      </select>
      {error && (
        <div role="alert" className="max-w-full text-xs text-red-500">
          <p>{m.sleepFailed()}</p>
          <ErrorDetails error={error} />
        </div>
      )}
    </div>
  );
}

export function SleepTimerStatus() {
  const { deadline, mode, minutes } = useSleepRemaining();
  if (mode === "end") {
    return (
      <button
        type="button"
        onClick={() => useRadio.getState().openSettings(true)}
        title={m.sleepEndOfEpisodeStatus()}
        aria-label={m.sleepEndOfEpisodeStatus()}
        className="rounded-lg px-2 py-1 text-xs text-neutral-500 hover:bg-neutral-200/60 dark:text-neutral-400 dark:hover:bg-neutral-800"
      >
        ◷ {m.sleepEndOfEpisodeStatus()}
      </button>
    );
  }
  if (!deadline) return null;
  return (
    <button
      type="button"
      onClick={() => useRadio.getState().openSettings(true)}
      title={m.sleepRemaining(minutes, new Date(deadline))}
      aria-label={m.sleepRemaining(minutes, new Date(deadline))}
      className="rounded-lg px-2 py-1 text-xs text-neutral-500 hover:bg-neutral-200/60 dark:text-neutral-400 dark:hover:bg-neutral-800"
    >
      ◷ {m.minutes(minutes)}
    </button>
  );
}
