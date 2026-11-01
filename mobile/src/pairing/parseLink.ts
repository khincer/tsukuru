// A string parser on purpose: React Native's URL polyfill is incomplete (hash support in particular).
// Failures are typed reasons only: the input, which carries the one-time code, is never echoed.
export type ParsedLink = { ok: true; base: string; code: string } | { ok: false; reason: "not_https" | "no_code" | "invalid" };

const SCHEME = /^([a-z][a-z0-9+.-]*):\/\//i;
const HOST = /^https:\/\/([^/?#\s]+)(?=[/?#]|$)/i;
const LINK = /^(https:\/\/[^/?#\s]+)\/?(?:\?[^#]*)?#code=([A-Za-z0-9-]{4,32})$/i;

export function parseLink(input: string): ParsedLink {
  const s = input.trim();
  const scheme = SCHEME.exec(s);
  if (!scheme) return { ok: false, reason: "invalid" };
  if (scheme[1].toLowerCase() !== "https") return { ok: false, reason: "not_https" };
  const host = HOST.exec(s);
  if (!host || host[1].includes("@")) return { ok: false, reason: "invalid" };
  const m = LINK.exec(s);
  return m ? { ok: true, base: m[1], code: m[2] } : { ok: false, reason: "no_code" };
}
