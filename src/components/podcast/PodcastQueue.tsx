import { useEffect, useState } from "react";
import { messages as m } from "../../locales";
import { useSettings } from "../../settings";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { EpisodeRow } from "./EpisodeRow";

export function PodcastQueue() {
  const queue = usePodcast((s) => s.queue);
  const loading = usePodcast((s) => s.queueLoading);
  const autoNext = useSettings((s) => s.value.podcastAutoNext);
  const [confirmClear, setConfirmClear] = useState(false);

  useEffect(() => {
    void usePodcast.getState().loadQueue();
  }, []);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center gap-3 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <h2 className="text-sm font-semibold">
          {m.podcastQueue()} ({queue.length})
        </h2>
        <label className="flex cursor-pointer items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
          <input
            type="checkbox"
            checked={autoNext}
            onChange={(e) => void useSettings.getState().update({ podcastAutoNext: e.target.checked })}
            className="accent-[var(--accent)]"
          />
          {m.podcastAutoNext()}
        </label>
        <div className="ml-auto flex items-center gap-2">
          {queue.length > 0 && (
            <button
              type="button"
              onClick={() => void useRadio.getState().playPodcastEpisode(queue[0]!.id, { queueMode: true })}
              className="rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white"
            >
              {m.play()}
            </button>
          )}
          {queue.length > 0 &&
            (!confirmClear ? (
              <button
                type="button"
                onClick={() => setConfirmClear(true)}
                className="rounded-lg border border-neutral-300 px-2.5 py-1.5 text-xs text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800"
              >
                {m.podcastClearQueue()}
              </button>
            ) : (
              <div className="flex items-center gap-1">
                <span className="text-xs text-red-600 dark:text-red-400">{m.podcastConfirmClearQueue()}</span>
                <button
                  type="button"
                  onClick={() => {
                    setConfirmClear(false);
                    void usePodcast.getState().queueClear();
                  }}
                  className="rounded-lg bg-red-600 px-2.5 py-1 text-xs text-white"
                >
                  {m.clear()}
                </button>
                <button
                  type="button"
                  onClick={() => setConfirmClear(false)}
                  className="rounded-lg border border-neutral-300 px-2 py-1 text-xs dark:border-neutral-700"
                >
                  {m.cancel()}
                </button>
              </div>
            ))}
        </div>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-3 py-2">
        {loading && queue.length === 0 ? (
          <div className="flex flex-col gap-2">
            {Array.from({ length: 5 }, (_, i) => (
              <div key={i} className="h-16 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
            ))}
          </div>
        ) : queue.length === 0 ? (
          <div className="flex h-full items-center justify-center text-xs text-neutral-500">
            {m.podcastEmptyQueue()}
          </div>
        ) : (
          <div className="flex flex-col gap-1">
            {queue.map((ep, idx) => (
              <EpisodeRow
                key={ep.id}
                episode={ep}
                showFeedName
                queueMode
                queueIndex={idx}
                queueTotal={queue.length}
              />
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
