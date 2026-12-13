// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SubtitleSettings } from "./SubtitleSettings";
import { defaultSettings, useSettings } from "../settings";
import { usePodcast } from "../stores/podcast";

vi.mock("../mygo", () => ({
  Service: {
    speechDoctor: vi.fn().mockResolvedValue({
      platform: "linux-amd64",
      platformSupported: true,
      uvOk: true,
      uvDetail: "uv 0.11.2",
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg 7.1",
      runtimeOk: false,
      runtimeDetail: "not installed",
      modelId: "sensevoice-small-int8",
      modelOk: false,
      ready: false,
    }),
    speechListModels: vi.fn().mockResolvedValue([
      {
        id: "sensevoice-small-int8",
        bytes: 240_000_000,
        license: "FunASR Model Open Source License Agreement",
        licenseUrl: "https://example.test/license",
        present: false,
        languages: ["auto", "zh", "yue", "en", "ja", "ko"],
      },
      {
        id: "sensevoice-small-yue-int8",
        bytes: 240_000_000,
        license: "FunASR Model Open Source License Agreement",
        licenseUrl: "https://example.test/license",
        present: false,
        languages: ["yue"],
      },
      {
        id: "qwen3-asr-0.6b-int8",
        bytes: 988_000_000,
        license: "Apache-2.0",
        licenseUrl: "https://example.test/qwen",
        present: true,
        languages: ["auto"],
      },
    ]),
    speechGetTaskProgress: vi.fn().mockResolvedValue({ kind: "", running: false }),
    speechSetupRuntime: vi.fn().mockResolvedValue(undefined),
    speechInstallModel: vi.fn().mockResolvedValue(undefined),
    speechVerifyModel: vi.fn().mockResolvedValue(undefined),
    speechRemoveModel: vi.fn().mockResolvedValue(undefined),
    speechCancelTask: vi.fn().mockResolvedValue(undefined),
    openHomepage: vi.fn().mockResolvedValue(undefined),
    updateSettings: vi.fn().mockImplementation(async (patch) => ({ ...defaultSettings, ...patch })),
  },
  events: {
    settingsChanged: { on: vi.fn() },
    podcastChanged: { on: vi.fn() },
    podcastDownloadProgress: { on: vi.fn() },
    podcastSubtitleCues: { on: vi.fn() },
    podcastSubtitleState: { on: vi.fn() },
    speechTaskProgress: { on: vi.fn() },
  },
}));

describe("SubtitleSettings", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useSettings.setState({ value: { ...defaultSettings }, ready: true });
    usePodcast.setState({
      speechDoctor: null,
      speechDoctorLoading: false,
      speechModels: [],
      speechTask: null,
      subtitleJob: null,
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("renders doctor status, models, and invokes runtime setup and model install", async () => {
    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("sensevoice-small-int8")).toBeTruthy());

    fireEvent.click(screen.getByText("Setup runtime"));
    const { Service } = await import("../mygo");
    await waitFor(() => expect(Service.speechSetupRuntime).toHaveBeenCalledTimes(1));

    fireEvent.click(screen.getAllByText("Download")[0]!);
    await waitFor(() => expect(Service.speechInstallModel).toHaveBeenCalledWith("sensevoice-small-int8"));
  });

  it("disables language select when qwen3-asr-0.6b-int8 is active", async () => {
    useSettings.setState({ value: { ...defaultSettings, subtitleModel: "qwen3-asr-0.6b-int8", subtitleLanguage: "auto" }, ready: true });
    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("qwen3-asr-0.6b-int8")).toBeTruthy());
    const langSelect = screen.getByLabelText("Recognition language") as HTMLSelectElement;
    expect(langSelect.disabled).toBe(true);
    expect(langSelect.value).toBe("auto");
  });

  it("locks language select to yue for sensevoice-small-yue-int8 and enforces 2-8s segment limit", async () => {
    useSettings.setState({
      value: { ...defaultSettings, subtitleModel: "sensevoice-small-yue-int8", subtitleLanguage: "en", subtitleMaxSegmentSecs: 8 },
      ready: true,
    });
    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("sensevoice-small-yue-int8")).toBeTruthy());
    const langSelect = screen.getByLabelText("Recognition language") as HTMLSelectElement;
    expect(langSelect.disabled).toBe(true);
    expect(langSelect.value).toBe("yue");

    const segInput = screen.getByLabelText("Max VAD segment (seconds)") as HTMLInputElement;
    expect(segInput.min).toBe("2");
    expect(segInput.max).toBe("8");
  });
});
