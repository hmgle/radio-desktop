import { useEffect, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { messages as m } from "../../locales";
import { useSettings } from "../../settings";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { CLS, InlineConfirm, SkeletonList } from "../shared";
import { EpisodeRow } from "./EpisodeRow";

export function PodcastQueue() {
  const { queue, loading } = usePodcast(useShallow((s) => ({ queue: s.queue, loading: s.queueLoading })));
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
              className={CLS.btnPrimary}
            >
              {m.play()}
            </button>
          )}
          {queue.length > 0 &&
            (!confirmClear ? (
              <button type="button" onClick={() => setConfirmClear(true)} className={`${CLS.btnSecondary} py-1.5`}>
                {m.podcastClearQueue()}
              </button>
            ) : (
              <InlineConfirm
                message={m.podcastConfirmClearQueue()}
                confirmLabel={m.clear()}
                onConfirm={() => {
                  setConfirmClear(false);
                  void usePodcast.getState().queueClear();
                }}
                onCancel={() => setConfirmClear(false)}
              />
            ))}
        </div>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-3 py-2">
        {loading && queue.length === 0 ? (
          <SkeletonList count={5} />
        ) : queue.length === 0 ? (
          <div className="flex h-full items-center justify-center text-xs text-neutral-500">{m.podcastEmptyQueue()}</div>
        ) : (
          <div className="flex flex-col gap-1">
            {queue.map((ep, idx) => (
              <EpisodeRow key={ep.id} episode={ep} showFeedName queueMode queueIndex={idx} queueTotal={queue.length} />
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
