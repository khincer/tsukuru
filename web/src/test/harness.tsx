import { act } from '@testing-library/react'
import { vi } from 'vitest'
import type { components } from '../api/schema'
import { answerSide, answerUsage, json, type Call } from './fetch'
import { stubWebSocket, type MockWebSocket } from './mockws'
import { setToken } from '../token/token'

type Session = components['schemas']['Session']

// The parts of the app test harness both suites need: one fetch stub, one socket double, one set of
// event frames. Two divergent copies of the stub that the token audit leans on would be worse than
// the duplication it saves, so this module is the single place they live.

export const TOKEN = 'aud1t-t0ken_value'

// A queued response the test opens when it chooses: the S8 rows need a request in flight while the
// stream keeps folding events, which an already-resolved Response cannot express.
export interface Gate {
  promise: Promise<Response>
  open(body: unknown, status?: number): void
}

export function gate(): Gate {
  let open!: (r: Response) => void
  const promise = new Promise<Response>((r) => {
    open = r
  })
  return {
    promise,
    open: (body, status = 200) => {
      open(json(status, body))
    },
  }
}

export async function openGate(open: () => void): Promise<void> {
  await act(async () => {
    open()
  })
}

// The shared stub cannot hold a response open, so these rows drive their own queue. An Error entry
// rejects, like a network failure.
export function stubQueuedFetch(...items: Array<Response | Gate | Error>): Call[] {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const usage = answerUsage(url, init)
      if (usage) return usage
      const side = answerSide(url, init)
      if (side) return side
      calls.push({
        url,
        method: init.method ?? 'GET',
        headers: new Headers(init.headers),
        body: typeof init.body === 'string' ? init.body : null,
        hash: location.hash,
      })
      const next = items.shift()
      if (!next) throw new Error('fetch stub: queue is empty')
      if (next instanceof Error) throw next
      return next instanceof Response ? next : next.promise
    }),
  )
  return calls
}

export async function fold(ws: MockWebSocket, ...frames: string[]): Promise<void> {
  for (const f of frames) ws.message(f)
  await act(async () => {})
}

// A status frame: the envelope session_id drives the unknown-session refetch, and the Node's own
// SessionStatus reads the type out of raw.status.type, so the badge test must put it there.
export const statusEvent = (seq: number, type: string, sessionId = 's1') =>
  JSON.stringify({
    seq,
    ts: '2026-01-01T00:00:00Z',
    type: 'provider.session.status',
    session_id: sessionId,
    payload: { session_id: sessionId, raw: { status: { type } } },
  })

// A row for a snapshot the routing rows need, where the project and the status are the point. Kept
// apart from the sessionsRes shape in App.test.tsx, which several of its rows pin to s1..sn / p1.
export const one = (
  over: Partial<Record<'id' | 'project_id' | 'directory' | 'title' | 'status' | 'provider', string>> & {
    project?: string | null
  } = {},
): Session => ({
  id: 's1',
  project_id: 'p1',
  directory: 'src/web',
  title: 'i18n work',
  updated: 0,
  provider: 'fake',
  // the Tsukuru project the Node put it in: the side channel's default project p1
  project: 'p1',
  ...over,
  // the fixture takes plain strings so the call sites read as data; the schema is a narrower union
  status: (over.status ?? 'idle') as Session['status'],
})
export const snap = (asOf: number, rows: ReturnType<typeof one>[]) => json(200, { as_of_seq: asOf, sessions: rows })

export const approvalsFor = (asOf: number, sessionId: string, n: number, project: string | null = 'p1') =>
  json(200, {
    as_of_seq: asOf,
    approvals: Array.from({ length: n }, (_, i) => ({
      permission_id: `per_${i}`,
      session_id: sessionId,
      asked_seq: 1,
      project,
    })),
  })

// The preamble the screen rows need: a stored token, a socket double, and a fetch queue. The rows
// in App.test.tsx that assert on it spell it out; these only need it to happen.
export function boot(...items: Array<Response | Gate | Error>) {
  const calls = stubQueuedFetch(...items)
  const sockets = stubWebSocket()
  setToken(TOKEN)
  return { calls, sockets }
}