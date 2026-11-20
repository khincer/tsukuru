// Ported from web/src/components/chronicleModel.ts. Differences: REASON and clock live here (on web
// they are the session screen's), and the provider words and approval facts are the mobile ones.
import type { components } from '../api/schema'
import { describeApproval } from '../approvals/describeApproval'
import { providerLabel } from '../projects/model'
import { readStatus } from '../state/reducer'
import { duration } from './lanes'
import { commandTraces, type Trace } from './trace'

type Event = components['schemas']['Event']
type Session = components['schemas']['Session']

// design.md 14.1: the overview's chronicle is plain sentences, never event types or payloads. One row
// says who did what, in words, and how it ended. Pure and text only: the screen renders each part as
// text, so nothing a provider wrote can become markup.

/** A run of the sentence: `who` is set in weight, `code` in mono. */
export interface Part {
  text: string
  kind?: 'who' | 'code'
}

export interface Outcome {
  text: string
  /** accent: waiting on the operator; rust: a fault or a high risk. Otherwise muted. */
  tone?: 'accent' | 'rust'
}

export interface StoryRow {
  key: string
  seq: number
  ts: string
  sessionId: string
  parts: Part[]
  outcome?: Outcome
  /** Set on the row a command folded into. */
  commandId?: string
}

// From web/src/components/SessionScreen.tsx: the one reason a stopped command is not a fault, and
// the clock the reader reads, in their own zone.
export const REASON: Record<string, string> = {
  already_resolved: 'Already resolved — the answer was already in.',
}

export const clock = (ts: string): string => {
  const at = new Date(ts)
  return Number.isNaN(at.getTime()) ? ts : at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
}

export const textOf = (parts: Part[]): string => parts.map((p) => p.text).join('')

const LONG = 140

const clip = (text: string, max = LONG): string => {
  const flat = text.replace(/\s+/g, ' ').trim()
  return flat.length <= max ? flat : `${flat.slice(0, max - 1).trimEnd()}…`
}

const who = (text: string): Part => ({ text, kind: 'who' })
const code = (text: string): Part => ({ text, kind: 'code' })

// A shell tool is asked to "run" its command line; any other tool is named and "used" on what it
// touches. The words are the approval card's own (describeApproval), so the row and the card agree.
const SHELL = /^(bash|shell|sh|command|run|exec|terminal|powershell)$/i

interface Request {
  /** What the request is about, set as code, or null when the provider named nothing. */
  what: string | null
  /** The tool, when it is not a shell. */
  tool: string | null
  more: number
  risk: string | null
}

function request(raw: Record<string, unknown> | undefined): Request {
  const facts = describeApproval({ permission_id: '', session_id: '', asked_seq: 0, project: null, raw })
  const resources = (Array.isArray(raw?.resources) ? raw.resources : [raw?.resources])
    .filter((r): r is string => typeof r === 'string' && r.trim() !== '')
    .map((r) => r.trim())
  const risk = facts.risk === 'high' ? (facts.markers[0] ?? null) : null
  if (resources.length === 0) return { what: facts.action ? clip(facts.action) : null, tool: null, more: 0, risk }
  const tool = facts.action && !SHELL.test(facts.action) && facts.action !== resources[0] ? facts.action : null
  return { what: clip(resources[0]!), tool, more: resources.length - 1, risk }
}

// The sentence after the subject: "run `x`", "use Edit on `x`", with "and N more" outside the code.
function object(r: Request, lead: string): Part[] {
  if (r.what === null) return []
  const more = r.more > 0 ? [{ text: ` and ${r.more} more` }] : []
  return [{ text: r.tool ? `${lead}use ${r.tool} on ` : `${lead}run ` }, code(r.what), ...more]
}

function replyObject(r: Request | undefined): Part[] {
  if (!r || r.what === null) return [{ text: ' the request' }]
  const more = r.more > 0 ? [{ text: ` and ${r.more} more` }] : []
  return [{ text: r.tool ? ` ${r.tool} on ` : ' ' }, code(r.what), ...more]
}

function commandOutcome(t: Trace): Outcome {
  if (t.state === 'SUCCEEDED') return { text: '✓ Delivered' }
  if (t.state === 'FAILED') {
    const msg = t.error?.message ? `: ${clip(t.error.message)}` : ''
    return { text: `× Not delivered${msg}`, tone: 'rust' }
  }
  if (t.state === 'CANCELLED' || t.state === 'REJECTED') {
    return { text: t.reason ? `◐ Stopped: ${REASON[t.reason] ?? t.reason}` : '◐ Stopped' }
  }
  return { text: '◐ Delivering' }
}

const str = (v: unknown): string | null => (typeof v === 'string' && v.trim() ? v.trim() : null)

// session.error carries {error:{name, data:{message}}}; only a string is ever shown.
function errorMessage(raw: Record<string, unknown> | undefined): string {
  const error = raw?.error as { message?: unknown; data?: { message?: unknown } } | string | undefined
  const msg =
    typeof error === 'object' && error !== null ? (str(error.data?.message) ?? str(error.message)) : str(error)
  return clip(msg ?? str(raw?.message) ?? 'Error')
}

const verdict = (reply: unknown): 'You approved' | 'You rejected' | null =>
  reply === 'reject' ? 'You rejected' : reply === 'once' || reply === 'always' ? 'You approved' : null

