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
