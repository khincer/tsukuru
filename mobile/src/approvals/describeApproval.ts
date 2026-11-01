// Ported from web/src/components/SessionScreen.tsx (describeApproval, replyNote and the word
// lists they use). Pure: the payload is whatever the provider sent, so every value stays a string.
import type { components } from "../api/schema";

type Approval = components["schemas"]["Approval"];
type CommandState = components["schemas"]["CommandState"];

export type Risk = "high" | "elevated" | "routine" | "unknown";

export interface ApprovalFacts {
  /** What will happen, in the provider's own words, or null when it said nothing. */
  action: string | null;
  /** Why the agent wants it. */
  reason: string | null;
  /** The files or directory it touches, when the payload named any. */
  targets: string[];
  risk: Risk;
  /** The words in the action that raised the risk. Empty when nothing did. */
  markers: string[];
}

// Field names are the provider's. A key that is not listed is not guessed at.
const ACTION_KEYS = ["command", "action", "pattern", "cmd", "tool", "title", "name"];
const REASON_KEYS = ["reason", "why", "message", "description", "explanation"];
// `resources` is the OpenCode 2.x shape: the command lines or paths `action` applies to.
const TARGET_KEYS = ["cwd", "directory", "dir", "path", "paths", "file", "files", "resources"];

const RISKY = [
  "rm -rf",
  "sudo",
  "drop table",
  "drop database",
  "truncate",
  "delete",
  "chmod",
  "mkfs",
  "git push --force",
  "--force",
  "kill",
  "shutdown",
];
const ELEVATED = ["write", "edit", "create", "install", "migrate", "commit", "push", "apply", "update", "rename", "remove"];

// Substring matching on the command line: a harmless command containing `delete` is one false
// alarm the reader reads past, cheaper than a per-tool command list kept in step with every provider.
export function describeApproval(approval: Approval): ApprovalFacts {
  const raw = approval.raw ?? {};
  const first = (keys: string[]): string | null => {
    for (const key of keys) {
      const value = raw[key];
      if (typeof value === "string" && value.trim()) return value.trim();
    }
    return null;
  };
  const action = first(ACTION_KEYS);
  const reason = first(REASON_KEYS);

  const targets: string[] = [];
  for (const key of TARGET_KEYS) {
    const value = raw[key];
    for (const item of Array.isArray(value) ? value : [value]) {
      if (typeof item === "string" && item.trim()) targets.push(item.trim());
    }
  }

  const resources = (Array.isArray(raw.resources) ? raw.resources : [raw.resources]).filter(
    (item): item is string => typeof item === "string" && item.trim() !== "",
  );
  const line = [action ?? "", ...resources].join("\n").toLowerCase();
  const matched = RISKY.filter((word) => line.includes(word));
  const touched = ELEVATED.filter((word) => line.includes(word));
  const risk: Risk =
    action === null && resources.length === 0 ? "unknown" : matched.length ? "high" : touched.length ? "elevated" : "routine";

  return { action, reason, targets: [...new Set(targets)], risk, markers: matched.length ? matched : touched };
}

export const SENT_TEXT = "Sent, awaiting the result.";

export interface ReplyNote {
  tone: "info" | "error";
  text: string;
}

// The command state AT RESPONSE TIME. Only a rejection the Node made for itself and a failed
// command are worth reporting; the real outcome arrives on the stream.
export function replyNote(state: CommandState, reason?: string): ReplyNote {
  if (state === "REJECTED" && reason === "already_resolved") {
    return { tone: "info", text: "Already resolved — the answer was already in." };
  }
  if (state === "FAILED") {
    return { tone: "error", text: reason ? `The reply failed: ${reason}.` : "The reply failed." };
  }
  return { tone: "info", text: SENT_TEXT };
}
