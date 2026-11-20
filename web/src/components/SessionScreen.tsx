import { Fragment, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, type GitStatus, type Reply, type ReplyResponse } from '../api/client'
import type { components } from '../api/schema'
import { projectHref } from '../route'
import type { State } from '../state/reducer'
import { parseDiff, unquotePath, type DiffFile, type DiffLine } from '../state/diff'
import { TERMINAL, type Trace } from '../state/trace'
import { BackIcon, CloseIcon, GitIcon, SendIcon, StopIcon } from './icons'
import { GLYPH, StatusBadge } from './ProjectScreens'
import { SessionUsage } from './SessionUsage'
import { Transcript } from './Transcript'
import { errorText } from './ui'

type Session = components['schemas']['Session']
type Event = components['schemas']['Event']
type Approval = components['schemas']['Approval']
type CommandState = components['schemas']['CommandState']

export interface SessionProps {
  session: Session
  events: Event[]
  status: State['status']
  commands: State['commands']
  /** Every pending approval the Node holds; this screen keeps only its own session's. */
  approvals: Approval[]
  /** Re-read the pending snapshot. The Node owns the pending rule, so the list is never derived here. */
  refetch: () => void
  /** The name of the Tsukuru project the session is in, when it is in one. */
  projectName?: string
}

// design.md 14: a chronicle, not a wall of cards. A clock time, a word, and the provider's own words
// underneath. The label map is the eight types in openapi.yaml; an unknown one falls back to the raw
// type, which is better than a blank row.
const LABEL: Record<string, string> = {
  'provider.permission.asked': 'Permission requested',
  'provider.permission.replied': 'Permission answered',
  'provider.session.status': 'Session status',
  'provider.session.error': 'Session error',
  'command.transitioned': 'Command',
  'node.prompt': 'Prompt sent',
  'node.abort': 'Aborted',
  'node.error': 'Node error',
}

// The four states the operator is waiting for. Everything else is the command still running, and
// says so in one word rather than echoing an enum that will change in seconds.
const DONE = TERMINAL

// `already_resolved` is the one reason the operator must NOT read as a fault: the answer was already
// in, so their reply was a no-op. Anything unmapped is shown exactly as the Node wrote it.
export const REASON: Record<string, string> = {
  already_resolved: 'Already resolved — the answer was already in.',
}

// RFC3339 from the Node, read in the reader's own zone. A chronicle that silently showed UTC would
// put every row hours out for most of the world; a ts the browser cannot parse falls back to itself.
export const clock = (ts: string): string => {
  const at = new Date(ts)
  return Number.isNaN(at.getTime()) ? ts : at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
}

// The session's own slice of the log, or all of it when no id is given: envelope session_id (which
// commands/service.go stamps on every append), ascending, and one row per seq. The dedupe is the
// component's own contract rather than the reducer's, so the feed cannot double a line whatever hands it
// the list.
export function chronicle(events: Event[], sessionId?: string): Event[] {
  const mine = sessionId === undefined ? events : events.filter((e) => e.session_id === sessionId)
  return Array.from(new Map(mine.map((e) => [e.seq, e])).values()).sort((a, b) => a.seq - b.seq)
}

