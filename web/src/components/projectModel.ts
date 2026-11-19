import type { components } from '../api/schema'

type Session = components['schemas']['Session']
type Approval = components['schemas']['Approval']
type ProjectSummary = components['schemas']['ProjectSummary']

export type Status = Record<string, { value: string }>

export const plural = (n: number, one: string, many: string): string => `${n} ${n === 1 ? one : many}`

// What one project is doing right now, derived from the held snapshot and the stream, so a status
// event moves a cell without a refetch. Membership is the Node's: Session.project and
// Approval.project name the Tsukuru project. project_id is the provider's own stamp and is never read.
export interface ProjectView {
  project: ProjectSummary
  sessions: Session[]
  /** Sessions per provider, in first-seen order. */
  providers: Array<[string, number]>
  /** Pending approvals of this project, including those of a session not loaded yet. */
  approvals: Approval[]
  /** Session ids with a pending approval. */
  waitingIds: Set<string>
  /** Busy sessions. */
  working: number
  size: 'large' | 'wide' | 'small'
}

// The thresholds (recorded in docs/superpowers/plans/2026-11-09-project-web-ui.md): a pending
// approval makes the project the large cell, a busy session a wide one, anything else is quiet.
export function viewOf(project: ProjectSummary, sessions: Session[], status: Status, approvals: Approval[]): ProjectView {
  const mine = sessions.filter((s) => s.project === project.id)
  const asks = approvals.filter((a) => a.project === project.id)
  const providers = new Map<string, number>()
  for (const s of mine) providers.set(s.provider, (providers.get(s.provider) ?? 0) + 1)
  const working = mine.filter((s) => (status[s.id]?.value ?? s.status) === 'busy').length
  const size = asks.length > 0 ? 'large' : working > 0 ? 'wide' : 'small'
  return {
    project,
    sessions: mine,
    providers: [...providers.entries()],
    approvals: asks,
    waitingIds: new Set(asks.map((a) => a.session_id)),
    working,
    size,
  }
}

const RANK = { large: 0, wide: 1, small: 2 } as const

// Waiting, then working, then quiet. Array.prototype.sort is stable, so inside a group the Node's
// order (oldest first) holds and the grid does not reshuffle under the operator on a refetch.
export function projectViews(
  projects: ProjectSummary[],
  sessions: Session[],
  status: Status,
  approvals: Approval[],
): ProjectView[] {
  return projects.map((p) => viewOf(p, sessions, status, approvals)).sort((a, b) => RANK[a.size] - RANK[b.size])
}

// The sessions worth a glance first: waiting, then working, then the most recently updated.
export function urgent(view: ProjectView, status: Status): Session[] {
  const score = (s: Session) =>
    view.waitingIds.has(s.id) ? 0 : (status[s.id]?.value ?? s.status) === 'busy' ? 1 : 2
  return [...view.sessions].sort((a, b) => score(a) - score(b) || b.updated - a.updated)
}

// Session.updated is the provider's time: milliseconds since the epoch for Claude and OpenCode. A
// value that small enough to be seconds is read as seconds; 0 means the provider gave none.
export function age(updated: number, now = Date.now()): string {
  if (!updated) return ''
  const ms = updated < 1e11 ? updated * 1000 : updated
  const s = Math.max(0, Math.round((now - ms) / 1000))
  if (s < 60) return 'just now'
  if (s < 3600) return `${Math.floor(s / 60)}m ago`
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`
  return `${Math.floor(s / 86400)}d ago`
}

// Where a session works, relative to its project folder: "" for the folder itself, else the
// subfolder. A directory outside the folder (which membership rules out) is shown whole.
export function subfolder(dir: string, root: string): string {
  const norm = (p: string) => p.replace(/[\\/]+$/, '')
  const d = norm(dir)
  const r = norm(root)
  const windows = /^[A-Za-z]:/.test(r) || r.includes('\\')
  const same = (a: string, b: string) => (windows ? a.toLowerCase() === b.toLowerCase() : a === b)
  if (same(d, r)) return ''
  const head = d.slice(0, r.length)
  const sep = d.charAt(r.length)
  if (same(head, r) && (sep === '/' || sep === '\\')) return d.slice(r.length + 1)
  return dir
}
