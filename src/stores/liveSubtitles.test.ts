// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { buildCaptionFrame } from "../utils/captionPublisher";
import { computeCueKey } from "../utils/subtitles";
import { EMPTY_LIVE_STATE, useLiveSubtitles } from "./liveSubtitles";

describe("live radio subtitles store and caption frame", () => {
  it("builds desktop overlay CaptionFrame with live cues and bilingual translations", () => {
    const cues = [
      { startMs: 1000, endMs: 4000, text: "Welcome to BBC World Service" },
      { startMs: 4200, endMs: 7500, text: "Here are the top headlines" },
    ];
    const key0 = computeCueKey(cues[0]!);
    const frame = buildCaptionFrame({
      publisherId: 1,
      seq: 1,
      episodeId: "live:42",
      title: "BBC World Service",
      playing: true,
      positionMs: 2200,
      rate: 1,
      cues,
      loading: false,
      error: "",
      job: null,
      translationMode: "bilingual",
      translationEntries: {
        [key0]: "欢迎收听 BBC 国际台",
      },
    });
    expect(frame.episodeId).toBe("live:42");
    expect(frame.status).toBe("ready");
    expect(frame.clock.positionMs).toBe(2200);
    expect(frame.clock.playing).toBe(true);
    expect(frame.cues).toHaveLength(2);
    expect(frame.translatedCues?.[0]).toBe("欢迎收听 BBC 国际台");
  });

  it("tracks overflow notice dismissal cleanly", () => {
    useLiveSubtitles.setState({
      state: { ...EMPTY_LIVE_STATE, active: true, overflowCount: 1 },
      overflowNoticeAt: Date.now(),
    });
    expect(useLiveSubtitles.getState().overflowNoticeAt).toBeGreaterThan(0);
    useLiveSubtitles.getState().dismissOverflowNotice();
    expect(useLiveSubtitles.getState().overflowNoticeAt).toBe(0);
    useLiveSubtitles.setState({ state: EMPTY_LIVE_STATE });
  });
});
