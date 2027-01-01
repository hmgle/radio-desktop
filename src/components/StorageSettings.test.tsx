// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { StorageSettings } from "./StorageSettings";
import { useSettingsNav } from "./settingsNav";
import { defaultSettings, useSettings } from "../settings";
import { useRadio } from "../store";
import { usePodcast } from "../stores/podcast";
import type { StorageSummary } from "../mygo";

const sampleSummary: StorageSummary = {
  audioBytes: 600 * 1024 * 1024,
  audioCompletedBytes: 580 * 1024 * 1024,
  audioPartialBytes: 20 * 1024 * 1024,
  audioCompletedCount: 6,
  audioActiveCount: 0,
  playedAudioBytes: 250 * 1024 * 1024,
  playedAudioCount: 3,
  partialReclaimBytes: 20 * 1024 * 1024,
  partialReclaimCount: 1,
  speechModelsBytes: 240 * 1024 * 1024,
  speechModelsInstalled: 1,
  speechRuntimeBytes: 12 * 1024 * 1024,
  speechTempBytes: 0,
  transcriptCacheBytes: 2 * 1024 * 1024,
  transcriptCacheCount: 8,
  transcriptReclaimBytes: 1500 * 1024,
  transcriptReclaimCount: 6,
  translationModelsBytes: 0,
  translationModelsInstalled: 0,
  translationTempBytes: 0,
  translationCacheBytes: 0,
  translationCacheCount: 0,
  translationReclaimBytes: 0,
  translationReclaimCount: 0,
  totalBytes: 854 * 1024 * 1024,
  maxStorageBytes: 512 * 1024 * 1024,
  availableBytes: 20 * 1024 * 1024 * 1024,
  downloadDir: "/data/podcasts",
  dataDir: "/data",
};

vi.mock("../mygo", () => ({
  Service: {
    storageGetSummary: vi.fn(),
    storageCleanup: vi.fn().mockResolvedValue({
      rule: "played",
      removedCount: 3,
      freedBytes: 250 * 1024 * 1024,
      skippedActive: 0,
    }),
    podcastListDownloads: vi.fn().mockResolvedValue([]),
    podcastDownloadStats: vi.fn().mockResolvedValue({
      downloads: 3,
      completed: 3,
      bytes: 330 * 1024 * 1024,
      availableBytes: 20 * 1024 * 1024 * 1024,
      directory: "/data/podcasts",
    }),
    updateSettings: vi.fn().mockImplementation(async (patch) => ({ ...useSettings.getState().value, ...patch })),
  },
  events: {
    settingsChanged: { on: vi.fn() },
    podcastBookmarksChanged: { on: vi.fn() },
    podcastChanged: { on: vi.fn() },
    podcastDownloadProgress: { on: vi.fn() },
    podcastSubtitleCues: { on: vi.fn() },
    podcastSubtitleState: { on: vi.fn() },
    speechTaskProgress: { on: vi.fn() },
  },
}));

