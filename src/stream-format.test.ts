import { expect, it } from "vitest";
import { isHlsURL, mediaOrigin, relayLoadURL } from "./stream-format";

it.each(["https://a/live.m3u", "https://a/live.M3U?token=1", "https://a/live.m3u8#live"])("recognizes the HLS playlist URL %s", (url) => {
  expect(isHlsURL(url)).toBe(true);
});

it.each(["https://a/live.m3u80", "https://a/live.m3u/segment", "https://a/live.mp3?token=a.m3u8"])("does not classify %s as a playlist", (url) => {
  expect(isHlsURL(url)).toBe(false);
});

it("keeps the signed relay path intact and logs only origins", () => {
  const base = "http://127.0.0.1:1234";
  const signed = base + "/token/encoded/media";
  expect(relayLoadURL(signed, 4, 5)).toBe(base + "/play/4/5/token/encoded/media");
  expect(mediaOrigin(signed)).toBe(base);
  expect(mediaOrigin("https://a/b?secret=1")).toBe("https://a");
  expect(mediaOrigin("bad url?secret")).toBe("unknown");
});