export function SessionScreen({ session, events, status, commands, approvals, refetch, projectName }: SessionProps) {
  const [changes, setChanges] = useState(false)
  const toggle = useRef<HTMLButtonElement>(null)
  const closeChanges = () => {
    setChanges(false)
    toggle.current?.focus()
  }
  return (
    <div className="session-layout" {...(changes ? { 'data-changes': 'true' } : {})}>
    <section className="session">
      {/* Pinned while the chat scrolls, so the way back never needs a scroll to the top. The way
          back is the Tsukuru project the Node put the session in; project_id is the provider's own
          stamp and names no screen here. A session in no project goes back to Projects. */}
      <div className="project-head session-head">
        <div className="session-head-row">
          <a className="back" href={session.project ? projectHref(session.project) : '#/'}>
            <BackIcon />
            <span>{session.project ? 'Back to project' : 'Back to projects'}</span>
          </a>
          <button
            type="button"
            className="button button--icon"
            ref={toggle}
            aria-label="Changes"
            title="Changes"
            aria-expanded={changes}
            aria-controls="changes-panel"
            onClick={() => (changes ? closeChanges() : setChanges(true))}
          >
            <GitIcon size={18} />
          </button>
        </div>
        <div className="row-link">
          <h2 className="project-name">{session.title}</h2>
          <span className="row-dir">{session.directory}</span>
          <SessionUsage sessionId={session.id} state={status[session.id]?.value} />
        </div>
      </div>
      <ResultBanner session={session} events={events} status={status} commands={commands} />
      {/* The approval is the reason this screen exists, so it sits above the chronicle rather than
          below it: the operator should meet the decision before the transcript of it. */}
      <Approvals
        rows={approvals.filter((a) => a.session_id === session.id)}
        session={session}
        events={events}
        refetch={refetch}
        projectName={projectName}
      />
      <Feed rows={chronicle(events, session.id)} />
      {/* Keyed on the session: a new session is a new mount, so the old one never paints for a frame under the new name. */}
      <Transcript key={session.id} session={session} state={status[session.id]?.value} />
      <Controls session={session} />
    </section>
    {changes ? <ChangesSidebar key={session.id} session={session} onClose={closeChanges} /> : null}
    </div>
  )
}

// --- what the operator is shown before answering ---------------------------------------------

export type Risk = 'high' | 'elevated' | 'routine' | 'unknown'

export interface ApprovalFacts {
  /** What will happen, in the provider's own words, or null when it said nothing. */
  action: string | null
  /** Why the agent wants it. */
  reason: string | null
  /** The files or directory it touches, when the payload named any. */
  targets: string[]
  risk: Risk
  /** The words in the action that raised the risk. Empty when nothing did. */
  markers: string[]
}

// design.md 12 asks the card to show what will happen, why, the affected project and files, and the
// risk level. The payload is the provider's SSE properties verbatim, so the field names are the
// provider's: these are the ones every adapter has used, and a key that is not in this list is not
// guessed at — the whole payload is printed under the summary instead, so nothing is ever hidden by
// a reader that did not recognise it.
const ACTION_KEYS = ['command', 'action', 'pattern', 'cmd', 'tool', 'title', 'name']
const REASON_KEYS = ['reason', 'why', 'message', 'description', 'explanation']
// `resources` is the OpenCode 2.x permission shape: `action` is only the tool class ("shell") and the
// command lines or paths it applies to are in `resources`. They are shown with the targets and judged
// for risk together with the action, so the most dangerous resource decides.
const TARGET_KEYS = ['cwd', 'directory', 'dir', 'path', 'paths', 'file', 'files', 'resources']

// Risk is a word, and it names the word that raised it: a card whose reasoning the operator cannot
// check is just an alarm. Deliberately coarse — the human answering IS the real control, so this
// only has to separate "reads things" from "changes things" from "can destroy things".
const RISKY = [
  'rm -rf',
  'sudo',
  'drop table',
  'drop database',
  'truncate',
  'delete',
  'chmod',
  'mkfs',
  'git push --force',
  '--force',
  'kill',
  'shutdown',
]
const ELEVATED = ['write', 'edit', 'create', 'install', 'migrate', 'commit', 'push', 'apply', 'update', 'rename', 'remove']

// ponytail: substring matching on the command line. It will call a harmless command that happens to
// contain `delete` risky; that is one false alarm an operator reads past, and a real command list per
// tool would be a second thing to keep in step with every provider.
export function describeApproval(approval: Approval): ApprovalFacts {
  const raw = approval.raw ?? {}
  const first = (keys: string[]): string | null => {
    for (const key of keys) {
      const value = raw[key]
      if (typeof value === 'string' && value.trim()) return value.trim()
    }
    return null
  }
  const action = first(ACTION_KEYS)
  const reason = first(REASON_KEYS)

  const targets: string[] = []
  for (const key of TARGET_KEYS) {
    const value = raw[key]
    for (const item of Array.isArray(value) ? value : [value]) {
      if (typeof item === 'string' && item.trim()) targets.push(item.trim())
    }
  }

  const resources = (Array.isArray(raw.resources) ? raw.resources : [raw.resources]).filter(
    (item): item is string => typeof item === 'string' && item.trim() !== '',
  )
  const line = [action ?? '', ...resources].join('\n').toLowerCase()
  const matched = RISKY.filter((word) => line.includes(word))
  const touched = ELEVATED.filter((word) => line.includes(word))
  const risk: Risk =
    action === null && resources.length === 0
      ? 'unknown'
      : matched.length
        ? 'high'
        : touched.length
          ? 'elevated'
          : 'routine'

  return { action, reason, targets: [...new Set(targets)], risk, markers: matched.length ? matched : touched }
}

