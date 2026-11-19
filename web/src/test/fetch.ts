import { vi } from 'vitest'

export interface Call {
  url: string
  method: string
  headers: Headers
  body: string | null
  // The fragment as it stood WHEN the request was sent: the pairing code must already be gone by then,
  // and only a value captured at call time can say so.
  hash: string
}

export const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

// The session header reads GET /sessions/{id}/usage on its own schedule (mount, each idle). A queued
// stub cannot serve it without every unrelated row having to count it, so usage reads are answered
// apart from the queue: by default `{supported:false}` (the header draws nothing), and unrecorded.
// A row about the usage line calls stubUsage(...) to script the answers and read the calls back.
const USAGE_URL = /^\/api\/v1\/sessions\/[^/]+\/usage$/
let usageQueue: Array<Response | { promise: Promise<Response> } | Error> | null = null
let usageCalls: Call[] = []

export function stubUsage(...queue: Array<Response | { promise: Promise<Response> } | Error>): Call[] {
  usageQueue = queue
  usageCalls = []
  return usageCalls
}

export function resetUsage(): void {
  usageQueue = null
  usageCalls = []
}

// null = not a usage read, the caller's own queue handles it.
export function answerUsage(url: string, init: RequestInit): Promise<Response> | null {
  if (!USAGE_URL.test(url)) return null
  if (usageQueue === null) return Promise.resolve(json(200, { supported: false }))
  usageCalls.push({
    url,
    method: init.method ?? 'GET',
    headers: new Headers(init.headers),
    body: typeof init.body === 'string' ? init.body : null,
    hash: location.hash,
  })
  const next = usageQueue.shift()
  if (next === undefined) return Promise.resolve(json(200, { supported: false }))
  if (next instanceof Error) return Promise.reject(next)
  return next instanceof Response ? Promise.resolve(next) : next.promise
}

// The project screens read what the event stream does not carry (the project list, a repository
// summary, the providers, the folder browser, a project's work tree) on their own schedule. Like usage,
// those GETs are answered apart from the queue, so the many rows about snapshots and events do not
// have to count them: by default with one project p1 and quiet answers. A row about one of them calls
// stubSide({ name: [answers…] }) to script it (each call takes the next answer, then the default) and
// reads the calls back from the array it returns.
export const SIDE_PROJECT = {
  id: 'p1',
  name: 'p1',
  path: 'C:\\work\\p1',
  created_at: '2026-01-01T00:00:00Z',
  sessions: {},
  waiting: 0,
  busy: 0,
}

// git: the project screen's Changes cell reads /git/status on mount. The session screen's Changes
// rows script that same URL in their own queue, so it is a side read only while a project route is shown.
const SIDE: Record<string, { match: RegExp; fallback: () => Response; when?: () => boolean }> = {
  projects: { match: /^\/api\/v1\/projects$/, fallback: () => json(200, { as_of_seq: 0, projects: [SIDE_PROJECT] }) },
  providers: {
    match: /^\/api\/v1\/providers$/,
    fallback: () => json(200, { providers: [{ name: 'fake', status: 'available' }] }),
  },
  suggestions: { match: /^\/api\/v1\/projects\/suggestions$/, fallback: () => json(200, { suggestions: [] }) },
  dirs: {
    match: /^\/api\/v1\/fs\/dirs(\?|$)/,
    fallback: () => json(200, { path: null, parent: null, entries: [], truncated: false }),
  },
  repo: { match: /^\/api\/v1\/projects\/[^/]+\/repo$/, fallback: () => json(200, { git: false }) },
  // messages: the session screen's transcript reads on mount and after each finished run, so it is a
  // side read like usage; the Transcript rows script it with stubSide({ messages: [...] }).
  messages: {
    match: /^\/api\/v1\/sessions\/[^/]+\/messages(\?|$)/,
    fallback: () => json(200, { messages: [], truncated: false }),
  },
  git: {
    match: /^\/api\/v1\/git\/status\?/,
    when: () => location.hash.startsWith('#/projects/'),
    fallback: () =>
      json(200, { status: '', files: [], diff_stat: '', diff: '', truncated: false, not_git_repo: true }),
  },
}

export type SideAnswer = Response | Error | { promise: Promise<Response> }
let sideQueues: Record<string, SideAnswer[]> = {}
let sideCalls: Call[] = []

export function stubSide(queues: Partial<Record<keyof typeof SIDE, SideAnswer[]>>): Call[] {
  sideQueues = { ...queues } as Record<string, SideAnswer[]>
  sideCalls = []
  return sideCalls
}

export function resetSide(): void {
  sideQueues = {}
  sideCalls = []
}

// null = not a side read, the caller's own queue handles it.
export function answerSide(url: string, init: RequestInit): Promise<Response> | null {
  if ((init.method ?? 'GET') !== 'GET') return null
  const name = Object.keys(SIDE).find((k) => SIDE[k]!.match.test(url) && (SIDE[k]!.when?.() ?? true))
  if (name === undefined) return null
  sideCalls.push({ url, method: 'GET', headers: new Headers(init.headers), body: null, hash: location.hash })
  const next = sideQueues[name]?.shift()
  if (next === undefined) return Promise.resolve(SIDE[name]!.fallback())
  if (next instanceof Error) return Promise.reject(next)
  return next instanceof Response ? Promise.resolve(next) : next.promise
}

// Replaces global fetch: each call consumes one queued entry (an Error rejects, like a network failure)
// and is recorded. Undo with vi.unstubAllGlobals().
export function stubFetch(...queue: Array<Response | Error>): Call[] {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      calls.push({
        url,
        method: init.method ?? 'GET',
        headers: new Headers(init.headers),
        body: typeof init.body === 'string' ? init.body : null,
        hash: location.hash,
      })
      const next = queue.shift()
      if (!next) throw new Error('fetch stub: queue is empty')
      if (next instanceof Error) throw next
      return next
    }),
  )
  return calls
}