describe("StorageSettings", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    const { Service } = await import("../mygo");
    vi.mocked(Service.storageGetSummary).mockResolvedValue({ ...sampleSummary });
    useSettings.setState({ value: { ...defaultSettings, podcastMaxStorageMB: 512 }, ready: true, error: "" });
    useRadio.setState({ settingsOpen: true });
    useSettingsNav.setState({ category: "storage", searchQuery: "" });
    usePodcast.setState({
      storageSummary: null,
      storageLoading: false,
      storageCleanupBusy: "",
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("displays breakdown across offline audio, speech models, and subtitle cache plus quota warning", async () => {
    render(<StorageSettings />);
    await waitFor(() => expect(screen.getByText(/854 MB used/)).toBeTruthy());

    expect(screen.getByText("Offline podcast audio")).toBeTruthy();
    expect(screen.getByText("Speech models & runtime")).toBeTruthy();
    expect(screen.getByText("Subtitle cache")).toBeTruthy();
    expect(screen.getByText(/3 played \(250 MB\) reclaimable/)).toBeTruthy();
    expect(screen.getByText(/1 models installed/)).toBeTruthy();
    expect(screen.getByText(/8 cached files/)).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("exceeds your 512 MB limit");
  });

  it("updates storage limit preset and supports custom MB limit", async () => {
    const { Service } = await import("../mygo");
    render(<StorageSettings />);
    await waitFor(() => expect(screen.getByText(/854 MB used/)).toBeTruthy());

    const select = screen.getByLabelText("Offline audio storage limit") as HTMLSelectElement;
    vi.mocked(Service.storageGetSummary).mockClear();
    fireEvent.change(select, { target: { value: "2048" } });
    await waitFor(() => expect(Service.updateSettings).toHaveBeenCalledWith({ podcastMaxStorageMB: 2048 }));
    await waitFor(() => expect(Service.storageGetSummary).toHaveBeenCalledTimes(1));
    await new Promise((r) => setTimeout(r, 20));
    expect(Service.storageGetSummary).toHaveBeenCalledTimes(1);

    fireEvent.change(select, { target: { value: "custom" } });
    const input = screen.getByLabelText("Custom (MB)") as HTMLInputElement;
    fireEvent.change(input, { target: { value: "1536" } });
    fireEvent.submit(input.closest("form")!);
    await waitFor(() => expect(Service.updateSettings).toHaveBeenCalledWith({ podcastMaxStorageMB: 1536 }));
  });

  it("runs played-episode cleanup and requires modal confirmation for clearing all offline audio", async () => {
    const { Service } = await import("../mygo");
    render(<StorageSettings />);
    await waitFor(() => expect(screen.getByText(/Clean played episodes/)).toBeTruthy());

    fireEvent.click(screen.getByText(/Clean played episodes/));
    await waitFor(() => expect(Service.storageCleanup).toHaveBeenCalledWith("played"));
    await waitFor(() => expect(screen.getByText("Cleaned 3 items, freed 250 MB.")).toBeTruthy());

    fireEvent.click(screen.getByText("Clear all offline audio"));
    expect(screen.getByText(/Remove all downloaded offline audio files/)).toBeTruthy();
    expect(Service.storageCleanup).toHaveBeenCalledTimes(1);

    const confirmButtons = screen.getAllByText("Clear all offline audio");
    fireEvent.click(confirmButtons[confirmButtons.length - 1]!);
    await waitFor(() => expect(Service.storageCleanup).toHaveBeenCalledWith("all_downloads"));
  });

  it("requires confirmation with clear scope and cost before clearing subtitle cache", async () => {
    const { Service } = await import("../mygo");
    render(<StorageSettings />);
    await waitFor(() => expect(screen.getByText(/Clear subtitle cache \(6/)).toBeTruthy());

    fireEvent.click(screen.getByText(/Clear subtitle cache \(6/));
    expect(screen.getByText(/locally generated ASR subtitles and partial progress, and imported subtitles/)).toBeTruthy();
    expect(Service.storageCleanup).not.toHaveBeenCalled();

    const confirmButtons = screen.getAllByText("Clear subtitle cache");
    fireEvent.click(confirmButtons[confirmButtons.length - 1]!);
    await waitFor(() => expect(Service.storageCleanup).toHaveBeenCalledWith("transcript_cache"));
  });

  it("jumps to subtitles or translation category via openSettingsSection when clicking Manage models", async () => {
    render(<StorageSettings />);
    await waitFor(() => expect(screen.getByText(/854 MB used/)).toBeTruthy());

    const manageButtons = screen.getAllByRole("button", { name: "Manage models" });
    expect(manageButtons.length).toBe(2);

    fireEvent.click(manageButtons[0]!);
    expect(useSettingsNav.getState().category).toBe("subtitles");

    fireEvent.click(manageButtons[1]!);
    expect(useSettingsNav.getState().category).toBe("translation");
  });
});