export interface ReplyNote {
  tone: 'info' | 'error'
  text: string
}

// The state AT RESPONSE TIME. Only two of the nine values are a fault or a fact worth reporting: a
// rejection the Node made for itself, and a command that failed. Everything else — including a state
// that is already terminal — means the answer was taken and the real outcome arrives on the stream,
// which the banner owns.
export function replyNote(state: CommandState, reason?: string): ReplyNote {
  if (state === 'REJECTED' && reason === 'already_resolved') {
    return { tone: 'info', text: 'Already resolved — the answer was already in.' }
  }
  if (state === 'FAILED') {
    return { tone: 'error', text: reason ? `The reply failed: ${reason}.` : 'The reply failed.' }
  }
  return { tone: 'info', text: 'Sent, awaiting the result.' }
}

// --- the approval card ----------------------------------------------------------------------

export function Approvals({
  rows,
  session,
  events,
  refetch,
  title,
  projectName,
}: {
  rows: Approval[]
  session: Session
  events: Event[]
  refetch: () => void
  /** A heading for the group, rendered only while the group itself renders (the inbox uses it). */
  title?: ReactNode
  /** The Tsukuru project the session is in, by name; absent when it is in none. */
  projectName?: string
}) {
  // One answer in flight for the whole screen: the operator should never be halfway through two
  // decisions, and a second click is not a second request.
  const [busy, setBusy] = useState<string | null>(null)
  // The notes live here rather than on the card, because the card is the first thing the refetch
  // removes: "this reply failed" and "the rule is gone" are the same moment, and a message that
  // vanished with its card would leave the operator with no idea what just happened.
  const [notes, setNotes] = useState<Record<string, ReplyNote>>({})

  // A note is about sending the answer. Once the command that answer started has ended, the banner
  // owns the outcome, and "awaiting the result" sitting beside SUCCEEDED would be a lie.
  const settled = new Set(
    events
      .filter((e) => e.type === 'command.transitioned' && DONE.has(e.payload.state))
      .map((e) => e.payload.permission_id),
  )

  // Only the notes still worth saying decide whether the group renders: a settled one is hidden, and an
  // empty group would leave its title standing alone.
  const shown = Object.entries(notes).filter(([permissionId]) => !settled.has(permissionId))
  if (rows.length === 0 && shown.length === 0) return null

  async function answer(permissionId: string, reply: Reply): Promise<void> {
    if (busy !== null) return
    setBusy(permissionId)
    setNotes((n) => {
      const next = { ...n }
      delete next[permissionId]
      return next
    })
    try {
      const res: ReplyResponse = await api.reply(permissionId, reply)
      setNotes((n) => ({ ...n, [permissionId]: replyNote(res.state, res.reason) }))
    } catch (reason) {
      setNotes((n) => ({ ...n, [permissionId]: { tone: 'error', text: errorText(reason) } }))
    } finally {
      // Whatever the answer was, the list is only true after a fresh snapshot — a reply that never
      // landed is exactly the state a card left on screen would hide. This runs on errors too.
      refetch()
      setBusy(null)
    }
  }

  return (
    <div className="approvals">
      {title !== undefined ? <h3 className="approvals-title">{title}</h3> : null}
      {rows.map((approval) => (
        <ApprovalCard
          key={approval.permission_id}
          approval={approval}
          session={session}
          projectName={projectName}
          busy={busy !== null}
          onReply={(reply) => void answer(approval.permission_id, reply)}
        />
      ))}
      {shown.map(([permissionId, note]) => (
        <p
          key={permissionId}
          className="approval-note"
          data-tone={note.tone}
          role={note.tone === 'error' ? 'alert' : undefined}
        >
          {/* The rule may be gone by now, so the note says which answer it is about. */}
          <span className="approval-note-id">{permissionId}</span>
          {note.text}
        </p>
      ))}
    </div>
  )
}

