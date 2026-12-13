import { useRadio, isPodcastSource } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { PodcastSubscriptions } from "./PodcastSubscriptions";
import { PodcastShowDetail } from "./PodcastShowDetail";
import { PodcastDiscover } from "./PodcastDiscover";
import { PodcastLibrary } from "./PodcastLibrary";
import { PodcastQueue } from "./PodcastQueue";
import { PodcastDownloads } from "./PodcastDownloads";
import { PodcastPreviewDialog, PodcastShowSettingsDialog } from "./PodcastDialogs";

export function PodcastView() {
  const source = useRadio((s) => s.source);
  const selectedFeedId = usePodcast((s) => s.selectedFeedId);

  if (!isPodcastSource(source)) return null;

  return (
    <>
      {source === "podcast-subscriptions" && (selectedFeedId ? <PodcastShowDetail /> : <PodcastSubscriptions />)}
      {source === "podcast-discover" && <PodcastDiscover />}
      {source === "podcast-library" && <PodcastLibrary />}
      {source === "podcast-queue" && <PodcastQueue />}
      {source === "podcast-downloads" && <PodcastDownloads />}
      <PodcastPreviewDialog />
      <PodcastShowSettingsDialog />
    </>
  );
}
