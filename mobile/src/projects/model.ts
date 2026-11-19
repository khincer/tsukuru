// Ported from web/src/components/projectModel.ts. Difference: statuses are the inbox's flat
// session id -> status map.
import type { components } from "../api/schema";

type Session = components["schemas"]["Session"];
type Approval = components["schemas"]["Approval"];
type ProjectSummary = components["schemas"]["ProjectSummary"];

export type Statuses = Readonly<Record<string, string>>;

export const plural = (n: number, one: string, many: string): string => `${n} ${n === 1 ? one : many}`;

const LABELS: Record<string, string> = { claude: "Claude", opencode: "OpenCode", codex: "Codex", fake: "Fake" };

// A provider's word; an unknown name is shown as the text the Node sent.
export const providerLabel = (name: string): string => LABELS[name] ?? name;

export const statusOf = (s: Session, statuses: Statuses): string => statuses[s.id] ?? s.status;

// What one project is doing right now, derived from the held snapshot and the stream, so a status
// event moves a row without a refetch. Membership is the Node's: Session.project and
// Approval.project name the Tsukuru project. project_id is the provider's own stamp and is never read.
export type ProjectView = {
  project: ProjectSummary;
  sessions: Session[];
  // sessions per provider, in first-seen order
  providers: Array<[string, number]>;
  // pending approvals of this project, including those of a session not loaded yet
  approvals: Approval[];
  waiting: number;
  // busy sessions
  working: number;
};

export function viewOf(project: ProjectSummary, sessions: Session[], statuses: Statuses, approvals: Approval[]): ProjectView {
  const mine = sessions.filter((s) => s.project === project.id);
  const asks = approvals.filter((a) => a.project === project.id);
  const providers = new Map<string, number>();
  for (const s of mine) providers.set(s.provider, (providers.get(s.provider) ?? 0) + 1);
  return {
    project,
    sessions: mine,
    providers: [...providers.entries()],
    approvals: asks,
    waiting: asks.length,
    working: mine.filter((s) => statusOf(s, statuses) === "busy").length,
  };
}

const rank = (v: ProjectView) => (v.waiting > 0 ? 0 : v.working > 0 ? 1 : 2);

// Waiting, then working, then quiet. Array.prototype.sort is stable, so inside a group the Node's
// order (oldest first) holds and the list does not reshuffle under the operator on a refetch.
export function projectViews(projects: ProjectSummary[], sessions: Session[], statuses: Statuses, approvals: Approval[]): ProjectView[] {
  return projects.map((p) => viewOf(p, sessions, statuses, approvals)).sort((a, b) => rank(a) - rank(b));
}

// Session.updated is the provider's time: milliseconds since the epoch for Claude and OpenCode. A
// value small enough to be seconds is read as seconds; 0 means the provider gave none.
export function age(updated: number, now = Date.now()): string {
  if (!updated) return "";
  const ms = updated < 1e11 ? updated * 1000 : updated;
  const s = Math.max(0, Math.round((now - ms) / 1000));
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

// Where a session works, relative to its project folder: "" for the folder itself, else the
// subfolder. A directory outside the folder (which membership rules out) is shown whole.
export function subfolder(dir: string, root: string): string {
  const norm = (p: string) => p.replace(/[\\/]+$/, "");
  const d = norm(dir);
  const r = norm(root);
  const windows = /^[A-Za-z]:/.test(r) || r.includes("\\");
  const same = (a: string, b: string) => (windows ? a.toLowerCase() === b.toLowerCase() : a === b);
  if (same(d, r)) return "";
  const head = d.slice(0, r.length);
  const sep = d.charAt(r.length);
  if (same(head, r) && (sep === "/" || sep === "\\")) return d.slice(r.length + 1);
  return dir;
}