function ApprovalCard({
  approval,
  session,
  projectName,
  busy,
  onReply,
}: {
  approval: Approval
  session: Session
  projectName?: string
  busy: boolean
  onReply: (reply: Reply) => void
}) {
  const facts = describeApproval(approval)
  return (
    <article className="approval">
      <p className="label">Approval required</p>
      {/* Text, always: the payload is whatever the provider put in it. */}
      <p className="approval-what">
        {facts.action ?? 'The agent asked for permission and did not describe what it wants to run.'}
      </p>
      {facts.reason ? <p className="approval-why">{facts.reason}</p> : null}
      <dl className="facts">
        <div className="fact">
          <dt>Project</dt>
          {/* The Tsukuru project, never project_id: that is the provider's own stamp. */}
          <dd>{projectName ?? 'Not in a project'}</dd>
        </div>
        <div className="fact">
          <dt>Directory</dt>
          <dd>{session.directory}</dd>
        </div>
        {facts.targets.length ? (
          <div className="fact">
            <dt>Touches</dt>
            <dd>{facts.targets.join(' ')}</dd>
          </div>
        ) : null}
        <div className="fact">
          <dt>Risk</dt>
          <dd>{facts.risk}</dd>
        </div>
        {/* The correlation handle: this is the id the chronicle calls it by. */}
        <div className="fact">
          <dt>Permission</dt>
          <dd>{approval.permission_id}</dd>
        </div>
      </dl>
      {facts.markers.length ? (
        <p className="approval-risk">Matched {facts.markers.join(', ')}. Read it before you answer.</p>
      ) : null}
      {approval.raw ? <pre className="approval-raw">{JSON.stringify(approval.raw, null, 2)}</pre> : null}
      {/* Reject first and muted: a rejection is the safe default, so it is not what the accent, or
          the resting eye, lands on. The one accent on this screen is the answer that cannot be undone. */}
      <div className="approval-actions">
        <button type="button" className="quiet" disabled={busy} onClick={() => onReply('reject')}>
          Reject
        </button>
        <button type="button" className="action" disabled={busy} onClick={() => onReply('once')}>
          Approve
        </button>
      </div>
    </article>
  )
}

// --- prompt and abort ------------------------------------------------------------------------

function Controls({ session }: { session: Session }) {
  const [text, setText] = useState('')
  const [sending, setSending] = useState(false)
  const [aborting, setAborting] = useState(false)
  const [notice, setNotice] = useState<string | null>(null)
  const id = useId()

  async function send(event: FormEvent): Promise<void> {
    event.preventDefault()
    if (sending || !text.trim()) return
    setSending(true)
    setNotice(null)
    try {
      await api.prompt(session.id, text)
      // Only a 202 clears the box. A prompt that failed is still what the operator meant to say, so
      // losing it would make them retype the thing they just wrote.
      setText('')
    } catch (reason) {
      setNotice(errorText(reason))
    } finally {
      setSending(false)
    }
  }

  async function abort(): Promise<void> {
    if (aborting) return
    setAborting(true)
    setNotice(null)
    try {
      await api.abort(session.id)
    } catch (reason) {
      setNotice(errorText(reason))
    } finally {
      setAborting(false)
    }
  }

  // A form docked at the bottom like a chat's message box, so Enter sends and a browser form submit
  // does the keyboard work. Neither button takes the accent: the approval is the only decision on this
  // screen, and these two must not look like one. Each is an icon named by aria-label and title.
  return (
    <form className="controls" onSubmit={send}>
      <label className="label visually-hidden" htmlFor={id}>
        Prompt
      </label>
      <input
        id={id}
        className="input"
        placeholder="Message the agent"
        value={text}
        onChange={(event) => setText(event.target.value)}
        disabled={sending}
      />
      <button
        type="submit"
        className="button button--icon"
        aria-label="Send"
        title="Send"
        disabled={sending || !text.trim()}
      >
        <SendIcon />
      </button>
      {/* Abort stays available on an idle session: stopping nothing is legal and costs nothing. */}
      <button
        type="button"
        className="button button--icon"
        aria-label="Abort"
        title="Abort"
        onClick={() => void abort()}
        disabled={aborting}
      >
        <StopIcon />
      </button>
      {notice ? (
        <p className="notice" role="alert">
          {notice}
        </p>
      ) : null}
    </form>
  )
}

