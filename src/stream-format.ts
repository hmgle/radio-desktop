export function isHlsURL(url: string) {
  return /\.m3u8?$/i.test(url.split(/[?#]/, 1)[0] ?? "");
}

// Correlation stays local. The relay verifies the original signed path and
// strips this prefix before interpreting any HLS delivery directives.
export function relayLoadURL(url: string, session: number, load: number) {
  const target = new URL(url);
  if (target.protocol !== "http:" || target.hostname !== "127.0.0.1" || !session) return url;
  target.pathname = `/play/${session}/${load}${target.pathname}`;
  return target.href;
}

export function mediaOrigin(url: string) {
  try {
    return new URL(url).origin;
  } catch {
    return "unknown";
  }
}
