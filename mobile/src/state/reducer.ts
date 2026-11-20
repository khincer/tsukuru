// Ported verbatim from web/src/state/reducer.ts (events, sessions, approvals, reset,
// needsApprovals, isReset, readStatus).
import type { components } from '../api/schema'

type Event = components['schemas']['Event']
type Session = components['schemas']['Session']
type Approval = components['schemas']['Approval']
type CommandState = components['schemas']['CommandState']
type SessionsResponse = components['schemas']['SessionsResponse']
type ApprovalsResponse = components['schemas']['ApprovalsResponse']

export interface State {
  lastSeq: number
  events: Event[]
  sessions: Session[]
  status: Record<string, { value: string; seq: number }>
  approvals: Approval[]
  approvalsAsOf: number
  commands: Record<string, { state: CommandState; reason?: string; seq: number }>
}

export const initialState: State = {
  lastSeq: 0,
  events: [],
  sessions: [],
  status: {},
  approvals: [],
  approvalsAsOf: -1,
  commands: {},
}

export type Action =
  | { type: 'events'; events: Event[] }
  | { type: 'sessions'; res: SessionsResponse }
  | { type: 'approvals'; res: ApprovalsResponse }
  | { type: 'reset' }

export function reducer(s: State, a: Action): State {
  switch (a.type) {
    case 'events':
      return reduceEvents(s, a.events)
    case 'sessions':
      return reduceSessions(s, a.res)
    case 'approvals':
      if (a.res.as_of_seq < s.approvalsAsOf) return s
      return { ...s, approvals: a.res.approvals, approvalsAsOf: a.res.as_of_seq }
    case 'reset':
      return initialState
  }
}

function reduceEvents(s: State, events: Event[]): State {
  let lastSeq = s.lastSeq
  let changed = false
  const nextEvents = s.events.slice()
  const nextStatus = { ...s.status }
  const nextCommands = { ...s.commands }

  for (const e of events) {
    if (e.seq <= lastSeq) continue
    nextEvents.push(e)
    lastSeq = e.seq
    changed = true

    if (e.type === 'provider.session.status') {
      const sid = e.payload.session_id
      const value = readStatus(e.payload.raw)
      if (sid && value) {
        const cur = nextStatus[sid]
        if (!cur || e.seq > cur.seq) {
          nextStatus[sid] = { value, seq: e.seq }
        }
      }
    } else if (e.type === 'command.transitioned') {
      const cid = e.payload.command_id
      if (cid) {
        nextCommands[cid] = { state: e.payload.state, reason: e.payload.reason, seq: e.seq }
      }
    }
  }

  if (!changed) return s
  return { ...s, events: nextEvents, lastSeq, status: nextStatus, commands: nextCommands }
}

// payload.raw is the provider's SSE properties verbatim (commands.Ingest), so the type sits at
// raw.status.type — the same path the Node's own SessionStatus reads. The adapter logs only
// busy and idle, so anything else is noise and leaves the stored status alone.
export function readStatus(raw: Record<string, unknown> | undefined): string | null {
  const status = raw?.status as { type?: string } | undefined
  const type = status?.type
  return type === 'busy' || type === 'idle' ? type : null
}

function reduceSessions(s: State, res: SessionsResponse): State {
  const nextStatus = { ...s.status }
  for (const sess of res.sessions) {
    const cur = nextStatus[sess.id]
    if (!cur || res.as_of_seq > cur.seq) {
      nextStatus[sess.id] = { value: sess.status, seq: res.as_of_seq }
    }
  }
  return { ...s, sessions: res.sessions, status: nextStatus }
}

export function needsApprovals(e: Event): boolean {
  return (
    e.type === 'provider.permission.asked' ||
    e.type === 'provider.permission.replied' ||
    e.type === 'command.transitioned' ||
    e.type === 'node.abort'
  )
}

export const isReset = (asOf: number, at: number): boolean => asOf < at