export function ResultBanner({
  session,
  events,
  status,
  commands,
}: Pick<SessionProps, 'session' | 'events' | 'status' | 'commands'>) {
  // The command is found through this session's own events, so the banner can never report another
  // session's outcome; the folded record then carries the state and the reason.
  const last = events
    .filter(
      (e): e is Extract<Event, { type: 'command.transitioned' }> =>
        e.type === 'command.transitioned' && e.session_id === session.id,
    )
    .at(-1)
  const id = last?.payload?.command_id as string | undefined
  const command = id ? commands[id] : undefined
  const state = command?.state
  const failed = state === 'FAILED'
  const badge = <StatusBadge value={status[session.id]?.value ?? 'unknown'} />

  // Nothing has been commanded yet, so there is no outcome to report: the status alone is the truth.
  if (!state) return <div className="result">{badge}</div>

  return (
    <div className="result" data-outcome={state} role={failed ? 'alert' : undefined}>
      <span className="glyph" aria-hidden="true">
        {GLYPH[state] ?? ''}
      </span>
      <span className="result-state">{DONE.has(state) ? state : 'Running'}</span>
      {badge}
      {command?.reason ? <span className="result-reason">{REASON[command.reason] ?? command.reason}</span> : null}
    </div>
  )
}

// A long log renders only its newest rows: the client holds every event from seq 0, and a thousand
// list items make the screen slow to scan and slow to paint. Older rows stay one click away, in order.
const ROW_LIMIT = 200

function useLatest<T>(rows: T[]): { shown: T[]; earlier: ReactNode } {
  const [all, setAll] = useState(false)
  const hidden = all ? 0 : Math.max(0, rows.length - ROW_LIMIT)
  if (hidden === 0) return { shown: rows, earlier: null }
  return {
    shown: rows.slice(hidden),
    earlier: (
      <p className="meta">
        {`Showing the latest ${ROW_LIMIT} of ${rows.length}.`}{' '}
        <button type="button" className="quiet" onClick={() => setAll(true)}>
          {`Show ${hidden} earlier`}
        </button>
      </p>
    ),
  }
}

export function Feed({ rows, source }: { rows: Event[]; source?: (e: Event) => ReactNode }) {
  const { shown, earlier } = useLatest(rows)
  if (rows.length === 0) return <p className="meta">Nothing has happened yet.</p>
  return (
    <>
      {earlier}
      <ul className="feed">
        {shown.map((e) => {
          const raw = e.payload?.raw
          return (
            <li className="entry" key={e.seq} data-seq={e.seq}>
              <time className="entry-time" dateTime={e.ts}>
                {clock(e.ts)}
              </time>
              <span className="entry-label">{LABEL[e.type] ?? e.type}</span>
              {source ? <span className="entry-source">{source(e)}</span> : null}
              {/* Text, always: the payload is whatever the provider put in it. */}
              {raw ? <pre className="entry-raw">{JSON.stringify(raw, null, 2)}</pre> : null}
            </li>
          )
        })}
      </ul>
    </>
  )
}

// The reply is shown as the label of the button the operator pressed, never the raw enum.
const REPLY: Record<Reply, string> = { once: 'Approve', reject: 'Reject' }

