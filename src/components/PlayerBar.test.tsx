// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { PlayerBar } from "./PlayerBar";
import { useRadio } from "../store";
import { player } from "../player";
import type { Station } from "../mygo";

vi.mock("../player", () => ({ player: { stop: vi.fn() } }));
vi.mock("../mygo", () => ({ Service: {}, events: {} }));
afterEach(cleanup);

it("stops a connecting stream while keeping its station selected", () => {
  const station = { stationuuid: "test", name: "Test" } as Station;
  useRadio.setState({ station, playState: "connecting", sessionId: 3 });
  render(<PlayerBar />);
  fireEvent.click(screen.getByRole("button", { name: "Stop playback" }));
  expect(player.stop).toHaveBeenCalledOnce();
  expect(useRadio.getState().sessionId).toBe(0);
  expect(useRadio.getState().station).toBe(station);

  act(() => useRadio.setState({ station: null, playState: "idle", nowPlayingOpen: false }));
  fireEvent.click(screen.getByTitle("View station details"));
  expect(useRadio.getState().nowPlayingOpen).toBe(false);
});

it("shows Preview label and hides CC subtitle toggle for ephemeral podcast playback", () => {
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: {
      id: "ephemeral:1",
      feedId: "",
      title: "Preview Ep",
      description: "",
      url: "https://example.test/ep.mp3",
      positionMs: 0,
      durationMs: 300_000,
      completed: false,
      sourceOrder: 0,
      feedTitle: "Preview Show",
      feedAuthor: "Host",
      feedImage: "",
      saved: false,
      queued: false,
      inInbox: false,
      offlineAvailable: false,
    },
    podcastEphemeral: true,
    playState: "playing",
    sessionId: 5,
  });
  render(<PlayerBar />);
  expect(screen.getByText("Preview Show · Preview")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Toggle live subtitles" })).toBeNull();
});
