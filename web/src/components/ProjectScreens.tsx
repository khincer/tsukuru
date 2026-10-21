import type { ReactNode } from 'react'
import type { components } from '../api/schema'
import { projectHref, sessionHref } from '../route'

type Session = components['schemas']['Session']
type Approval = components['schemas']['Approval']

export interface Project {
  id: string
  name: string
  sessions: Session[]
}

// The Node sends no projects: a project is the distinct project_id of the sessions we hold. An
// empty id is a real bucket (a session with no project) and needs a name, or the heading is blank.
export const projectName = (id: string): string => id || '(no project)'

// First-seen order, so the index does not reshuffle under the operator on every refetch.
export function groupProjects(sessions: Session[]): Project[] {
  const byId = new Map<string, Project>()
  for (const s of sessions) {
    const found = byId.get(s.project_id)
    if (found) found.sessions.push(s)
    else byId.set(s.project_id, { id: s.project_id, name: projectName(s.project_id), sessions: [s] })
  }
  return [...byId.values()]
}

// design.md 11: a glyph beside the word, never colour on its own. `unknown` is the absence of a
// status rather than a state, so it carries no glyph. The command states are keyed by the
// protocol's own words so the outcome banner reads from this table too, instead of a literal per
// call site: one glyph for everything that is neither done nor a fault, one for the completion, one
// for the fault. A cancelled or rejected command is a stopped one, not a broken one, so it keeps the
// half glyph rather than borrowing the ×.
export const GLYPH: Record<string, string> = {
  busy: '●',
  idle: '○',
  REQUESTED: '◐',
  ACCEPTED: '◐',
  DISPATCHED: '◐',
  ACKNOWLEDGED: '◐',
  EXECUTING: '◐',
  CANCELLED: '◐',
  REJECTED: '◐',
  SUCCEEDED: '✓',
  FAILED: '×',
}

export function StatusBadge({ value }: { value: string }) {
  return (
    <span className="badge" data-state={value}>
      <span className="glyph" aria-hidden="true">
        {GLYPH[value] ?? ''}
      </span>
      <span>{value}</span>
    </span>
  )
}

export function ProjectsScreen({ projects }: { projects: Project[] }) {
  return (
    <ul className="list">
      {projects.map((p) => (
        <li className="row" key={p.id}>
          {/* An empty id cannot round-trip through a hash (parseRoute reads it as the index), so
              that row is a name, not a link. */}
          {p.id ? (
            <a className="row-link" href={projectHref(p.id)}>
              {p.name}
            </a>
          ) : (
            <span className="row-link">{p.name}</span>
          )}
        </li>
      ))}
    </ul>
  )
}

export function ProjectScreen({
  project,
  status,
  approvals,
  showRoot = false,
  children,
}: {
  project: Project
  status: Record<string, { value: string }>
  approvals: Approval[]
  showRoot?: boolean
  children?: ReactNode
}) {
  // The Node owns the pending rule, so this only counts what the snapshot says: nothing is derived
  // from the events that may have changed it.
  const pending = new Map<string, number>()
  for (const a of approvals) pending.set(a.session_id, (pending.get(a.session_id) ?? 0) + 1)
  const rows = project.sessions.map((s) => ({ session: s, n: pending.get(s.id) ?? 0 }))

  return (
    <section className="project">
      <div className="project-head">
        <h2 className="project-name">{project.name}</h2>
        {showRoot ? (
          <a className="link" href="#/">
            Projects
          </a>
        ) : null}
      </div>
      <ul className="list">
        {rows.map(({ session: s, n }) => (
          <li className="row" key={s.id}>
            <a className="row-link" href={sessionHref(s.id)}>
              {/* text, never markup: both are whatever the provider put there */}
              <span className="row-title">{s.title}</span>
              <span className="row-dir">{s.directory}</span>
            </a>
            <StatusBadge value={status[s.id]?.value ?? 'unknown'} />
            {n > 0 ? <span className="count">{n} pending</span> : null}
          </li>
        ))}
      </ul>
      {children}
    </section>
  )
}