// design.md 14: one compact timestamped row per command, every state it passed through on one line.
// `source` is where the row came from (the project screen links the session), as in Feed.
export function CommandTrace({ rows, source }: { rows: Trace[]; source?: (t: Trace) => ReactNode }) {
  const { shown, earlier } = useLatest(rows)
  if (rows.length === 0) return <p className="meta">No commands yet.</p>
  return (
    <>
      {earlier}
      <ul className="feed">
        {shown.map((t) => (
          <li className="entry" key={t.commandId} data-command={t.commandId} data-outcome={t.state}>
            <time className="entry-time" dateTime={t.createdAt}>
              {clock(t.createdAt)}
            </time>
            {t.completedAt ? (
              <time className="entry-time trace-done" dateTime={t.completedAt}>
                {clock(t.completedAt)}
              </time>
            ) : null}
            {t.reply ? <span className="entry-label">{REPLY[t.reply]}</span> : null}
            <span className="trace-path">{t.states.join(' → ')}</span>
            <StatusBadge value={t.state} />
            {t.reason ? <span className="result-reason">{REASON[t.reason] ?? t.reason}</span> : null}
            {/* Text, always: the error is whatever the provider put in it. */}
            {t.error ? <span className="trace-error">{`${t.error.code}: ${t.error.message}`}</span> : null}
            {source ? <span className="entry-source">{source(t)}</span> : null}
          </li>
        ))}
      </ul>
    </>
  )
}

// --- the work tree ---------------------------------------------------------------------------
// A disclosure, not a tab: a real tablist would put the chronicle and the approvals behind it, and
// those are what this screen exists for. The tree is three git processes, so it is read when the
// operator opens the panel and again on Refresh, never on every render of the screen.

const FILES = (n: number): string => `${n} ${n === 1 ? 'file' : 'files'} changed`

const PREFIX: Record<DiffLine['kind'], string> = { add: '+', del: '-', context: ' ', other: '' }

// Every diff line is text with its own prefix put back; added and removed lines are ins and del so the
// meaning survives without colour. A CR at the end of a line is kept and also shown, because a change
// that only swaps line endings would otherwise read as two identical lines.
function DiffLineView({ line }: { line: DiffLine }) {
  const text = PREFIX[line.kind] + line.text
  const body = (
    <>
      {text}
      {line.text.endsWith('\r') ? <span className="diff-cr" title="CRLF">␍</span> : null}
    </>
  )
  return (
    <>
      {line.kind === 'add' ? <ins>{body}</ins> : line.kind === 'del' ? <del>{body}</del> : <span>{body}</span>}
      {line.noEol ? <span className="diff-meta">\ No newline at end of file</span> : null}
    </>
  )
}

function DiffFileView({ file, code }: { file: DiffFile; code: string }) {
  const lines = (
    <pre className="changes-diff">
      {file.lines.map((l, i) => <DiffLineView key={`f${i}`} line={l} />)}
      {file.hunks.map((h, i) => (
        <Fragment key={i}>
          <span className="diff-hunk">{h.header}</span>
          {h.lines.map((l, j) => <DiffLineView key={j} line={l} />)}
        </Fragment>
      ))}
    </pre>
  )
  const cut = file.partial ? <p className="notice">The diff was cut here.</p> : null
  // text before the first diff header has no path to head a section: plain lines, nothing else
  if (file.kind === 'other') return <>{lines}{cut}</>
  const renamed = file.kind === 'renamed' || (file.oldPath !== '' && file.newPath !== '' && file.oldPath !== file.newPath)
  // a binary, mode-only or pure-rename entry has nothing to list: say what happened instead
  const message =
    file.kind === 'binary' ? 'Binary file, no text diff'
    : file.kind === 'mode' ? `Mode change ${file.oldMode} -> ${file.newMode}`
    : renamed && file.hunks.length === 0 ? 'Renamed, no content change'
    : null
  return (
    <details className="changes-file" open>
      <summary>
        <span className="changes-code">{code}</span>
        <span className="changes-path">{renamed ? `${file.oldPath} -> ${file.newPath}` : file.newPath || file.oldPath}</span>
        <span className="changes-count">{`+${file.added} -${file.removed}`}</span>
      </summary>
      {message === null ? lines : <p className="meta">{message}</p>}
      {cut}
    </details>
  )
}

// The folded form, where the work tree sits inside a page (the project screen's Changes cell).
export function ChangesTab({ session, summary = 'Changes' }: { session: Session; summary?: string }) {
  const [open, setOpen] = useState(false)
  return (
    <details className="changes" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>{summary}</summary>
      <ChangesBody session={session} open={open} />
    </details>
  )
}

