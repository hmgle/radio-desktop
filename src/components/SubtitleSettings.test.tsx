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
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg 7.1",
      runtimeOk: false,
      runtimeDetail: "not installed",
      runtimeBytes: 9_374_461,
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
    speechPrepare: vi.fn().mockResolvedValue(undefined),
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
    podcastBookmarksChanged: { on: vi.fn() },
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

  it("renders native doctor status, one-step prepare with model/size hint, standalone runtime setup, and model download", async () => {
    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("sensevoice-small-int8")).toBeTruthy());

    // Another model (qwen3) is present while active sensevoice is missing (modelOk=false):
    // must NOT show the misleading "active speech model is already installed" runtime-only hint!
    expect(screen.queryByText(/Your active speech model is already installed/)).toBeNull();
    // One-step prepare button & hint must display the selected model and download size.
    expect(
      screen.getByText(/One-step prepare downloads the selected model \(sensevoice-small-int8\)/),
    ).toBeTruthy();

    fireEvent.click(screen.getByText(/Prepare runtime & model \(/));
    const { Service } = await import("../mygo");
    await waitFor(() => expect(Service.speechPrepare).toHaveBeenCalledWith("sensevoice-small-int8"));

    fireEvent.click(screen.getByText("Setup runtime"));
    await waitFor(() => expect(Service.speechSetupRuntime).toHaveBeenCalledTimes(1));

    fireEvent.click(screen.getAllByText("Download")[0]!);
    await waitFor(() => expect(Service.speechInstallModel).toHaveBeenCalledWith("sensevoice-small-int8"));
  });

  it("shows Qwen3 ~1 GB size hint on one-step prepare and disables runtime button when runtime is ready", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "linux-amd64",
      platformSupported: true,
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg 7.1",
      runtimeOk: true,
      runtimeDetail: "2.0.1",
      runtimeBytes: 9_374_461,
      modelId: "qwen3-asr-0.6b-int8",
      modelOk: false,
      ready: false,
    });
    useSettings.setState({
      value: { ...defaultSettings, subtitleModel: "qwen3-asr-0.6b-int8", subtitleLanguage: "auto" },
      ready: true,
    });

    // Qwen3 bytes (988,000,000 = 942 MB) already include Silero VAD — must NOT add +644 KB again!
    render(<SubtitleSettings />);
    await waitFor(() =>
      expect(
        screen.getByText(/One-step prepare downloads the selected model \(qwen3-asr-0\.6b-int8\).*942 MB/),
      ).toBeTruthy(),
    );

    // Runtime button displays Ready and MUST be disabled so clicking it never triggers setupSpeechRuntime.
    const readyButtons = screen.getAllByRole("button", { name: "Ready" }) as HTMLButtonElement[];
    expect(readyButtons.length).toBe(1);
    expect(readyButtons[0]!.disabled).toBe(true);
    fireEvent.click(readyButtons[0]!);
    expect(Service.speechSetupRuntime).not.toHaveBeenCalled();
  });

  it("omits download size on one-step prepare when models list has not loaded yet", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechListModels).mockResolvedValueOnce([]);

    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("Prepare runtime & model")).toBeTruthy());
    // Must never display only runtimeBytes (~8.9 MB) as the total runtime + model download size.
    expect(screen.queryByText(/Prepare runtime & model \(8\.9 MB\)/)).toBeNull();
    expect(screen.queryByText(/One-step prepare downloads/)).toBeNull();
  });

  it("disables language select when qwen3-asr-0.6b-int8 is active", async () => {
    useSettings.setState({
      value: { ...defaultSettings, subtitleModel: "qwen3-asr-0.6b-int8", subtitleLanguage: "auto" },
      ready: true,
    });
    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("qwen3-asr-0.6b-int8")).toBeTruthy());
    const langSelect = screen.getByLabelText("Recognition language") as HTMLSelectElement;
    expect(langSelect.disabled).toBe(true);
    expect(langSelect.value).toBe("auto");

    const vadSelect = screen.getByLabelText("Speech detection sensitivity") as HTMLSelectElement;
    expect(vadSelect.disabled).toBe(true);
    expect(vadSelect.value).toBe("standard");
  });

  it("locks language select to yue for sensevoice-small-yue-int8 and enforces 2-8s segment limit", async () => {
    useSettings.setState({
      value: { ...defaultSettings, subtitleModel: "sensevoice-small-yue-int8", subtitleLanguage: "en", subtitleMaxSegmentSecs: 8, subtitleVADProfile: "high-recall" },
      ready: true,
    });
    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("sensevoice-small-yue-int8")).toBeTruthy());
    const langSelect = screen.getByLabelText("Recognition language") as HTMLSelectElement;
    expect(langSelect.disabled).toBe(true);
    expect(langSelect.value).toBe("yue");

    const vadSelect = screen.getByLabelText("Speech detection sensitivity") as HTMLSelectElement;
    expect(vadSelect.disabled).toBe(true);
    expect(vadSelect.value).toBe("standard");

    const segInput = screen.getByLabelText("Max caption duration (seconds)") as HTMLInputElement;
    expect(segInput.min).toBe("2");
    expect(segInput.max).toBe("8");
  });

  it("allows toggling speech detection sensitivity for default SenseVoice", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.updateSettings).mockImplementation(async (patch) => ({
      ...useSettings.getState().value,
      ...patch,
    }));

    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("sensevoice-small-int8")).toBeTruthy());
    const vadSelect = screen.getByLabelText("Speech detection sensitivity") as HTMLSelectElement;
    expect(vadSelect.disabled).toBe(false);
    expect(vadSelect.value).toBe("high-recall");

    fireEvent.change(vadSelect, { target: { value: "standard" } });
    await waitFor(() => expect(Service.updateSettings).toHaveBeenCalledWith({ subtitleVADProfile: "standard" }));
  });

  it("keeps speech detection sensitivity editable when dedicated live model is official SenseVoice", async () => {
    useSettings.setState({
      value: {
        ...defaultSettings,
        subtitleModel: "qwen3-asr-0.6b-int8",
        liveSubtitleModel: "sensevoice-small-int8",
        subtitleVADProfile: "high-recall",
      },
      ready: true,
    });
    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("qwen3-asr-0.6b-int8")).toBeTruthy());
    const vadSelect = screen.getByLabelText("Speech detection sensitivity") as HTMLSelectElement;
    expect(vadSelect.disabled).toBe(false);
    expect(vadSelect.value).toBe("high-recall");
  });

  it("focuses ffmpeg executable when FFmpeg check fails and allows native runtime setup without uv", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-arm64",
      platformSupported: true,
      ffmpegOk: false,
      ffmpegDetail: 'radio:subtitleFfmpeg: exec: "ffmpeg": executable file not found in $PATH',
      runtimeOk: false,
      runtimeDetail: "radio:subtitleRuntime: missing",
      runtimeBytes: 8_455_084,
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: false,
    });

    const { container } = render(<SubtitleSettings />);
    await waitFor(() =>
      expect(screen.getByText('exec: "ffmpeg": executable file not found in $PATH')).toBeTruthy(),
    );
    expect(screen.getByText("Built-in")).toBeTruthy();
    expect(screen.getByText("Optional · Unavailable")).toBeTruthy();
    expect(screen.getByText("Not ready")).toBeTruthy();
    expect(screen.getByText(/Your active speech model is already installed/)).toBeTruthy();

    // Native runtime setup must remain enabled without any external uv tool.
    const setupBtn = screen.getByText("Setup runtime") as HTMLButtonElement;
    expect(setupBtn.disabled).toBe(false);

    const details = container.querySelector("details") as HTMLDetailsElement;
    expect(details.open).toBe(false);

    fireEvent.click(screen.getByText("Configure executable paths"));
    expect(details.open).toBe(true);
    expect(document.activeElement).toBe(screen.getByLabelText("ffmpeg executable"));
  });

  it("shows failure retry action and triggers retry for failed prepare task", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechGetTaskProgress).mockResolvedValueOnce({
      revision: 3,
      kind: "prepare",
      modelId: "sensevoice-small-int8",
      stage: "failed",
      running: false,
      error: "radio:subtitleRuntime: network reset",
    });

    render(<SubtitleSettings />);
    await waitFor(() => expect(screen.getByText("Retry")).toBeTruthy());

    fireEvent.click(screen.getByText("Retry"));
    await waitFor(() => expect(Service.speechPrepare).toHaveBeenCalledWith("sensevoice-small-int8"));
  });

  it("suppresses separate runtime install guidance when lock is busy or runtime check was skipped", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg version 7.0",
      runtimeOk: false,
      runtimeUnchecked: true,
      runtimeDetail: "radio:subtitleBusy",
      runtimeBytes: 9_632_197,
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
    expect(screen.queryByText(/Your active speech model is already installed/)).toBeNull();
    unmount();

    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "darwin-amd64",
      platformSupported: true,
      ffmpegOk: true,
      ffmpegDetail: "ffmpeg version 7.0",
      runtimeOk: false,
      runtimeUnchecked: true,
      runtimeDetail: "open /data/speech/resources.lock: permission denied",
      runtimeBytes: 9_632_197,
      modelId: "sensevoice-small-int8",
      modelOk: false,
      ready: false,
    });

    render(<SubtitleSettings />);
    await waitFor(() =>
      expect(screen.getByText("open /data/speech/resources.lock: permission denied")).toBeTruthy(),
    );
    expect(screen.getByText("Not checked")).toBeTruthy();
    expect(screen.queryByText(/Your active speech model is already installed/)).toBeNull();
  });

  it("updates subtitle font size and font family presets with live preview", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.updateSettings).mockImplementation(async (patch) => ({
      ...useSettings.getState().value,
      ...patch,
    }));

    render(<SubtitleSettings />);
    const preview = screen.getByTestId("subtitle-style-preview");
    expect(preview.style.fontSize).toBe("14px");

    fireEvent.click(screen.getByLabelText("Increase subtitle font size"));
    await waitFor(() => expect(Service.updateSettings).toHaveBeenCalledWith({ subtitleFontSize: 15 }));
    await waitFor(() => expect(screen.getByTestId("subtitle-style-preview").style.fontSize).toBe("15px"));

    fireEvent.change(screen.getByLabelText("Subtitle font"), { target: { value: "serif" } });
    await waitFor(() => expect(Service.updateSettings).toHaveBeenCalledWith({ subtitleFontFamily: "serif" }));
    await waitFor(() => expect(screen.getByTestId("subtitle-style-preview").style.fontFamily).toContain("Georgia"));
  });
});
