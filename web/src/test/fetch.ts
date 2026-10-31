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
