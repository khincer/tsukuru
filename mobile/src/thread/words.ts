// The thread's fixed words, as on web (ProjectScreens.tsx). Pure.
import type { components } from "../api/schema";
import { providerLabel } from "../projects/model";

type Session = components["schemas"]["Session"];

// What one agent is doing now, a glyph beside a word (design.md §11). Waiting outranks working, and a
// status never seen is the absence of one, so it carries no glyph.
export function stateWord(waiting: boolean, value: string): { text: string; live: boolean } {
  if (waiting) return { text: "◐ Waiting", live: true };
  if (value === "busy") return { text: "● Working", live: true };
  if (value === "idle") return { text: "○ Idle", live: false };
  return { text: "Status unknown", live: false };
}

// A session's name where a provider alone would be ambiguous: its provider, unless two sessions here
// share one, then its title.
export function namer(sessions: Session[]): (s: Session) => string {
  const count = new Map<string, number>();
  for (const s of sessions) count.set(s.provider, (count.get(s.provider) ?? 0) + 1);
  return (s) => ((count.get(s.provider) ?? 0) > 1 ? s.title || s.id : providerLabel(s.provider));
}

export const waitingNow = (n: number): string => (n === 1 ? "One is waiting now." : `${n} are waiting now.`);

export const NOTHING_WAITED = "Nothing waited on you.";

// "a · b · c", leaving out the parts that are null: a zero count says nothing.
export const facts = (parts: Array<string | null>): string => parts.filter((p): p is string => p !== null).join(" · ");
