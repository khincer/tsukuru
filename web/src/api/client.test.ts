import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '../test/fetch'
import { getToken, setToken, subscribe } from '../token/token'
import { api, ApiError } from './client'

const T = 'tok-SECRET_123'
const envelope = (status: number, code: string, message: string) => json(status, { error: { code, message } })
const caught = (p: Promise<unknown>) =>
  p.then(
    () => {
      throw new Error('expected a rejection')
    },
    (e: unknown) => e as ApiError,
  )

beforeEach(() => {
  sessionStorage.clear()
  setToken(T)
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('requests', () => {
  it('sends Authorization: Bearer on every call, relative URLs, the token nowhere else', async () => {
    const calls = stubFetch(
      json(200, { as_of_seq: 1, sessions: [] }),
      json(200, { as_of_seq: 1, approvals: [] }),
      json(200, { command_id: 'c1', state: 'ACKNOWLEDGED' }),
      new Response(null, { status: 202 }),
      new Response(null, { status: 204 }),
      json(200, { events: [], as_of_seq: 9 }),
    )
    await api.sessions()
    await api.approvals()
    await api.reply('p1', 'once')
    await api.prompt('s1', 'hi')
    await api.abort('s1')
    await api.probe(3)

    expect(calls).toHaveLength(6)
    for (const c of calls) {
      expect(c.headers.get('Authorization')).toBe(`Bearer ${T}`)
      expect(c.url.startsWith('/api/v1/')).toBe(true)
      expect(c.url).not.toContain(T)
      expect(c.body ?? '').not.toContain(T)
      expect([...c.headers.values()].filter((v) => v.includes(T))).toHaveLength(1)
    }
  })

  it('builds method, path, query and body per endpoint', async () => {
    const calls = stubFetch(
      json(200, { as_of_seq: 1, approvals: [] }),
      json(200, { command_id: 'c1', state: 'ACKNOWLEDGED' }),
      new Response(null, { status: 202 }),
      new Response(null, { status: 204 }),
      json(200, { events: [], as_of_seq: 9 }),
    )
    await api.approvals()
    await api.reply('p1', 'reject')
    await api.prompt('s1', '  as typed ')
    await api.abort('s1')
    const head = await api.probe(7)

    const [approvals, reply, prompt, abort, probe] = calls
    expect([approvals?.method, approvals?.url]).toEqual(['GET', '/api/v1/approvals?state=pending'])
    expect([reply?.method, reply?.url, reply?.body]).toEqual([
      'POST',
      '/api/v1/approvals/p1/reply',
      '{"reply":"reject"}',
    ])
    expect(reply?.headers.get('Content-Type')).toBe('application/json')
    expect([prompt?.method, prompt?.url, prompt?.body]).toEqual([
      'POST',
      '/api/v1/sessions/s1/prompt',
      '{"text":"  as typed "}',
    ])
    // the Node decodes a JSON body on abort too: no body would be a 400
    expect([abort?.method, abort?.url, abort?.body]).toEqual(['POST', '/api/v1/sessions/s1/abort', '{}'])
    expect(abort?.headers.get('Content-Type')).toBe('application/json')
    expect([probe?.method, probe?.url]).toEqual(['GET', '/api/v1/events?from_seq=7&limit=1'])
    expect(head).toBe(9)
  })

  it('percent-encodes path ids (a/b -> a%2Fb)', async () => {
    const calls = stubFetch(
      json(200, { command_id: 'c', state: 'ACKNOWLEDGED' }),
      new Response(null, { status: 202 }),
      new Response(null, { status: 204 }),
      new Response(null, { status: 204 }),
    )
    await api.reply('a/b', 'once')
    await api.prompt('a/b', 'x')
    await api.abort('a/b')
    await api.abort('x y?#')
    expect(calls.map((c) => c.url)).toEqual([
      '/api/v1/approvals/a%2Fb/reply',
      '/api/v1/sessions/a%2Fb/prompt',
      '/api/v1/sessions/a%2Fb/abort',
      '/api/v1/sessions/x%20y%3F%23/abort',
    ])
  })

  it('sessions(t) uses the explicit token; without one it uses the stored token', async () => {
    const calls = stubFetch(json(200, { as_of_seq: 1, sessions: [] }), json(200, { as_of_seq: 1, sessions: [] }))
    await api.sessions('pasted')
    await api.sessions()
    expect(calls.map((c) => c.headers.get('Authorization'))).toEqual(['Bearer pasted', `Bearer ${T}`])
  })

  it('omits Authorization when no token is stored (never "Bearer null")', async () => {
    sessionStorage.clear()
    const calls = stubFetch(json(200, { as_of_seq: 1, approvals: [] }))
    await api.approvals()
    expect(calls[0]?.headers.has('Authorization')).toBe(false)
  })

  it.each([
    [{ command_id: 'c1', state: 'ACKNOWLEDGED' }],
    [{ command_id: 'c2', state: 'REJECTED', reason: 'already_resolved' }],
    [{ command_id: 'c3', state: 'FAILED' }],
  ] as const)('reply resolves a 200 with its response-time state as data: %j', async (body) => {
    stubFetch(json(200, body))
    await expect(api.reply('p1', 'once')).resolves.toEqual(body)
  })

  it('202 and 204 bodies are never parsed', async () => {
    const accepted = new Response('not json', { status: 202 })
    const noContent = new Response(null, { status: 204 })
    const spies = [vi.spyOn(accepted, 'json'), vi.spyOn(noContent, 'json')]
    stubFetch(accepted, noContent)
    await expect(api.prompt('s1', 'hi')).resolves.toBeUndefined()
    await expect(api.abort('s1')).resolves.toBeUndefined()
    expect(spies[0]).not.toHaveBeenCalled()
    expect(spies[1]).not.toHaveBeenCalled()
  })
})

describe('errors', () => {
  it.each([
    [400, 'bad_request', 'invalid request body'],
    [403, 'host_forbidden', 'host not allowed'],
    [404, 'unknown_permission', 'unknown permission'],
    [413, 'payload_too_large', 'request body over 64 KiB'],
    [415, 'unsupported_media_type', 'Content-Type must be application/json'],
    [502, 'provider_error', 'provider call failed'],
    [500, 'internal', 'internal error'],
  ])('%i surfaces the envelope and keeps the token', async (status, code, message) => {
    stubFetch(envelope(status, code, message))
    const e = await caught(api.approvals())
    expect(e).toBeInstanceOf(ApiError)
    expect([e.status, e.code, e.message]).toEqual([status, code, message])
    expect(getToken()).toBe(T)
  })

  it('401 on a stored-token call clears the token (subscribers notified) and throws', async () => {
    const onChange = vi.fn()
    subscribe(onChange)
    stubFetch(envelope(401, 'unauthorized', 'missing or invalid token'))
    const e = await caught(api.approvals())
    expect([e.status, e.code]).toEqual([401, 'unauthorized'])
    expect(getToken()).toBeNull()
    expect(onChange).toHaveBeenCalledTimes(1)
  })

  it('403 does not clear the token or notify', async () => {
    const onChange = vi.fn()
    subscribe(onChange)
    stubFetch(envelope(403, 'origin_forbidden', 'origin not allowed'))
    await caught(api.sessions())
    expect(getToken()).toBe(T)
    expect(onChange).not.toHaveBeenCalled()
  })

  it('401 on sessions(t) with an explicit token leaves the stored state alone', async () => {
    stubFetch(envelope(401, 'unauthorized', 'missing or invalid token'))
    const e = await caught(api.sessions('wrong'))
    expect(e.status).toBe(401)
    expect(getToken()).toBe(T)
  })

  it('a non-JSON error body falls back to http_<status> with a generic message (Broken body)', async () => {
    stubFetch(new Response('<html><body>Bad Gateway</body></html>', { status: 502 }))
    const e = await caught(api.sessions())
    expect([e.status, e.code]).toEqual([502, 'http_502'])
    expect(e.message).toContain('502')
    expect(e.message).not.toContain('<')
  })

  it.each([['{}'], ['null'], ['[]'], ['{"error":"boom"}'], ['{"error":{"code":1,"message":2}}'], ['']])(
    'a JSON body that is not the envelope (%j) falls back to http_<status>',
    async (body) => {
      stubFetch(new Response(body, { status: 500 }))
      const e = await caught(api.sessions())
      expect([e.status, e.code]).toEqual([500, 'http_500'])
      expect(e.message).toContain('500')
    },
  )

  it('a 200 with a non-JSON body is a typed ApiError, not a raw SyntaxError (added)', async () => {
    stubFetch(new Response('<html>', { status: 200 }))
    const e = await caught(api.sessions())
    expect(e).toBeInstanceOf(ApiError)
    expect([e.status, e.code]).toEqual([200, 'bad_body'])
  })

  it('a network failure is status 0 / network, without the raw failure text', async () => {
    stubFetch(new TypeError(`Failed to fetch /api/v1/sessions?x=${T}`))
    const e = await caught(api.sessions())
    expect(e).toBeInstanceOf(ApiError)
    expect([e.status, e.code, e.message]).toEqual([0, 'network', 'cannot reach the Node'])
    expect(getToken()).toBe(T)
  })

  it('the token is in no ApiError message and no console output (401 and 500 runs)', async () => {
    const spies = (['log', 'info', 'warn', 'error', 'debug'] as const).map((m) => vi.spyOn(console, m))
    stubFetch(
      envelope(500, 'internal', 'internal error'),
      new Response('<html>oops</html>', { status: 500 }), // the generic fallback message
      envelope(401, 'unauthorized', 'missing or invalid token'),
    )
    const e500 = await caught(api.approvals())
    const e500html = await caught(api.approvals())
    const e401 = await caught(api.approvals())
    expect([e500.code, e500html.code, e401.status]).toEqual(['internal', 'http_500', 401])
    for (const e of [e500, e500html, e401]) {
      expect(e.message).not.toContain(T)
      expect(String(e)).not.toContain(T)
      expect(JSON.stringify(e)).not.toContain(T)
    }
    for (const s of spies) expect(s).not.toHaveBeenCalled()
  })
})
