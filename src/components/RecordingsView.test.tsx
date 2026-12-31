// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type { LocalAudioItem } from "../mygo";
import { useRecording } from "../stores/recording";
import { RecordingsView } from "./RecordingsView";

vi.mock("../mygo", () => ({
  Service: {
    recordingsList: vi.fn().mockResolvedValue([]),
    recordingRemove: vi.fn().mockResolvedValue(undefined),
  },
  events: {},
}));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it("separates list removal from confirmed file deletion in RecordingsView", async () => {
  const sample: LocalAudioItem = {
    id: "local:rec-1",
    fileName: "2026-12-31_100000_Jazz_FM.m4a",
    title: "Jazz FM · 2026-12-31 10:00",
    origin: "recording",
    managed: true,
    mime: "audio/mp4",
    sizeBytes: 1_048_576,
    mtimeNs: 1,
    durationMs: 60_000,
    positionMs: 15_000,
    completed: false,
    addedAt: "2026-12-31T10:00:00Z",
    missing: false,
  };
  const relocatedSample: LocalAudioItem = {
    ...sample,
    id: "local:rec-2",
    title: "Relocated Show",
    managed: false,
  };
  const removeRecording = vi.fn().mockResolvedValue(undefined);
  const loadRecordings = vi.fn().mockResolvedValue(undefined);
  useRecording.setState({ items: [sample, relocatedSample], loading: false, removeRecording, loadRecordings });

  render(<RecordingsView />);
  expect(screen.getByText("Jazz FM · 2026-12-31 10:00")).toBeTruthy();
  expect(screen.getByText("Relocated Show")).toBeTruthy();

  // Only the managed recording offers physical file deletion (relocated recording cannot delete user file).
  expect(screen.getAllByRole("button", { name: "Remove from list" })).toHaveLength(2);
  expect(screen.getAllByRole("button", { name: "Delete file" })).toHaveLength(1);

  // Remove from list does not delete disk file.
  fireEvent.click(screen.getAllByRole("button", { name: "Remove from list" })[0]!);
  expect(removeRecording).toHaveBeenCalledWith("local:rec-1", false);

  // Delete file opens confirmation modal before passing deleteFile=true.
  fireEvent.click(screen.getByRole("button", { name: "Delete file" }));
  expect(screen.getByText("Delete recording file?")).toBeTruthy();
  const confirmButtons = screen.getAllByRole("button", { name: "Delete file" });
  fireEvent.click(confirmButtons[confirmButtons.length - 1]!);
  expect(removeRecording).toHaveBeenCalledWith("local:rec-1", true);
});