// The work tree itself: read when `open` first turns true and on Refresh, never while closed.
function ChangesBody({ session, open }: { session: Session; open: boolean }) {
  const [nonce, setNonce] = useState(0) // Refresh: a new read of the same tree
  const [tree, setTree] = useState<GitStatus | null>(null)
  const [error, setError] = useState<string | null>(null)
  // Nothing held and nothing failed between reads means a read is in flight; storing that too would
  // be a third way of saying "no answer yet" and one of them would eventually disagree.
  const loading = open && tree === null && error === null

  // A different session is a different tree: the old one must never sit under the new name, so a
  // session change drops what is on screen. A refresh does not — see below.
  useEffect(() => {
    setTree(null)
    setError(null)
  }, [session.id])

  // One effect owns every read: the panel opened, the route moved to another session, or the operator
  // pressed Refresh. `stale` drops an answer that arrives after any of them, so one session's diff can
  // never be painted under another one's name.
  useEffect(() => {
    if (!open) return
    let stale = false
    // A failure leaves the tree alone on purpose: an operator reading a diff would rather see the last
    // read plus the reason it is out of date than a blank panel that may as well be empty.
    api
      .gitStatus(session.id)
      .then((next) => {
        if (!stale) {
          setTree(next)
          setError(null)
        }
      })
      .catch((reason: unknown) => {
        if (!stale) setError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [open, session.id, nonce])

  const files = tree?.files ?? []
  const parsed = useMemo(() => (tree ? parseDiff(tree.diff, tree.truncated) : []), [tree])
  // the porcelain code and the diff section meet on the path git printed, unquoted on both sides
  const sectioned = new Set(parsed.map((d) => d.newPath || d.oldPath))
  const codes = new Map(files.map((f) => [unquotePath(f.path), f.status]))
  return (
    <div className="changes-body">
        <div className="changes-actions">
          <button type="button" className="quiet" disabled={loading} onClick={() => setNonce((n) => n + 1)}>
            Refresh
          </button>
        </div>
        {error ? <p className="notice" role="alert">{error}</p> : null}
        {loading ? <p className="meta">Reading the work tree…</p> : null}
        {tree?.not_git_repo ? <p className="meta">This directory is not a git repository.</p> : null}
        {tree && !tree.not_git_repo && files.length === 0 ? <p className="meta">No changes.</p> : null}
        {tree && !tree.not_git_repo && files.length > 0 ? (
          <>
            <p className="meta">{FILES(files.length)}</p>
            <ul className="changes-files">
              {files.map((f) => (
                <li key={f.path}>
                  {/* The porcelain code and the path, both as text: a work tree can hold a file named
                      like markup, and this is the one place a repository names itself. */}
                  <span className="changes-code">{f.status}</span>
                  <span className="changes-path">{unquotePath(f.path)}</span>
                  {sectioned.has(unquotePath(f.path)) ? null : (
                    <span className="changes-note">
                      {tree.truncated ? 'not in the shown diff' : f.status === '??' ? 'untracked, no diff' : 'no diff'}
                    </span>
                  )}
                </li>
              ))}
            </ul>
            {tree.truncated ? <p className="notice">The diff was cut — this is not the whole change.</p> : null}
            {parsed.map((d, i) => (
              <DiffFileView key={i} file={d} code={codes.get(d.newPath || d.oldPath) ?? ''} />
            ))}
          </>
        ) : null}
    </div>
  )
}

// The work tree beside the conversation, on the right. It mounts only while open, so a closed
// sidebar costs no git process; the close button hands focus back to the header button.
function ChangesSidebar({ session, onClose }: { session: Session; onClose: () => void }) {
  return (
    <aside className="changes-panel" id="changes-panel" aria-label="Changes">
      <div className="changes-panel-head">
        <h3 className="cell-name">Changes</h3>
        <button type="button" className="button button--icon" aria-label="Close changes" title="Close changes" onClick={onClose}>
          <CloseIcon size={16} />
        </button>
      </div>
      <ChangesBody session={session} open />
    </aside>
  )
}