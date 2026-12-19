import { describe, expect, it } from "vitest";
import {
  buildPodcastEpisodeShareLink,
  buildPodcastEpisodeShareText,
  buildPodcastShowShareLink,
  buildStationShareLink,
  buildStationShareText,
} from "./shareLink";

describe("shareLink builders", () => {
  it("builds directory station links using UUID and never leaks custom-* UUIDs", () => {
    const dir = buildStationShareLink({
      stationuuid: "11111111-1111-1111-1111-111111111111",
      name: "Jazz FM",
      url: "https://jazz.example.com/live",
      url_resolved: "",
      homepage: "https://jazz.example.com",
      custom: false,
    });
    expect(dir).toBe("radiodesktop://station/11111111-1111-1111-1111-111111111111");

    const custom = buildStationShareLink({
      stationuuid: "custom-deadbeef1234",
      name: "My Custom",
      url: "https://custom.example.com/stream.mp3",
      url_resolved: "",
      homepage: "",
      custom: true,
    });
    expect(custom).not.toContain("custom-deadbeef1234");
    expect(custom).toContain("radiodesktop://station/custom?");
    expect(custom).toContain("name=My+Custom");
    expect(custom).toContain("url=https%3A%2F%2Fcustom.example.com%2Fstream.mp3");

    const text = buildStationShareText({
      stationuuid: "11111111-1111-1111-1111-111111111111",
      name: "Jazz FM",
      url: "https://jazz.example.com/live",
      url_resolved: "",
      homepage: "https://jazz.example.com",
      custom: false,
    });
    expect(text).toContain("Jazz FM");
    expect(text).toContain(dir);
    expect(text).toContain("https://jazz.example.com");
  });

  it("builds podcast show and episode links with guid/enclosure split and integer seconds", () => {
    const show = buildPodcastShowShareLink("https://feeds.example.com/rss.xml", "https://podcasts.apple.com/us/podcast/id1");
    expect(show).toContain("radiodesktop://podcast/show?");
    expect(show).toContain("feed=https%3A%2F%2Ffeeds.example.com%2Frss.xml");
    expect(show).toContain("fallback=https%3A%2F%2Fpodcasts.apple.com%2Fus%2Fpodcast%2Fid1");

    const epWithGuid = buildPodcastEpisodeShareLink({
      feedUrl: "https://feeds.example.com/rss.xml",
      episode: {
        title: "Ep 1",
        guid: "guid-123",
        url: "https://cdn.example.com/ep1.mp3",
        website: "https://example.com/ep1",
        feedTitle: "Great Show",
      },
      timestampSec: 754.9,
    });
    expect(epWithGuid).toContain("guid=guid-123");
    expect(epWithGuid).not.toContain("enclosure=");
    expect(epWithGuid).toContain("t=754");

    const epNoGuid = buildPodcastEpisodeShareLink({
      feedUrl: "https://feeds.example.com/rss.xml",
      episode: {
        title: "Ep 2",
        guid: "",
        url: "https://cdn.example.com/ep2.mp3",
        website: "",
      },
    });
    expect(epNoGuid).not.toContain("guid=");
    expect(epNoGuid).toContain("enclosure=https%3A%2F%2Fcdn.example.com%2Fep2.mp3");
    expect(epNoGuid).not.toContain("t=");

    const text = buildPodcastEpisodeShareText({
      feedUrl: "https://feeds.example.com/rss.xml",
      episode: {
        title: "Ep 1",
        guid: "guid-123",
        url: "https://cdn.example.com/ep1.mp3",
        website: "https://example.com/ep1",
        feedTitle: "Great Show",
      },
      timestampSec: 754,
    });
    expect(text).toContain("Ep 1 — Great Show @ 12:34");
    expect(text).toContain(epWithGuid);
    expect(text).toContain("https://example.com/ep1");
  });
});
