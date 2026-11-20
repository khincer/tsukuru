import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, ApiError, type GitStatus, type ProjectSummary, type RepoSummary } from '../api/client'
import type { components } from '../api/schema'
import { sessionHref } from '../route'
import { parseDiff, unquotePath } from '../state/diff'
import { duration, laneOf, merge, total, type Lane } from '../state/lanes'
import { age, plural, subfolder, type Status } from './projectModel'
import { storyRows, type StoryRow } from './chronicleModel'
import { GitHubIcon, GitIcon, PencilIcon, PlusIcon, providerLabel, TrashIcon } from './icons'
import { NewSessionSheet } from './NewSession'
import { Approvals, ChangesTab } from './SessionScreen'
import { Chips, ChronicleList, LaneAxis, LaneLegend, LaneTrack, type Chip } from './Thread'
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

const NAME_MAX = 80

// The Node's words for a refused rename or remove are not shown: they are fixed per code here.
function editError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 400) return 'That name was refused: use 1 to 80 characters.'
    if (e.status === 404) return 'This project is no longer registered.'
  }
  return errorText(e)
}

// What one agent is doing now, in a glyph and a word (design.md 11). A status never seen is the
// absence of one, so it carries no glyph.
export function stateWord(waiting: boolean, value: string): { text: string; live: boolean } {
  if (waiting) return { text: '◐ Waiting', live: true }
  if (value === 'busy') return { text: '● Working', live: true }
  if (value === 'idle') return { text: '○ Idle', live: false }
  return { text: 'Status unknown', live: false }
}

// How a session is named where a provider alone would be ambiguous: by its provider, unless two
// sessions here share one, then by its title.
function namer(sessions: Session[]): (s: Session) => string {
  const count = new Map<string, number>()
  for (const s of sessions) count.set(s.provider, (count.get(s.provider) ?? 0) + 1)
  return (s) => ((count.get(s.provider) ?? 0) > 1 ? s.title || s.id : providerLabel(s.provider))
}

export const waitingNow = (n: number): string => (n === 1 ? 'One is waiting now.' : `${n} are waiting now.`)

export const NOTHING_WAITED = 'Nothing waited on you.'

const waitedLine = (ms: number): string => (ms > 0 ? `They waited on you ${duration(ms)} in total.` : NOTHING_WAITED)

