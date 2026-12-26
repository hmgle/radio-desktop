// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Station, StationSource } from "../mygo";
import { Service } from "../mygo";
import { useRadio } from "../store";
import { StationSubscriptionsView } from "./StationSubscriptionsView";
import { SubscribeM3UDialog } from "./SubscribeM3UDialog";

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({
  Service: {
    listStationSources: vi.fn(),
    previewStationSource: vi.fn(),
    subscribeStationSource: vi.fn(),
    refreshStationSource: vi.fn(),
    setStationSourceAutoRefresh: vi.fn(),
    unsubscribeStationSource: vi.fn(),
    search: vi.fn(),
    setLastSource: vi.fn(),
    playStation: vi.fn(),
    addFavorite: vi.fn(),
    removeFavorite: vi.fn(),
  },
  events: {},
}));

const sampleSource: StationSource = {
  id: "src-1",
  name: "National Radio",
  url: "https://example.org/radio.m3u?v=1",
  autoRefresh: true,
  stationCount: 2,
  lastSyncedAt: 1700000000,
  lastError: "",
  failures: 0,
  createdAt: 1700000000,
};

const sampleStation: Station = {
  stationuuid: "sub-1",
  name: "Voice of China",
  url: "https://example.org/voc.m3u8",
  url_resolved: "",
  homepage: "",
  favicon: "https://example.org/voc.webp",
  country: "",
  countrycode: "",
  state: "",
  language: "",
  languagecodes: "",
  tags: "National",
  tagsList: ["national"],
  codec: "",
  bitrate: 0,
  hls: 1,
  votes: 0,
  clickcount: 0,
  custom: false,
  favorite: false,
  inactive: false,
  sourceId: "src-1",
  sourceOrder: 1,
  sourceGroup: "National",
};

describe("SubscribeM3UDialog & StationSubscriptionsView", () => {
  afterEach(() => {
    cleanup();
  });

  beforeEach(() => {
    vi.clearAllMocks();
    vi.stubGlobal("IntersectionObserver", class {
      observe = vi.fn();
      disconnect = vi.fn();
    });
    vi.stubGlobal("CSS", { escape: (value: string) => value });
    Element.prototype.scrollIntoView = vi.fn();
    vi.mocked(Service.setLastSource).mockResolvedValue(undefined);
    vi.mocked(Service.listStationSources).mockResolvedValue([sampleSource]);
    vi.mocked(Service.search).mockResolvedValue({ total: 1, items: [sampleStation] });
    useRadio.setState({
      source: "subscriptions",
      stationSources: [sampleSource],
      selectedSourceId: sampleSource.id,
      stationSourcesLoading: false,
      refreshingSourceIds: {},
      items: [sampleStation],
      total: 1,
      loading: false,
      loadingMore: false,
      searchError: "",
      query: "",
      dialog: null,
    });
  });

  it("previews and subscribes to a new M3U playlist with daily auto-refresh toggle", async () => {
    vi.mocked(Service.previewStationSource).mockResolvedValue({
      url: "https://example.org/new.m3u",
      suggestedName: "new",
      stationCount: 6,
    });
    vi.mocked(Service.subscribeStationSource).mockResolvedValue({
      ...sampleSource,
      id: "src-2",
      name: "My M3U",
      url: "https://example.org/new.m3u",
      autoRefresh: false,
      stationCount: 6,
    });

    const onClose = vi.fn();
    render(<SubscribeM3UDialog onClose={onClose} />);

    fireEvent.change(screen.getByLabelText(/Playlist URL/i), {
      target: { value: "https://example.org/new.m3u" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^Preview$/i }));

    await screen.findByText(/6 stations found/i);
    fireEvent.change(screen.getByLabelText(/Subscription name/i), {
      target: { value: "My M3U" },
    });
    fireEvent.click(screen.getByLabelText(/Auto-refresh daily/i));
    fireEvent.click(screen.getByRole("button", { name: /^Subscribe$/i }));

    await waitFor(() => {
      expect(Service.subscribeStationSource).toHaveBeenCalledWith("My M3U", "https://example.org/new.m3u", false);
      expect(onClose).toHaveBeenCalled();
    });
  });

  it("locates an existing subscription on duplicate URL without creating a duplicate", async () => {
    vi.mocked(Service.previewStationSource).mockResolvedValue({
      url: sampleSource.url,
      suggestedName: sampleSource.name,
      stationCount: sampleSource.stationCount,
      existingSource: sampleSource,
    });

    const onClose = vi.fn();
    render(<SubscribeM3UDialog onClose={onClose} />);

    fireEvent.change(screen.getByLabelText(/Playlist URL/i), {
      target: { value: sampleSource.url },
    });
    fireEvent.click(screen.getByRole("button", { name: /^Preview$/i }));

    await screen.findByText(/already subscribed/i);
    fireEvent.click(screen.getByRole("button", { name: /Open existing/i }));

    expect(Service.subscribeStationSource).not.toHaveBeenCalled();
    expect(useRadio.getState().selectedSourceId).toBe(sampleSource.id);
    expect(onClose).toHaveBeenCalled();
  });

  it("renders subscribed stations without custom-delete button and supports refresh, auto-refresh toggle, and unsubscribe", async () => {
    vi.mocked(Service.refreshStationSource).mockResolvedValue(sampleSource);
    vi.mocked(Service.setStationSourceAutoRefresh).mockResolvedValue({ ...sampleSource, autoRefresh: false });
    vi.mocked(Service.unsubscribeStationSource).mockResolvedValue(undefined);

    render(<StationSubscriptionsView />);

    expect(screen.getByText("Voice of China")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Delete custom station/i })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /^Refresh$/i }));
    await waitFor(() => expect(Service.refreshStationSource).toHaveBeenCalledWith("src-1"));

    fireEvent.click(screen.getByLabelText(/Auto-refresh daily/i));
    await waitFor(() => expect(Service.setStationSourceAutoRefresh).toHaveBeenCalledWith("src-1", false));

    fireEvent.click(screen.getByRole("button", { name: /^Unsubscribe$/i }));
    fireEvent.click(screen.getByRole("button", { name: /^Unsubscribe$/i }));
    await waitFor(() => expect(Service.unsubscribeStationSource).toHaveBeenCalledWith("src-1"));
  });
});
