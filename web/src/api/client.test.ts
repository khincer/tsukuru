import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '../test/fetch'
import { getId, getToken, setCredential, setToken, subscribe } from '../token/token'
import { api, ApiError, type MessagesResponse, type NodeInfo, type SessionUsage } from './client'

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

  it('gitStatus reads one session tree: GET, encoded session_id, no key, parsed back', async () => {
    const tree = {
      status: ' M src/main.go\n?? notes.txt\n',
      files: [{ path: 'src/main.go', status: ' M' }],
      diff_stat: ' src/main.go | 1 +\n',
      diff: 'diff --git a/src/main.go b/src/main.go\n',
      truncated: false,
      not_git_repo: false,
    }
    const calls = stubFetch(json(200, tree))
    await expect(api.gitStatus('a/b c')).resolves.toEqual(tree)
    expect([calls[0]?.method, calls[0]?.url, calls[0]?.body]).toEqual([
      'GET',
      '/api/v1/git/status?session_id=a%2Fb%20c',
      null,
    ])
    // a read: it must never carry an Idempotency-Key, and the token stays header-only
    expect(calls[0]?.headers.has('Idempotency-Key')).toBe(false)
    expect(calls[0]?.headers.get('Authorization')).toBe(`Bearer ${T}`)
    expect(calls[0]?.url).not.toContain(T)
  })

  it('messages reads one session transcript: GET, encoded id, no limit, no key, token header-only', async () => {
    const body = {
      messages: [{ id: 'm1', role: 'user', time: 1, parts: [{ type: 'text', text: 'hi', truncated: false }] }],
      truncated: false,
    }
    const calls = stubFetch(json(200, body))
    const res: MessagesResponse = await api.messages('a/b c')
    expect(res).toEqual(body)
    expect([calls[0]?.method, calls[0]?.url, calls[0]?.body]).toEqual([
      'GET',
      '/api/v1/sessions/a%2Fb%20c/messages',
      null,
    ])
    // the server default (50) applies: no limit is sent. A read, so no Idempotency-Key.
    expect(calls[0]?.url).not.toContain('limit')
    expect(calls[0]?.headers.has('Idempotency-Key')).toBe(false)
    expect(calls[0]?.headers.get('Authorization')).toBe(`Bearer ${T}`)
    expect(calls[0]?.url).not.toContain(T)
  })

  it('messages surfaces the error envelope as an ApiError without the token', async () => {
    stubFetch(envelope(502, 'provider_error', 'provider call failed'))
    const e = await caught(api.messages('s1'))
    expect(e).toBeInstanceOf(ApiError)
    expect([e.status, e.code]).toEqual([502, 'provider_error'])
    expect(e.message).not.toContain(T)
  })

  it('usage reads one session: GET, encoded id, no key, token only in the Authorization header', async () => {
    const body = { supported: true, usage: { source: 'session_total', input_tokens: 5, partial: false } }
    const calls = stubFetch(json(200, body))
    const res: SessionUsage = await api.usage('a/b c')
    expect(res).toEqual(body)
    expect([calls[0]?.method, calls[0]?.url, calls[0]?.body]).toEqual([
      'GET',
      '/api/v1/sessions/a%2Fb%20c/usage',
      null,
    ])
    expect(calls[0]?.headers.has('Idempotency-Key')).toBe(false)
    expect(calls[0]?.headers.get('Authorization')).toBe(`Bearer ${T}`)
    expect(calls[0]?.url).not.toContain(T)
    expect([...calls[0]!.headers.values()].filter((v) => v.includes(T))).toHaveLength(1)
  })

  it.each([
    [404, 'not_found', 'no such session'],
    [502, 'provider_error', 'provider call failed'],
  ])('usage maps a %d to a thrown ApiError that echoes no body and no token', async (status, code, message) => {
    stubFetch(envelope(status, code, message))
    const e = await caught(api.usage('s1'))
    expect(e).toBeInstanceOf(ApiError)
    expect([e.status, e.code]).toEqual([status, code])
    expect(e.message).not.toContain(T)
  })

  it('usage with an HTML error page is a generic ApiError, never the page', async () => {
    stubFetch(new Response('<html>SECRET page</html>', { status: 502 }))
    const e = await caught(api.usage('s1'))
    expect(e).toBeInstanceOf(ApiError)
    expect(e.status).toBe(502)
    expect(e.message).not.toContain('SECRET')
  })

  it('gitStatus surfaces the not_git_repo answer as data, not an error', async () => {
    const empty = { status: '', files: [], diff_stat: '', diff: '', truncated: false, not_git_repo: true }
    stubFetch(json(200, empty))
    await expect(api.gitStatus('s1')).resolves.toEqual(empty)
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

  it('sends a fresh Idempotency-Key on reply, prompt and abort, and on nothing else', async () => {
    const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
    const calls = stubFetch(
      json(200, { as_of_seq: 1, sessions: [] }),
      json(200, { as_of_seq: 1, approvals: [] }),
      json(200, { events: [], as_of_seq: 9 }),
      json(200, { command_id: 'c1', state: 'ACKNOWLEDGED' }),
      json(200, { command_id: 'c2', state: 'REJECTED' }),
      new Response(null, { status: 202 }),
      new Response(null, { status: 202 }),
      envelope(502, 'provider_error', 'provider call failed'),
      new Response(null, { status: 202 }),
      new Response(null, { status: 204 }),
    )
    await api.sessions()
    await api.approvals()
    await api.probe(1)
    await api.reply('p1', 'once')
    await api.reply('p1', 'reject')
    await api.prompt('s1', 'hi')
    await api.prompt('s1', 'hi') // an identical second prompt is a second action
    await caught(api.prompt('s1', 'hi')) // a 502 ...
    await api.prompt('s1', 'hi') // ... and the user's retry is a new action too
    await api.abort('s1')

    for (const c of calls.slice(0, 3)) expect(c.headers.has('Idempotency-Key')).toBe(false)
    const keys = calls.slice(3).map((c) => c.headers.get('Idempotency-Key'))
    for (const k of keys) expect(k).toMatch(UUID)
    expect(new Set(keys).size).toBe(keys.length)
    for (const c of calls.slice(3)) {
      expect(c.headers.get('Authorization')).toBe(`Bearer ${T}`)
      expect(c.headers.get('Content-Type')).toBe('application/json')
      expect(c.url).not.toContain(c.headers.get('Idempotency-Key') ?? '?')
      expect(c.body ?? '').not.toContain(c.headers.get('Idempotency-Key') ?? '?')
    }
  })

  it('throws before fetch when crypto.randomUUID is missing, with no fallback key', async () => {
    const calls = stubFetch(json(200, { command_id: 'c1', state: 'ACKNOWLEDGED' }))
    vi.stubGlobal('crypto', {})
    await expect(api.reply('p1', 'once')).rejects.toBeInstanceOf(TypeError)
    await expect(api.prompt('s1', 'hi')).rejects.toBeInstanceOf(TypeError)
    await expect(api.abort('s1')).rejects.toBeInstanceOf(TypeError)
    expect(calls).toHaveLength(0)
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

describe('auth', () => {
  const result = { id: 'd1', name: 'n', credential: 'cred-K' }

  it('exchange POSTs the code with no Authorization even when a credential is stored', async () => {
    setCredential({ credential: 'stored-K', id: 'd0' })
    const calls = stubFetch(json(201, result))
    await expect(api.exchange('C1')).resolves.toEqual(result)
    expect([calls[0]?.method, calls[0]?.url, calls[0]?.body]).toEqual(['POST', '/api/v1/auth/exchange', '{"code":"C1"}'])
    expect(calls[0]?.headers.has('Authorization')).toBe(false)
    expect(calls[0]?.headers.get('Content-Type')).toBe('application/json')
  })

  it('a 401 from exchange throws and leaves the stored credential alone', async () => {
    setCredential({ credential: 'stored-K', id: 'd0' })
    stubFetch(envelope(401, 'unauthorized', 'invalid or used code'))
    const e = await caught(api.exchange('C1'))
    expect([e.status, e.code]).toEqual([401, 'unauthorized'])
    expect([getToken(), getId()]).toEqual(['stored-K', 'd0'])
  })

  it('revoke DELETEs the encoded id with the stored credential; 204 resolves', async () => {
    setCredential({ credential: 'stored-K', id: 'd0' })
    const calls = stubFetch(new Response(null, { status: 204 }))
    await expect(api.revoke('a/b')).resolves.toBeUndefined()
    expect([calls[0]?.method, calls[0]?.url]).toEqual(['DELETE', '/api/v1/auth/devices/a%2Fb'])
    expect(calls[0]?.headers.get('Authorization')).toBe('Bearer stored-K')
  })

  it.each([401, 404])('revoke treats %i as already revoked', async (status) => {
    setCredential({ credential: 'stored-K', id: 'd0' })
    stubFetch(envelope(status, 'x', 'gone'))
    await expect(api.revoke('d0')).resolves.toBeUndefined()
  })

  it('revoke throws on a 500 and on a network failure', async () => {
    setCredential({ credential: 'stored-K', id: 'd0' })
    stubFetch(envelope(500, 'internal', 'internal error'), new TypeError('boom'))
    expect((await caught(api.revoke('d0'))).status).toBe(500)
    expect((await caught(api.revoke('d0'))).code).toBe('network')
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
    [503, 'git_unavailable', 'git is not on PATH'],
    [500, 'internal', 'internal error'],
  ])('%i surfaces the envelope and keeps the token', async (status, code, message) => {
    stubFetch(envelope(status, code, message))
    const e = await caught(api.gitStatus('s1'))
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

  it('a 422 idempotency_key_reused is an ordinary envelope error and keeps the token', async () => {
    stubFetch(envelope(422, 'idempotency_key_reused', 'idempotency key reused for a different request'))
    const e = await caught(api.reply('p1', 'once'))
    expect([e.status, e.code, e.message]).toEqual([
      422,
      'idempotency_key_reused',
      'idempotency key reused for a different request',
    ])
    expect(getToken()).toBe(T)
  })

  it('the key is in no ApiError message and no console output (422 and 502 runs)', async () => {
    const spies = (['log', 'info', 'warn', 'error', 'debug'] as const).map((m) => vi.spyOn(console, m))
    const calls = stubFetch(
      envelope(422, 'idempotency_key_reused', 'idempotency key reused for a different request'),
      envelope(502, 'provider_error', 'provider call failed'),
      new Response('<html>oops</html>', { status: 502 }),
    )
    const errs = [await caught(api.reply('p1', 'once')), await caught(api.prompt('s1', 'hi')), await caught(api.abort('s1'))]
    expect(errs.map((e) => e.status)).toEqual([422, 502, 502])
    calls.forEach((c, i) => {
      const k = c.headers.get('Idempotency-Key') ?? ''
      expect(k).not.toBe('')
      const e = errs[i] as ApiError
      for (const s of [e.message, String(e), JSON.stringify(e)]) expect(s).not.toContain(k)
    })
    for (const s of spies) expect(s).not.toHaveBeenCalled()
  })
})

describe('devices and node', () => {
  it('devices() GETs /auth/devices and node() GETs /node with the Bearer header, bodies read as typed', async () => {
    const device = {
      id: 'd1',
      name: 'Browser',
      created_at: '2026-01-01T00:00:00Z',
      last_used_at: null,
      revoked_at: null,
      current: true,
      push: false,
    }
    const info: NodeInfo = {
      node_id: 'n1',
      version: '0.1.0',
      started_at: '2026-01-01T00:00:00Z',
      provider: {
        name: 'fake',
        capabilities: {
          start_session: false,
          always_reply: false,
          permissions_durable: true,
          transcripts: true,
          queued_prompts: true,
          usage: true,
        },
      },
    }
    const calls = stubFetch(json(200, [device]), json(200, info))
    const devices = await api.devices()
    const node = await api.node()
    expect(calls.map((c) => [c.method, c.url, c.headers.get('Authorization')])).toEqual([
      ['GET', '/api/v1/auth/devices', `Bearer ${T}`],
      ['GET', '/api/v1/node', `Bearer ${T}`],
    ])
    expect(devices).toEqual([device])
    expect(node).toEqual(info)
  })
})

describe('projects, providers and folders', () => {
  it('builds method, path, query and body for every project call', async () => {
    const project = { id: 'prj-1', name: 'Tsukuru', path: 'C:\\w\\tsukuru', created_at: '2026-11-09T00:00:00Z' }
    const calls = stubFetch(
      json(200, { providers: [{ name: 'claude', status: 'available' }] }),
      json(200, { as_of_seq: 3, projects: [] }),
      json(201, project),
      json(200, project),
      new Response(null, { status: 204 }),
      json(200, { suggestions: [] }),
      json(200, { path: null, parent: null, entries: [], truncated: false }),
      json(200, { path: 'C:\\w', parent: 'C:\\', entries: [], truncated: false }),
      json(200, { git: false }),
      json(202, { session_id: 'ses_9' }),
    )
    expect((await api.providers()).providers[0]?.name).toBe('claude')
    expect((await api.projects()).as_of_seq).toBe(3)
    expect(await api.createProject('C:\\w\\tsukuru', 'Tsukuru')).toEqual(project)
    expect(await api.renameProject('prj-1', 'New')).toEqual(project)
    await api.deleteProject('prj-1')
    await api.suggestions()
    await api.dirs()
    await api.dirs('C:\\w & co')
    expect(await api.repo('prj/1')).toEqual({ git: false })
    expect(await api.createSession('prj-1', 'claude', 'fix the build')).toEqual({ session_id: 'ses_9' })

    expect(calls.map((c) => [c.method, c.url])).toEqual([
      ['GET', '/api/v1/providers'],
      ['GET', '/api/v1/projects'],
      ['POST', '/api/v1/projects'],
      ['PATCH', '/api/v1/projects/prj-1'],
      ['DELETE', '/api/v1/projects/prj-1'],
      ['GET', '/api/v1/projects/suggestions'],
      ['GET', '/api/v1/fs/dirs'],
      ['GET', '/api/v1/fs/dirs?path=C%3A%5Cw%20%26%20co'],
      ['GET', '/api/v1/projects/prj%2F1/repo'],
      ['POST', '/api/v1/projects/prj-1/sessions'],
    ])
    expect(JSON.parse(calls[2]?.body ?? '')).toEqual({ path: 'C:\\w\\tsukuru', name: 'Tsukuru' })
    expect(JSON.parse(calls[3]?.body ?? '')).toEqual({ name: 'New' })
    expect(JSON.parse(calls[9]?.body ?? '')).toEqual({ provider: 'claude', prompt: 'fix the build' })
    // only starting a session is a command; reads and project edits carry no key
    expect(calls.map((c) => c.headers.has('Idempotency-Key'))).toEqual([
      false, false, false, false, false, false, false, false, false, true,
    ])
    for (const c of calls) expect(c.headers.get('Authorization')).toBe(`Bearer ${T}`)
  })

  it('a project without a chosen name sends only the path', async () => {
    const calls = stubFetch(json(201, { id: 'prj-1', name: 'X', path: '/x', created_at: '' }))
    await api.createProject('/x')
    expect(JSON.parse(calls[0]?.body ?? '')).toEqual({ path: '/x' })
  })

  it('every start is a new action with its own Idempotency-Key', async () => {
    const calls = stubFetch(json(202, { session_id: 'a' }), json(202, { session_id: 'b' }))
    await api.createSession('prj-1', 'claude', 'one')
    await api.createSession('prj-1', 'claude', 'one')
    const [a, b] = calls.map((c) => c.headers.get('Idempotency-Key'))
    expect(a).toBeTruthy()
    expect(a).not.toBe(b)
  })

  it('a refused start surfaces the error code', async () => {
    stubFetch(envelope(409, 'provider_unavailable', 'the provider is not available'))
    const e = await caught(api.createSession('prj-1', 'opencode', 'x'))
    expect([e.status, e.code]).toEqual([409, 'provider_unavailable'])
  })
})