// design.md 9: the project overview is a thread. The main column holds the lanes (the large region:
// when each agent worked and when it waited on the operator) and the chronicle told in sentences; the
// rail holds what waits on the operator, the working tree and the last commit. The DOM order is the
// one-column order: the waiting region first, because on a phone the approval is the point (20.1).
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
  now = Date.now(),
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
  /** The end of the lanes' window; a parameter so a test draws the same track every run. */
  now?: number
  children?: ReactNode
}) {
  const [repo, setRepo] = useState<RepoSummary | null>(null)
  const [repoError, setRepoError] = useState<string | null>(null)
  const [sheet, setSheet] = useState(false)
  const [selected, setSelected] = useState<string | null>(null)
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
  const pending = new Map<string, Set<string>>()
  for (const a of mine) pending.set(a.session_id, (pending.get(a.session_id) ?? new Set()).add(a.permission_id))
  const orphans = mine.filter((a) => !ids.has(a.session_id)).length
  const waiting = pending.size
  const isBusy = (s: Session) => (status[s.id]?.value ?? s.status) === 'busy'
  // a session with a pending approval is waiting on the operator, not working, whatever its status says
  const working = sessions.filter((s) => isBusy(s) && !pending.has(s.id)).length
  const name = namer(sessions)

  const lanes = sessions.map((s) => ({
    session: s,
    lane: laneOf(events, s.id, { now, busyNow: isBusy(s), pending: pending.get(s.id) ?? new Set() }),
  }))
  const waited = lanes.reduce((n, l) => n + total(merge(l.lane.waiting)), 0)
  const story = storyRows(events, { sessions, pending: new Set(mine.map((a) => a.permission_id)) })
  const shown = selected === null ? story : story.filter((r) => r.sessionId === selected)
  const byId = new Map(sessions.map((s) => [s.id, s]))
  const chips: Chip[] = sessions.map((s) => ({ id: s.id, label: name(s) }))
  const pick = (id: string | null) => setSelected((cur) => (id === null || cur === id ? null : id))

  return (
    <section className="project">
      <ProjectHeader
        project={project}
        onChanged={onChanged}
        onRemoved={onRemoved}
        beside={repo?.branch ? <BranchLine repo={repo} /> : null}
        actions={<RepositoryButton repo={repo} error={repoError} />}
        trailing={
          <button
            type="button"
            className="button button--filled"
            ref={opener}
            aria-expanded={sheet}
            onClick={() => setSheet((open) => !open)}
          >
            <PlusIcon size={16} />
            <span>New session</span>
          </button>
        }
      >
        <p className="project-summary">
          <span>{`${plural(sessions.length, 'session', 'sessions')} · ${waiting} waiting · ${working} working`}</span>
        </p>
      </ProjectHeader>
      {sheet ? <NewSessionSheet projectId={project.id} onCancel={closeSheet} onStarted={onStarted} /> : null}
      <div className="thread">
        <WaitingRail
          live={mine.length > 0}
          orphans={orphans}
          rail={sessions.map((s) => (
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
        />
        <div className="thread-main">
          <section className="region lanes" aria-label="When your agents worked, last 2 hours">
            <h3 className="region-title">When your agents worked, last 2 hours</h3>
            {sessions.length === 0 ? (
              <>
                <p className="serif quiet-title">The project is quiet.</p>
                <p className="meta">No agent has worked in this folder yet.</p>
              </>
            ) : (
              <>
                <p className="lanes-summary">
                  <span>{waitedLine(waited)}</span>
                  {waiting > 0 ? <span className="lanes-now">{waitingNow(waiting)}</span> : null}
                </p>
                <LaneAxis now={now} />
                <ul className="lane-list">
                  {lanes.map(({ session: s, lane }) => (
                    <li key={s.id}>
                      <SessionLane
                        session={s}
                        lane={lane}
                        now={now}
                        word={stateWord(pending.has(s.id), status[s.id]?.value ?? s.status)}
                        dir={subfolder(s.directory, project.path)}
                        pressed={selected === s.id}
                        onPress={() => pick(s.id)}
                      />
                    </li>
                  ))}
                </ul>
                <LaneLegend />
              </>
            )}
          </section>
          <section className="chronicle" aria-label="Chronicle">
            <div className="chronicle-head">
              <h3 className="region-title">Chronicle</h3>
              {sessions.length > 0 ? <Chips chips={chips} selected={selected} onSelect={pick} /> : null}
              {selected !== null && byId.has(selected) ? (
                <a className="link chronicle-open" href={sessionHref(selected)}>
                  Open the session
                </a>
              ) : null}
            </div>
            <ChronicleList
              key={selected ?? ''}
              rows={shown}
              now={now}
              who={(r: StoryRow) => {
                const s = byId.get(r.sessionId)
                return s ? name(s) : r.sessionId
              }}
            />
          </section>
          {children}
        </div>
        <div className="thread-rail">
          <WorkingTree sessions={sessions} root={project.path} />
          {repo?.git && repo.last_commit ? <LastCommit repo={repo} /> : null}
        </div>
      </div>
    </section>
  )
}

function SessionLane({
  session,
  lane,
  now,
  word,
  dir,
  pressed,
  onPress,
}: {
  session: Session
  lane: Lane
  now: number
  word: { text: string; live: boolean }
  /** Where it works, relative to the project folder; empty for the folder itself. */
  dir: string
  pressed: boolean
  onPress: () => void
}) {
  const provider = providerLabel(session.provider)
  const title = session.title || session.id
  return (
    <button type="button" className="lane" aria-pressed={pressed} onClick={onPress}>
      <span className="lane-label">
        <span className="lane-meta">
          <span>{provider}</span>
          <span className="lane-state" {...(word.live ? { 'data-live': 'true' } : {})}>
            {word.text}
          </span>
        </span>
        {/* text, never markup: the title is whatever the provider put there */}
        <span className="lane-title">{title}</span>
        {dir ? <span className="lane-dir">{dir}</span> : null}
      </span>
      <LaneTrack lane={lane} now={now} name={`${provider}, ${title}`} />
    </button>
  )
}

// The one accent-bordered region on the page, and only while something waits. The session groups stay
// mounted either way: a reply's note must outlive the card the refetch removes.
export function WaitingRail({ live, orphans, rail }: { live: boolean; orphans: number; rail: ReactNode }) {
  return (
    <section
      className="thread-waiting"
      aria-label={live ? 'Waiting for you' : undefined}
      {...(live ? { 'data-attention': 'true' } : {})}
    >
      {live ? <h3 className="region-title">Waiting for you</h3> : <p className="meta">Nothing is waiting.</p>}
      {rail}
      {orphans > 0 ? <p className="meta">{`${orphans} pending for a session not loaded yet`}</p> : null}
    </section>
  )
}

function BranchLine({ repo }: { repo: RepoSummary }) {
  return (
    <span className="project-branch">
      <GitIcon size={14} />
      <span>{repo.branch}</span>
      {repo.ahead !== undefined && repo.base ? <span className="branch-ahead">{`${repo.ahead} ahead of ${repo.base}`}</span> : null}
    </span>
  )
}

function LastCommit({ repo }: { repo: RepoSummary }) {
  const c = repo.last_commit!
  const when = age(Date.parse(c.time))
  const head = ['Last commit', when, repo.behind !== undefined ? `${repo.behind} behind` : ''].filter(Boolean).join(' · ')
  return (
    <section className="last-commit" aria-label="Last commit">
      <p className="meta">{head}</p>
      <p className="last-commit-line">
        {/* text, always: the subject is the repository's own */}
        <code className="last-commit-hash">{c.hash}</code>
        <span>{c.subject}</span>
      </p>
    </section>
  )
}

// --- the header ---------------------------------------------------------------------------------

function ProjectHeader({
  project,
  onChanged,
  onRemoved,
  beside,
  actions,
  trailing,
  children,
}: {
  project: ProjectSummary
  onChanged: () => void
  onRemoved: () => void
  /** Beside the name: the branch. */
  beside?: ReactNode
  /** Before Rename and Remove. */
  actions?: ReactNode
  /** After them: the filled button. */
  trailing?: ReactNode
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
      <a className="back crumb" href="#/">
        <span>Projects</span>
        <span aria-hidden="true">/</span>
      </a>
      <div className="project-title-row">
        <div className="project-title">
          <h2 className="page-title serif thread-title">{project.name}</h2>
          {beside}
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
          {trailing}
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

// --- the working tree ----------------------------------------------------------------------------

// The porcelain letter and the word it stands for, git's own: ? is untracked, U is a conflict.
const CODE: Record<string, string> = {
  M: 'Modified',
  A: 'Added',
  D: 'Deleted',
  R: 'Renamed',
  C: 'Copied',
  T: 'Type changed',
  '?': 'Untracked',
}

// The unmerged pairs git status prints during a conflict: a U in either column, or both sides added
// or both deleted.
const CONFLICT = /U|^AA$|^DD$/

function codeOf(status: string): { letter: string; title: string } {
  if (status === '??') return { letter: '?', title: CODE['?']! }
  if (CONFLICT.test(status)) return { letter: 'U', title: 'Conflict' }
  const c = status[0] !== ' ' && status[0] !== undefined ? status[0] : (status[1] ?? '')
  return { letter: c, title: CODE[c] ?? c }
}

// A rename prints "old -> new": the file is the new one. An untracked folder ends in a slash and is
// named with it ("node/"), under its parent.
function splitPath(path: string): { name: string; dir: string } {
  const p = unquotePath(path.includes(' -> ') ? path.slice(path.lastIndexOf(' -> ') + 4) : path)
  const folder = p.endsWith('/')
  const bare = folder ? p.slice(0, -1) : p
  const at = bare.lastIndexOf('/')
  const name = (at === -1 ? bare : bare.slice(at + 1)) + (folder ? '/' : '')
  return { name, dir: at === -1 ? '' : bare.slice(0, at) }
}

// Five steps of width, set by class: a proportion on a list needs no inline style.
const step = (n: number, max: number): number => (n <= 0 || max <= 0 ? 0 : Math.max(1, Math.round((n / max) * 5)))

const TREE_SHOWN = 8

// The work tree is read through a member session (the Node has no project-level git status): the
// session working at the project folder itself when there is one, else the first. git status is
// repository-wide, so any member inside the same repository gives the same tree.
function WorkingTree({ sessions, root }: { sessions: Session[]; root: string }) {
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

  const counts = useMemo(() => {
    const by = new Map<string, { added: number; removed: number }>()
    if (tree) for (const d of parseDiff(tree.diff, tree.truncated)) by.set(d.newPath || d.oldPath, { added: d.added, removed: d.removed })
    return by
  }, [tree])

  const files = tree?.files ?? []
  const totals = [...counts.values()].reduce((t, f) => ({ added: t.added + f.added, removed: t.removed + f.removed }), {
    added: 0,
    removed: 0,
  })
  // The two porcelain characters: the index first, then the work tree. An untracked file is only in
  // the work tree.
  const staged = files.filter((f) => f.status[0] !== ' ' && f.status[0] !== '?').length
  const unstaged = files.filter((f) => f.status === '??' || (f.status[1] !== undefined && f.status[1] !== ' ')).length
  // the porcelain path and the diff section meet on the path git printed, unquoted on both sides
  const rows = files.slice(0, TREE_SHOWN).map((f) => {
    const { name, dir } = splitPath(f.path)
    return { f, name, dir, n: counts.get(dir ? `${dir}/${name}` : name) }
  })
  const max = Math.max(0, ...rows.map((r) => Math.max(r.n?.added ?? 0, r.n?.removed ?? 0)))

  return (
    <section className="working-tree" aria-label="Working tree">
      <div className="working-tree-head">
        <h3 className="region-title">Working tree</h3>
        {tree && !tree.not_git_repo && files.length > 0 ? (
          <span className="tree-totals">
            <span className="add-ink">{`+${totals.added}`}</span> <span className="del-ink">{`−${totals.removed}`}</span>
          </span>
        ) : null}
      </div>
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
          <p className="meta">
            {`${plural(files.length, 'file', 'files')} · ${staged} staged · ${unstaged} unstaged. One tree for every session in this repository.`}
          </p>
          <ul className="tree-files">
            {rows.map(({ f, name, dir, n }) => {
              const code = codeOf(f.status)
              return (
                <li className="tree-file" key={f.path}>
                  <span className="tree-code" title={code.title}>
                    {code.letter}
                  </span>
                  {/* text, always: a work tree can hold a file named like markup */}
                  <span className="tree-path">
                    <span className="tree-name">{name}</span>
                    {dir ? <span className="tree-dir">{dir}</span> : null}
                  </span>
                  <span className="tree-count">{f.status === '??' ? 'new' : `+${n?.added ?? 0} −${n?.removed ?? 0}`}</span>
                  <span className="tree-bars" aria-hidden="true">
                    <span className="tree-bar tree-bar--add" data-size={step(n?.added ?? 0, max)} />
                    <span className="tree-bar tree-bar--del" data-size={step(n?.removed ?? 0, max)} />
                  </span>
                </li>
              )
            })}
          </ul>
          {files.length > TREE_SHOWN ? <p className="meta">{`and ${files.length - TREE_SHOWN} more`}</p> : null}
          {tree.truncated ? <p className="meta">The diff was cut: the line counts are not the whole change.</p> : null}
          {at !== undefined ? <ChangesTab session={at} summary="Show the diff" /> : null}
        </>
      ) : null}
    </section>
  )
}

// --- the Repository popup -------------------------------------------------------------------------

// The repository facts open from a header button rather than taking a region: they are looked up,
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