export function storyRows(
  events: Event[],
  { sessions, pending }: { sessions: Session[]; pending: ReadonlySet<string> },
): StoryRow[] {
  const byId = new Map(sessions.map((s) => [s.id, s]))
  const mine = Array.from(
    new Map(events.filter((e) => e.session_id !== undefined && byId.has(e.session_id)).map((e) => [e.seq, e])).values(),
  ).sort((a, b) => a.seq - b.seq)

  const asks = new Map<string, Request>()
  for (const e of mine) {
    if (e.type === 'provider.permission.asked' && !asks.has(e.payload.permission_id)) {
      asks.set(e.payload.permission_id, request(e.payload.raw))
    }
  }
  const traces = commandTraces(mine)
  const commanded = new Set(traces.map((t) => t.permissionId))

  const rows: StoryRow[] = []
  const busySince = new Map<string, number>()
  for (const e of mine) {
    const sid = e.session_id!
    const name = providerLabel(byId.get(sid)?.provider ?? e.provider ?? 'agent')
    const base = { key: `e${e.seq}`, seq: e.seq, ts: e.ts, sessionId: sid }
    switch (e.type) {
      case 'node.prompt':
        rows.push({ ...base, parts: [who('You'), { text: ` asked “${clip(e.payload.text)}”` }] })
        break
      case 'provider.permission.asked': {
        const r = asks.get(e.payload.permission_id) ?? request(e.payload.raw)
        const rest = object(r, ' asked to ')
        const outcome: Outcome | undefined = pending.has(e.payload.permission_id)
          ? { text: '◐ Waiting', tone: 'accent' }
          : r.risk
            ? { text: `High risk: ${r.risk}`, tone: 'rust' }
            : undefined
        rows.push({ ...base, parts: [who(name), ...(rest.length ? rest : [{ text: ' asked for permission' }])], outcome })
        break
      }
      case 'provider.permission.replied': {
        const id = e.payload.permission_id
        if (id && commanded.has(id)) break // the command's own row tells it
        const said = verdict(e.payload.raw?.reply ?? e.payload.raw?.response)
        const r = id ? asks.get(id) : undefined
        rows.push({
          ...base,
          parts: said ? [who(said), ...replyObject(r)] : [who(name), { text: ' got an answer to' }, ...replyObject(r)],
        })
        break
      }
      case 'provider.session.status': {
        const t = Date.parse(e.ts)
        const value = readStatus(e.payload.raw)
        if (value === 'busy' && !busySince.has(sid)) busySince.set(sid, t)
        if (value === 'idle' && busySince.has(sid)) {
          const ms = t - busySince.get(sid)!
          busySince.delete(sid)
          const after = Number.isNaN(ms) ? '' : ` after ${duration(ms)}`
          rows.push({ ...base, parts: [who(name), { text: ` went idle${after}` }], outcome: { text: '○ Idle' } })
        }
        break
      }
      case 'provider.session.error':
        rows.push({
          ...base,
          parts: [who(name), { text: ' reported an error' }],
          outcome: { text: `× ${errorMessage(e.payload.raw)}`, tone: 'rust' },
        })
        break
      case 'node.error':
        rows.push({
          ...base,
          parts: [who('Node'), { text: e.payload.op === 'abort' ? ' could not stop the session' : ' could not send your prompt' }],
          outcome: { text: `× ${clip(str(e.payload.message) ?? 'Error')}`, tone: 'rust' },
        })
        break
      case 'node.abort':
        rows.push({ ...base, parts: [who('You'), { text: ' stopped the session' }] })
        break
      default:
        break // command.transitioned folds below; anything else is not told
    }
  }

  // One row per command, at the moment the operator answered (its first transition).
  const firstSeq = new Map<string, number>()
  for (const e of mine) {
    if (e.type === 'command.transitioned' && !firstSeq.has(e.payload.command_id)) firstSeq.set(e.payload.command_id, e.seq)
  }
  for (const t of traces) {
    const said = verdict(t.reply) ?? 'You answered'
    rows.push({
      key: `c${t.commandId}`,
      seq: firstSeq.get(t.commandId) ?? 0,
      ts: t.createdAt,
      sessionId: t.sessionId,
      parts: [who(said), ...replyObject(asks.get(t.permissionId))],
      outcome: commandOutcome(t),
      commandId: t.commandId,
    })
  }
  return rows.sort((a, b) => a.seq - b.seq)
}

export interface HourGroup {
  key: string
  label: string
  rows: StoryRow[]
}

const HOUR = 3600_000

function hourOf(ms: number): number {
  const d = new Date(ms)
  d.setMinutes(0, 0, 0)
  return d.getTime()
}

// Newest first, one group per hour of the reader's clock. A day other than today is named, so an
// old run never reads as this afternoon's.
export function hourGroups(rows: StoryRow[], now: number): HourGroup[] {
  const groups = new Map<number, StoryRow[]>()
  for (const r of [...rows].sort((a, b) => b.seq - a.seq)) {
    const t = Date.parse(r.ts)
    const h = Number.isNaN(t) ? NaN : hourOf(t)
    groups.set(h, [...(groups.get(h) ?? []), r])
  }
  const today = new Date(now).toDateString()
  const iso = (ms: number) => new Date(ms).toISOString()
  return Array.from(groups, ([h, group]) => {
    if (Number.isNaN(h)) return { key: 'unknown', label: 'Unknown time', rows: group }
    const day = new Date(h).toDateString() === today ? '' : `${new Date(h).toLocaleDateString(undefined, { day: 'numeric', month: 'short' })}, `
    const end = h === hourOf(now) ? 'now' : clock(iso(h + HOUR))
    return { key: String(h), label: `${day}${clock(iso(h))} – ${end}`, rows: group }
  })
}
