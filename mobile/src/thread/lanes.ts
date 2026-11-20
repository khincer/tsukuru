// Ported verbatim from web/src/state/lanes.ts. The busy/idle reading is the mobile reducer's own.
import type { components } from '../api/schema'
import { readStatus } from '../state/reducer'
import { TERMINAL } from './trace'

type Event = components['schemas']['Event']

// The lanes of a project screen (design.md 9): when each agent worked, when it waited on the operator
// and when the operator spoke, over the last two hours. Pure: the clock is a parameter, so a test and
// a render of the same events draw the same track. Only the events the client holds are read.

export const WINDOW = 2 * 60 * 60 * 1000

/** A stretch of time in epoch milliseconds, start before end. */
export interface Span {
  start: number
  end: number
}

export interface Lane {
  /** The session was busy, clipped to the window. */
  busy: Span[]
  /** A permission it asked for was not answered yet, clipped to the window. */
  waiting: Span[]
  /** Each prompt the operator sent inside the window. */
  prompts: number[]
  /** When the busy run still going at now began, unclipped; absent when not busy or not known. */
  busySince?: number
  /** When the last finished busy run ended, unclipped. */
  idleSince?: number
}

export interface LaneOptions {
  now: number
  /** The session's current status is busy (the badge's own value). */
  busyNow: boolean
  /** Permission ids of this session the Node still holds as pending. */
  pending: ReadonlySet<string>
}

export function laneOf(events: Event[], sessionId: string, { now, busyNow, pending }: LaneOptions): Lane {
  const mine = Array.from(new Map(events.filter((e) => e.session_id === sessionId).map((e) => [e.seq, e])).values()).sort(
    (a, b) => a.seq - b.seq,
  )
  const busy: Span[] = []
  const prompts: number[] = []
  const asked = new Map<string, number>()
  const answered = new Map<string, number>()
  let open: number | undefined
  let idleSince: number | undefined
  let last: number | undefined

  for (const e of mine) {
    const t = Date.parse(e.ts)
    if (Number.isNaN(t)) continue
    last = t
    if (e.type === 'provider.session.status') {
      const value = readStatus(e.payload.raw)
      if (value === 'busy' && open === undefined) open = t
      if (value === 'idle' && open !== undefined) {
        busy.push({ start: open, end: t })
        idleSince = t
        open = undefined
      }
    } else if (e.type === 'node.prompt') {
      prompts.push(t)
    } else if (e.type === 'provider.permission.asked') {
      if (!asked.has(e.payload.permission_id)) asked.set(e.payload.permission_id, t)
    } else if (e.type === 'provider.permission.replied') {
      const id = e.payload.permission_id
      if (id && !answered.has(id)) answered.set(id, t)
    } else if (e.type === 'command.transitioned') {
      const id = e.payload.permission_id
      if (TERMINAL.has(e.payload.state) && !answered.has(id)) answered.set(id, t)
    }
  }

  let busySince: number | undefined
  if (open !== undefined) {
    // Still busy: it runs to now. A run the badge already calls idle, with no idle row loaded, ends
    // at the last thing the client saw of it rather than at a guess.
    busy.push({ start: open, end: busyNow ? now : (last ?? open) })
    if (busyNow) busySince = open
  }

  // A wait with no answer loaded and no pending approval ended at some point the client never saw:
  // it is not drawn rather than drawn to an invented end.
  const waiting: Span[] = []
  for (const [id, start] of asked) {
    const end = answered.get(id) ?? (pending.has(id) ? now : undefined)
    if (end !== undefined) waiting.push({ start, end })
  }

  const from = now - WINDOW
  const lane: Lane = {
    busy: clip(busy, from, now),
    waiting: clip(waiting, from, now),
    prompts: prompts.filter((p) => p >= from && p <= now),
  }
  if (busySince !== undefined) lane.busySince = busySince
  if (idleSince !== undefined) lane.idleSince = idleSince
  return lane
}

function clip(spans: Span[], from: number, to: number): Span[] {
  return spans
    .map((s) => ({ start: Math.max(s.start, from), end: Math.min(s.end, to) }))
    .filter((s) => s.end > s.start)
}

/** Overlapping or touching spans joined, in time order. */
export function merge(spans: Span[]): Span[] {
  const out: Span[] = []
  for (const s of [...spans].sort((a, b) => a.start - b.start)) {
    const prev = out.at(-1)
    if (prev && s.start <= prev.end) prev.end = Math.max(prev.end, s.end)
    else out.push({ ...s })
  }
  return out
}

export const total = (spans: Span[]): number => spans.reduce((n, s) => n + (s.end - s.start), 0)

// A project's lane (the home): busy while any member is busy, waiting while any member waits, every
// member's prompts.
export function unionLanes(lanes: Lane[]): Lane {
  const union: Lane = {
    busy: merge(lanes.flatMap((l) => l.busy)),
    waiting: merge(lanes.flatMap((l) => l.waiting)),
    prompts: lanes.flatMap((l) => l.prompts).sort((a, b) => a - b),
  }
  const since = lanes.flatMap((l) => (l.busySince === undefined ? [] : [l.busySince]))
  const idle = lanes.flatMap((l) => (l.idleSince === undefined ? [] : [l.idleSince]))
  if (since.length) union.busySince = Math.min(...since)
  if (idle.length) union.idleSince = Math.max(...idle)
  return union
}

const pct = (n: number): number => Math.round(n * 1000) / 1000

/** Where a time sits on the track, as a percentage from its left edge. */
export const at = (time: number, now: number): number => pct(((time - (now - WINDOW)) / WINDOW) * 100)

// A bar is drawn from its right edge: the CSS minimum width of a short bar then grows back in time,
// so a wait asked seconds ago is visible and never crosses the now line.
export const place = (span: Span, now: number): { left: number; right: number; width: number } => ({
  left: at(span.start, now),
  right: pct(((now - span.end) / WINDOW) * 100),
  width: pct(((span.end - span.start) / WINDOW) * 100),
})

/** The whole hours of the reader's own clock that fall inside the window. */
export function hourMarks(now: number): number[] {
  const from = now - WINDOW
  const d = new Date(from)
  d.setMinutes(0, 0, 0)
  if (d.getTime() <= from) d.setHours(d.getHours() + 1)
  const marks: number[] = []
  while (d.getTime() <= now) {
    marks.push(d.getTime())
    d.setHours(d.getHours() + 1)
  }
  return marks
}

export function duration(ms: number): string {
  if (ms < 60_000) return 'under a minute'
  const m = Math.round(ms / 60_000)
  if (m < 60) return `${m} min`
  const h = Math.floor(m / 60)
  return m % 60 ? `${h} h ${m % 60} min` : `${h} h`
}

// The track is an image to a screen reader, so its name says what the picture shows.
export function laneSentence(name: string, lane: Lane): string {
  if (lane.busy.length === 0 && lane.waiting.length === 0 && lane.prompts.length === 0) {
    return `${name}: nothing in the last 2 hours.`
  }
  // only what happened: a part that did not is left out rather than read as nothing
  const parts: string[] = []
  if (lane.busy.length) parts.push(`worked ${duration(total(merge(lane.busy)))}`)
  if (lane.waiting.length) parts.push(`waited on you ${duration(total(merge(lane.waiting)))}`)
  const n = lane.prompts.length
  if (n) parts.push(`${n} ${n === 1 ? 'prompt' : 'prompts'}`)
  return `${name}: ${parts.join(', ')} in the last 2 hours.`
}
