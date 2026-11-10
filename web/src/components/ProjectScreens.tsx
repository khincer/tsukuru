import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, ApiError, type GitStatus, type ProjectSummary, type RepoSummary } from '../api/client'
import type { components } from '../api/schema'
import { sessionHref } from '../route'
import { parseDiff } from '../state/diff'
import { age, plural, subfolder, type Status } from './projectModel'
import { BackIcon, FolderIcon, GitHubIcon, GitIcon, PencilIcon, PlusIcon, ProviderBadge, TrashIcon } from './icons'
import { NewSessionSheet } from './NewSession'
import { Approvals, ChangesTab, chronicle, Feed } from './SessionScreen'
import { errorText } from './ui'

type Session = components['schemas']['Session']
type Approval = components['schemas']['Approval']
type Event = components['schemas']['Event']

// A registered project with the sessions the Node put in it (Session.project).
export interface Project {
  id: string
  name: string
  sessions: Session[]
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

// How much of the chronicle the overview holds: its top, never the whole of it (design.md 14.1).
const RECENT = 5

const NAME_MAX = 80

// The Node's words for a refused rename or remove are not shown: they are fixed per code here.
function editError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 400) return 'That name was refused: use 1 to 80 characters.'
    if (e.status === 404) return 'This project is no longer registered.'
  }
  return errorText(e)
}

