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

  it("shows failed executable check details, focuses path fields, and explains separate runtime setup", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      uvOk: false,
      uvDetail: 'radio:subtitleUv: exec: "uv": executable file not found in $PATH',
      ffmpegOk: false,
      ffmpegDetail: 'radio:subtitleFfmpeg: exec: "ffmpeg": executable file not found in $PATH',
      runtimeOk: false,
      runtimeDetail: "radio:subtitleRuntime: fork/exec /app/speech/runtime-2.0.1-v1/bin/python: no such file or directory",
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: false,
    });

    const { container } = render(<SubtitleSettings />);
    await waitFor(() =>
      expect(screen.getByText('exec: "uv": executable file not found in $PATH')).toBeTruthy(),
    );
    expect(screen.getByText('exec: "ffmpeg": executable file not found in $PATH')).toBeTruthy();
    expect(screen.getAllByText("Check failed")).toHaveLength(2);
    expect(screen.getByText("Not ready")).toBeTruthy();
    expect(
      screen.getByText(
        "Tool check failed (see details above). Make sure the failing executable is installed and runnable, or set its full path under Advanced paths & mirror.",
      ),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "Speech models and the isolated Python 3.12 · sherpa-onnx runtime are installed separately. Fix the uv check first, then click \"Setup runtime\" above to install the runtime.",
      ),
    ).toBeTruthy();

    const setupBtn = screen.getByText("Setup runtime") as HTMLButtonElement;
    expect(setupBtn.disabled).toBe(true);

    const details = container.querySelector("details") as HTMLDetailsElement;
    expect(details.open).toBe(false);

    fireEvent.click(screen.getByText("Configure executable paths"));
    expect(details.open).toBe(true);
    expect(document.activeElement).toBe(screen.getByLabelText("uv executable"));
  });

  it("focuses ffmpeg executable when only FFmpeg check fails", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      uvOk: true,
      uvDetail: "uv 0.11.6 (/Users/alice/.cargo/bin/uv)",
      ffmpegOk: false,
      ffmpegDetail: "radio:subtitleFfmpeg: exit status 1: broken binary",
      runtimeOk: true,
      runtimeDetail: "/app/speech/runtime-2.0.1-v1",
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: false,
    });

    const { container } = render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("exit status 1: broken binary")).toBeTruthy());

    const details = container.querySelector("details") as HTMLDetailsElement;
    expect(details.open).toBe(false);

    fireEvent.click(screen.getByText("Configure executable paths"));
    expect(details.open).toBe(true);
    expect(document.activeElement).toBe(screen.getByLabelText("ffmpeg executable"));
  });

  it("prioritizes focusing ffmpeg executable when both tools fail while runtime is already ready", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      uvOk: false,
      uvDetail: "radio:subtitleUv: /Users/alice/.cargo/bin/uv: exit status 42: broken tool",
      ffmpegOk: false,
      ffmpegDetail: 'radio:subtitleFfmpeg: exec: "ffmpeg": executable file not found in $PATH',
      runtimeOk: true,
      runtimeDetail: "/app/speech/runtime-2.0.1-v1",
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: false,
    });

    const { container } = render(<SubtitleSettings />);
    await waitFor(() =>
      expect(screen.getByText("/Users/alice/.cargo/bin/uv: exit status 42: broken tool")).toBeTruthy(),
    );

    const details = container.querySelector("details") as HTMLDetailsElement;
    expect(details.open).toBe(false);

    fireEvent.click(screen.getByText("Configure executable paths"));
    expect(details.open).toBe(true);
    expect(document.activeElement).toBe(screen.getByLabelText("ffmpeg executable"));
  });

  it("treats uv check failure as non-blocking when runtime is already ready and FFmpeg is ok", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      uvOk: false,
      uvDetail: 'radio:subtitleUv: exec: "uv": executable file not found in $PATH',
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg version 7.0 (/usr/local/bin/ffmpeg)",
      runtimeOk: true,
      runtimeDetail: "/app/speech/runtime-2.0.1-v1",
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: true,
    });

    render(<SubtitleSettings />);
    await waitFor(() =>
      expect(
        screen.getByText(
          "uv check failed, but the speech runtime is already installed. Update the uv path under Advanced paths & mirror only if you need to reinstall the runtime.",
        ),
      ).toBeTruthy(),
    );
    expect(screen.getByText("Configure executable paths")).toBeTruthy();
    expect(
      screen.queryByText(/Speech models and the isolated Python 3\.12 · sherpa-onnx runtime are installed separately/),
    ).toBeNull();
  });

  it("prompts to run Setup runtime when a model is installed and uv is ready", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      uvOk: true,
      uvDetail: "uv 0.11.6 (/Users/alice/.cargo/bin/uv)",
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg version 7.0 (/usr/local/bin/ffmpeg)",
      runtimeOk: false,
      runtimeDetail: "not installed",
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: false,
    });

    render(<SubtitleSettings />);
    await waitFor(() =>
      expect(
        screen.getByText(
          "Speech models and the isolated Python 3.12 · sherpa-onnx runtime are installed separately. Click \"Setup runtime\" above to install the runtime.",
        ),
      ).toBeTruthy(),
    );
    expect(screen.queryByText("Configure executable paths")).toBeNull();
    expect(screen.getByText("Detected: uv 0.11.6 (/Users/alice/.cargo/bin/uv)")).toBeTruthy();
    expect(screen.getByText("Detected: ffmpeg version 7.0 (/usr/local/bin/ffmpeg)")).toBeTruthy();
    expect((screen.getByLabelText("uv executable") as HTMLInputElement).value).toBe("uv");
    expect((screen.getByLabelText("ffmpeg executable") as HTMLInputElement).value).toBe("ffmpeg");
    expect(Service.updateSettings).not.toHaveBeenCalled();
    const setupBtn = screen.getByText("Setup runtime") as HTMLButtonElement;
    expect(setupBtn.disabled).toBe(false);
  });

  it("suppresses separate runtime install guidance when lock is busy or runtime check was skipped", async () => {
    const { Service } = await import("../mygo");
    // Another process holds resources.lock -> taskRunning is false locally, models still has qwen3 present.
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      uvOk: true,
      uvDetail: "uv 0.11.6",
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg version 7.0",
      runtimeOk: false,
      runtimeUnchecked: true,
      runtimeDetail: "radio:subtitleBusy",
      modelId: "sensevoice-small-int8",
      modelOk: false,
      ready: false,
    });

    const { unmount } = render(<SubtitleSettings />);
    await waitFor(() =>
      expect(screen.getByText("Another speech runtime or model task is already running.")).toBeTruthy(),
    );
    expect(screen.getByText("Busy")).toBeTruthy();
    expect((screen.getByText("Setup runtime") as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByText("Re-check") as HTMLButtonElement).disabled).toBe(false);
    expect(
      screen.queryByText(/Speech models and the isolated Python 3\.12 · sherpa-onnx runtime are installed separately/),
    ).toBeNull();
    unmount();

    // Non-busy lock error where Doctor returned early before checking runtime.
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      uvOk: true,
      uvDetail: "uv 0.11.6",
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg version 7.0",
      runtimeOk: false,
      runtimeUnchecked: true,
      runtimeDetail: "open /data/speech/resources.lock: permission denied",
      modelId: "sensevoice-small-int8",
      modelOk: false,
      ready: false,
    });

    render(<SubtitleSettings />);
    await waitFor(() =>
      expect(screen.getByText("open /data/speech/resources.lock: permission denied")).toBeTruthy(),
    );
    expect(screen.getByText("Not checked")).toBeTruthy();
    expect(
      screen.queryByText(/Speech models and the isolated Python 3\.12 · sherpa-onnx runtime are installed separately/),
    ).toBeNull();
  });
});
