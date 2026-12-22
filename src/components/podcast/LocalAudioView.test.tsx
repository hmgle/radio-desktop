// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FileDrop } from "mygo-runtime";
import { LocalAudioView } from "./LocalAudioView";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import type { LocalAudioItem } from "../../mygo";

let fileDropListener: ((drop: FileDrop) => void) | null = null;
const fileDropUnsub = vi.fn();

vi.mock("mygo-runtime", () => ({
  onFileDrop: vi.fn((cb: (drop: FileDrop) => void) => {
    fileDropListener = cb;
    return fileDropUnsub;
  }),
}));

vi.mock("../../mygo", () => ({
  Service: {
    localAudioList: vi.fn().mockResolvedValue([]),
    localAudioImportDialog: vi.fn().mockResolvedValue({
      items: [],
      added: 1,
      skipped: 0,
    }),
    localAudioImportPaths: vi.fn().mockResolvedValue({
      items: [],
      added: 1,
      skipped: 0,
    }),
    localAudioRelocateDialog: vi.fn().mockResolvedValue(null),
    localAudioRemove: vi.fn().mockResolvedValue(undefined),
    localAudioMark: vi.fn().mockResolvedValue(undefined),
  },
  events: {
    settingsChanged: { on: vi.fn() },
    podcastBookmarksChanged: { on: vi.fn() },
    podcastChanged: { on: vi.fn() },
    podcastDownloadProgress: { on: vi.fn() },
    podcastSubtitleCues: { on: vi.fn() },
    podcastSubtitleState: { on: vi.fn() },
    speechTaskProgress: { on: vi.fn() },
    podcastTranslationState: { on: vi.fn() },
    podcastTranslationUpdate: { on: vi.fn() },
    translateTaskProgress: { on: vi.fn() },
    localAudioChanged: { on: vi.fn() },
  },
}));

const itemOk: LocalAudioItem = {
  id: "local:a1",
  fileName: "lecture-01.mp3",
  title: "Lecture 01",
  mime: "audio/mpeg",
  sizeBytes: 4 * 1024 * 1024,
  mtimeNs: 123456,
  durationMs: 600_000,
  positionMs: 120_000,
  completed: false,
  addedAt: "2026-12-22T00:00:00Z",
  missing: false,
};

const itemMissing: LocalAudioItem = {
  ...itemOk,
  id: "local:a2",
  fileName: "moved.wav",
  title: "Moved Recording",
  missing: true,
};

describe("LocalAudioView", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    fileDropListener = null;
    const { Service } = await import("../../mygo");
    vi.mocked(Service.localAudioList).mockResolvedValue([itemOk, itemMissing]);
    useRadio.setState({ mediaKind: "radio", episode: null, playState: "idle" });
    usePodcast.setState({
      localAudioItems: [itemOk, itemMissing],
      localAudioLoading: false,
      localAudioQuery: "",
      localAudioStatus: "all",
      localAudioSort: "newest",
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("renders local audio items, missing badge + relocate button, and warns original file is kept on remove", async () => {
    const { Service } = await import("../../mygo");
    render(<LocalAudioView />);

    await waitFor(() => expect(Service.localAudioList).toHaveBeenCalled());
    expect(screen.getByText("Lecture 01")).toBeTruthy();
    expect(screen.getByText("Moved Recording")).toBeTruthy();
    expect(screen.getByText("File missing")).toBeTruthy();

    // Relocate missing file triggers backend dialog.
    fireEvent.click(screen.getByText("Relocate file…"));
    expect(Service.localAudioRelocateDialog).toHaveBeenCalledWith("local:a2");

    // Clicking Remove opens confirmation modal explicitly promising original file will NOT be deleted.
    const removeButtons = screen.getAllByText("Remove from list");
    fireEvent.click(removeButtons[0]!);
    expect(screen.getByText(/will NOT be deleted/i)).toBeTruthy();

    // Confirm removal inside modal.
    const modalConfirmButtons = screen.getAllByText("Remove from list");
    fireEvent.click(modalConfirmButtons[modalConfirmButtons.length - 1]!);
    await waitFor(() => expect(Service.localAudioRemove).toHaveBeenCalledWith("local:a1"));
  });

  it("triggers native import dialog from header button", async () => {
    const { Service } = await import("../../mygo");
    render(<LocalAudioView />);
    fireEvent.click(screen.getByText("Import audio files…"));
    await waitFor(() => expect(Service.localAudioImportDialog).toHaveBeenCalled());
  });

  it("imports files via MyGo onFileDrop only inside drop zone and avoids duplicate dialog on DOM drop", async () => {
    const { Service } = await import("../../mygo");
    const { unmount } = render(<LocalAudioView />);
    const zone = screen.getByTestId("local-audio-drop-zone");

    vi.spyOn(zone, "getBoundingClientRect").mockReturnValue({
      left: 100,
      top: 50,
      right: 500,
      bottom: 400,
      width: 400,
      height: 350,
      x: 100,
      y: 50,
      toJSON: () => ({}),
    });

    // DOM drop alone must NOT open the native file picker dialog.
    fireEvent.drop(zone, { dataTransfer: { files: [] } });
    expect(Service.localAudioImportDialog).not.toHaveBeenCalled();

    // Native drop outside drop zone bounds is ignored.
    expect(fileDropListener).toBeTypeOf("function");
    fileDropListener!({ paths: ["/tmp/outside.mp3"], x: 20, y: 20 });
    expect(Service.localAudioImportPaths).not.toHaveBeenCalled();

    // Native drop inside drop zone imports paths directly without opening dialog.
    fileDropListener!({ paths: [" /tmp/lecture.mp3 ", "/tmp/memo.wav"], x: 200, y: 150 });
    await waitFor(() =>
      expect(Service.localAudioImportPaths).toHaveBeenCalledWith(["/tmp/lecture.mp3", "/tmp/memo.wav"]),
    );
    expect(Service.localAudioImportDialog).not.toHaveBeenCalled();

    unmount();
    expect(fileDropUnsub).toHaveBeenCalledTimes(1);
  });
});