// design.md 9: the project overview is a bento grid. The cells are in the 9 order, which is also the
// 20 priority order and the DOM order, so the one-column collapse reads attention, sessions, then what
// changed. The command trace stays outside the grid as a sequence.
export function ProjectScreen({
  project,
  sessions,
  status,
  approvals,
  events,
  refetch,
  onChanged,
  onRemoved,
  onStarted,
  children,
}: {
  project: ProjectSummary
  /** The sessions the Node put in this project. */
  sessions: Session[]
  status: Status
  /** Every pending approval; this screen keeps the ones whose project is this one. */
  approvals: Approval[]
  events: Event[]
  refetch: () => void
  /** The project was renamed: re-read the list. */
  onChanged: () => void
  /** The project was removed: leave the screen. */
  onRemoved: () => void
  /** A session was started here: open it. */
  onStarted: (sessionId: string) => void | Promise<void>
  children?: ReactNode
}) {
  const [repo, setRepo] = useState<RepoSummary | null>(null)
  const [repoError, setRepoError] = useState<string | null>(null)
  const [sheet, setSheet] = useState(false)
  const opener = useRef<HTMLButtonElement>(null)
  const closeSheet = () => {
    setSheet(false)
    opener.current?.focus()
  }

  useEffect(() => {
    let stale = false
    setRepo(null)
    setRepoError(null)
    api
      .repo(project.id)
      .then((r) => {
        if (!stale) setRepo(r)
      })
      .catch((reason: unknown) => {
        if (!stale) setRepoError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [project.id])

  // The Node owns the pending rule: this only counts what the snapshot says.
  const mine = approvals.filter((a) => a.project === project.id)
  const ids = new Set(sessions.map((s) => s.id))
  const pending = new Map<string, number>()
  for (const a of mine) pending.set(a.session_id, (pending.get(a.session_id) ?? 0) + 1)
  const orphans = mine.filter((a) => !ids.has(a.session_id)).length
  const waiting = pending.size
  const working = sessions.filter((s) => (status[s.id]?.value ?? s.status) === 'busy').length
  const recent = chronicle(events.filter((e) => e.session_id !== undefined && ids.has(e.session_id))).slice(-RECENT)

  return (
    <section className="project">
      <ProjectHeader
        project={project}
        onChanged={onChanged}
        onRemoved={onRemoved}
        actions={
          <>
            <RepositoryButton repo={repo} error={repoError} />
            <button
              type="button"
              className="button button--icon"
              ref={opener}
              aria-label="New session"
              title="New session"
              aria-expanded={sheet}
              onClick={() => setSheet((open) => !open)}
            >
              <PlusIcon size={18} />
            </button>
          </>
        }
      >
        <p className="project-summary">
          {repo?.branch ? (
            <span className="project-branch">
              <GitIcon size={14} />
              <span>{repo.branch}</span>
            </span>
          ) : null}
          <span>{`${plural(sessions.length, 'session', 'sessions')} · ${waiting} waiting · ${working} working`}</span>
        </p>
      </ProjectHeader>
      {sheet ? <NewSessionSheet projectId={project.id} onCancel={closeSheet} onStarted={onStarted} /> : null}
      <div className="bento">
        <section
          className={mine.length > 0 ? 'cell cell--wide' : 'cell'}
          aria-label="Attention"
          {...(mine.length > 0 ? { 'data-attention': 'true' } : {})}
        >
          <h3 className="cell-name">Attention</h3>
          {mine.length === 0 ? <p className="meta">Nothing is waiting.</p> : null}
          {sessions.map((s) => (
            <Approvals
              key={s.id}
              rows={mine.filter((a) => a.session_id === s.id)}
              session={s}
              events={events}
              refetch={refetch}
              projectName={project.name}
              title={
                <a className="link" href={sessionHref(s.id)}>
                  {s.title || s.id}
                </a>
              }
            />
          ))}
          {orphans > 0 ? <p className="meta">{`${orphans} pending for a session not loaded yet`}</p> : null}
        </section>
        <section className={sessions.length > 0 ? 'cell cell--large' : 'cell'} aria-label="Sessions">
          <h3 className="cell-name">Sessions</h3>
          {sessions.length === 0 ? (
            <>
              <p className="lede">The project is quiet.</p>
              <p className="meta">No agent has worked in this folder yet.</p>
            </>
          ) : (
            <ul className="list">
              {sessions.map((s) => {
                const sub = subfolder(s.directory, project.path)
                const n = pending.get(s.id) ?? 0
                const when = age(s.updated)
                return (
                  <li className="row" key={s.id}>
                    <a className="row-link" href={sessionHref(s.id)}>
                      {/* text, never markup: both are whatever the provider put there */}
                      <span className="row-title">{s.title || s.id}</span>
                      {sub ? <span className="row-dir">{sub}</span> : null}
                    </a>
                    <ProviderBadge name={s.provider} />
                    <StatusBadge value={status[s.id]?.value ?? s.status} />
                    {when ? <span className="meta">{when}</span> : null}
                    {n > 0 ? <span className="count">{n} pending</span> : null}
                  </li>
                )
              })}
            </ul>
          )}
        </section>
        <ChangesCell sessions={sessions} root={project.path} />
        {recent.length > 0 ? (
          <section className="cell cell--wide" aria-label="Recent activity">
            <h3 className="cell-name">Recent activity</h3>
            <Feed rows={recent} />
          </section>
        ) : null}
      </div>
      {children}
    </section>
  )
}

// --- the header ---------------------------------------------------------------------------------

function ProjectHeader({
  project,
  onChanged,
  onRemoved,
  actions,
  children,
}: {
  project: ProjectSummary
  onChanged: () => void
  onRemoved: () => void
  actions?: ReactNode
  children: ReactNode
}) {
  const [mode, setMode] = useState<'view' | 'rename' | 'remove'>('view')
  const [name, setName] = useState(project.name)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const trimmed = name.trim()

  async function rename(e: FormEvent): Promise<void> {
    e.preventDefault()
    if (busy || trimmed === '' || trimmed.length > NAME_MAX) return
    setBusy(true)
    setError(null)
    try {
      await api.renameProject(project.id, trimmed)
      setMode('view')
      onChanged()
    } catch (reason) {
      setError(editError(reason))
    } finally {
      setBusy(false)
    }
  }

  async function remove(): Promise<void> {
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      await api.deleteProject(project.id)
      onRemoved()
    } catch (reason) {
      // a project already gone is what the operator asked for
      if (reason instanceof ApiError && reason.status === 404) onRemoved()
      else setError(editError(reason))
    } finally {
      setBusy(false)
    }
  }

  return (
    <header className="project-header">
      <a className="back" href="#/">
        <BackIcon />
        <span>Projects</span>
      </a>
      <div className="project-title-row">
        <div className="project-title">
          <FolderIcon size={20} />
          <h2 className="page-title">{project.name}</h2>
        </div>
        <div className="project-actions">
          {actions}
          <button
            type="button"
            className="button button--icon"
            aria-label="Rename"
            title="Rename"
            onClick={() => {
              setName(project.name)
              setError(null)
              setMode('rename')
            }}
          >
            <PencilIcon size={18} />
          </button>
          <button
            type="button"
            className="button button--icon"
            aria-label="Remove"
            title="Remove"
            onClick={() => {
              setError(null)
              setMode('remove')
            }}
          >
            <TrashIcon size={18} />
          </button>
        </div>
      </div>
      <p className="row-dir">{project.path}</p>
      {children}
      {mode === 'rename' ? (
        <form className="inline-form" onSubmit={(e) => void rename(e)}>
          <label className="label" htmlFor="project-name">
            Project name
          </label>
          <input
            id="project-name"
            className="input"
            value={name}
            maxLength={NAME_MAX * 2}
            onChange={(e) => setName(e.target.value)}
            autoFocus
          />
          <div className="inline-actions">
            <button type="submit" className="button" disabled={busy || trimmed === '' || trimmed.length > NAME_MAX}>
              Save
            </button>
            <button type="button" className="button" onClick={() => setMode('view')}>
              Cancel
            </button>
          </div>
        </form>
      ) : null}
      {mode === 'remove' ? (
        <div className="inline-form" role="group" aria-label="Remove this project">
          <p className="meta">
            Remove this project from Tsukuru? The folder, its sessions and their history stay as they are.
          </p>
          <div className="inline-actions">
            <button type="button" className="button" disabled={busy} onClick={() => void remove()}>
              Remove project
            </button>
            <button type="button" className="button" onClick={() => setMode('view')}>
              Cancel
            </button>
          </div>
        </div>
      ) : null}
      {error ? (
        <p className="notice" role="alert">
          {error}
        </p>
      ) : null}
    </header>
  )
}

// --- the Changes cell -----------------------------------------------------------------------------

// The work tree is read through a member session (the Node has no project-level git status): the
// session working at the project folder itself when there is one, else the first. git status is
// repository-wide, so any member inside the same repository gives the same tree.
function ChangesCell({ sessions, root }: { sessions: Session[]; root: string }) {
  const at = sessions.find((s) => subfolder(s.directory, root) === '') ?? sessions[0]
  const [tree, setTree] = useState<GitStatus | null>(null)
  const [error, setError] = useState<string | null>(null)
  const sid = at?.id

  useEffect(() => {
    if (sid === undefined) return
    let stale = false
    setTree(null)
    setError(null)
    api
      .gitStatus(sid)
      .then((t) => {
        if (!stale) setTree(t)
      })
      .catch((reason: unknown) => {
        if (!stale) setError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [sid])

  const totals = useMemo(() => {
    if (!tree) return { added: 0, removed: 0 }
    return parseDiff(tree.diff, tree.truncated).reduce(
      (t, f) => ({ added: t.added + f.added, removed: t.removed + f.removed }),
      { added: 0, removed: 0 },
    )
  }, [tree])

  const files = tree?.files ?? []
  // The two porcelain characters: the index first, then the work tree. An untracked file is only in
  // the work tree.
  const staged = files.filter((f) => f.status[0] !== ' ' && f.status[0] !== '?').length
  const unstaged = files.filter((f) => f.status === '??' || (f.status[1] !== undefined && f.status[1] !== ' ')).length

  return (
    <section className="cell" aria-label="Changes">
      <h3 className="cell-name">Changes</h3>
      {at === undefined ? <p className="meta">Changes show once an agent works here.</p> : null}
      {error ? (
        <p className="notice" role="alert">
          {error}
        </p>
      ) : null}
      {at !== undefined && tree === null && error === null ? <p className="meta">Reading the work tree…</p> : null}
      {tree?.not_git_repo ? <p className="meta">Not a Git repository</p> : null}
      {tree && !tree.not_git_repo && files.length === 0 ? <p className="meta">No changes.</p> : null}
      {tree && !tree.not_git_repo && files.length > 0 ? (
        <>
          <p className="lede">{plural(files.length, 'file changed', 'files changed')}</p>
          <p className="cell-facts">
            <span className="changes-count">{`+${totals.added} −${totals.removed}`}</span>
            <span className="meta">{`${staged} staged · ${unstaged} unstaged`}</span>
          </p>
          {tree.truncated ? <p className="meta">The diff was cut: the line counts are not the whole change.</p> : null}
        </>
      ) : null}
      {at !== undefined && tree && !tree.not_git_repo && files.length > 0 ? (
        <ChangesTab session={at} summary="Show the diff" />
      ) : null}
    </section>
  )
}

// --- the Repository popup -------------------------------------------------------------------------

// The repository facts open from a header button rather than taking a cell: they are looked up,
// not watched. The popup is not modal: Escape or a click outside closes it, and focus goes back to
// the button that opened it.
function RepositoryButton({ repo, error }: { repo: RepoSummary | null; error: string | null }) {
  const [open, setOpen] = useState(false)
  const button = useRef<HTMLButtonElement>(null)
  const wrap = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      setOpen(false)
      button.current?.focus()
    }
    const onDown = (e: MouseEvent) => {
      if (wrap.current && e.target instanceof Node && !wrap.current.contains(e.target)) setOpen(false)
    }
    document.addEventListener('keydown', onKey)
    document.addEventListener('mousedown', onDown)
    return () => {
      document.removeEventListener('keydown', onKey)
      document.removeEventListener('mousedown', onDown)
    }
  }, [open])

  return (
    <div className="popover-anchor" ref={wrap}>
      <button
        type="button"
        className="button button--icon"
        ref={button}
        aria-label="Repository"
        title="Repository"
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <GitHubIcon size={18} />
      </button>
      {open ? <RepositoryFacts repo={repo} error={error} /> : null}
    </div>
  )
}

function RepositoryFacts({ repo, error }: { repo: RepoSummary | null; error: string | null }) {
  const rows: Array<[string, string]> = []
  if (repo?.git) {
    if (repo.origin) rows.push(['Origin', repo.origin])
    if (repo.branch) rows.push(['Branch', repo.base ? `${repo.branch} from ${repo.base}` : repo.branch])
    if (repo.ahead !== undefined || repo.behind !== undefined) {
      rows.push(['Upstream', `${repo.ahead ?? 0} ahead · ${repo.behind ?? 0} behind`])
    }
    const id = repo.identity
    if (id && (id.name || id.email)) {
      rows.push(['Commit as', id.name && id.email ? `${id.name} <${id.email}>` : (id.name ?? id.email ?? '')])
    }
    if (repo.github_user) rows.push(['GitHub', repo.github_user])
    if (repo.stashes !== undefined) rows.push(['Stashes', String(repo.stashes)])
    if (repo.tags) rows.push(['Tag', repo.tags])
    if (repo.last_commit) {
      const c = repo.last_commit
      rows.push(['Last commit', `${c.hash} ${c.subject}`])
      rows.push(['By', [c.author, age(Date.parse(c.time))].filter(Boolean).join(', ')])
    }
  }
  return (
    <div className="popover" role="dialog" aria-label="Repository">
      <h3 className="cell-name">Repository</h3>
      {error ? (
        <p className="notice" role="alert">
          {error}
        </p>
      ) : null}
      {repo === null && error === null ? <p className="meta">Reading the repository…</p> : null}
      {repo && !repo.git ? <p className="meta">Not a Git repository</p> : null}
      {rows.length > 0 ? (
        <dl className="facts">
          {rows.map(([k, v]) => (
            <div className="fact" key={k}>
              <dt className="label">{k}</dt>
              {/* text, always: every value is the repository's or git's own */}
              <dd>{v}</dd>
            </div>
          ))}
        </dl>
      ) : null}
    </div>
  )
}
