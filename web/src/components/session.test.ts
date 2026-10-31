import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '../test/fetch'
import { getId, getToken, setCredential, setToken } from '../token/token'
import { connect, LINK_USED, NOT_REVOKED, pair, pairUnlessHeld, REJECTED, signOut } from './session'

const CRED = { id: 'd1', name: 'Browser', credential: 'K-SECRET' }
const err = (status: number, code = 'x') => json(status, { error: { code, message: 'nope' } })
const empty = () => localStorage.length + sessionStorage.length === 0

afterEach(() => vi.unstubAllGlobals())

describe('pair', () => {
  it('stores the credential on 201 and resolves null', async () => {
    const calls = stubFetch(json(201, CRED))
    expect(await pair('C')).toBeNull()
    expect(calls[0]?.url).toBe('/api/v1/auth/exchange')
    expect([getToken(), getId()]).toEqual(['K-SECRET', 'd1'])
  })

  it('401 shows LINK_USED and stores nothing', async () => {
    stubFetch(err(401, 'invalid_code'))
    expect(await pair('C')).toBe(LINK_USED)
    expect(empty()).toBe(true)
  })

  it('a network error or 5xx is an error notice and stores nothing', async () => {
    stubFetch(new TypeError('boom'), err(500))
    expect(await pair('C')).toBe('Cannot reach the Node.')
    expect(await pair('C')).toBe('nope')
    expect(empty()).toBe(true)
  })

  it('a failed pair keeps an existing session', async () => {
    setCredential({ credential: 'OLD', id: 'o1' })
    stubFetch(err(401, 'invalid_code'))
    expect(await pair('C')).toBe(LINK_USED)
    expect([getToken(), getId()]).toEqual(['OLD', 'o1'])
  })

  it('a new code replaces the stored credential with no revoke request', async () => {
    setCredential({ credential: 'OLD', id: 'o1' })
    const calls = stubFetch(json(201, CRED))
    await pair('C2')
    expect(getToken()).toBe('K-SECRET')
    expect(calls.map((c) => c.method)).toEqual(['POST'])
    expect(calls[0]?.headers.get('Authorization')).toBeNull()
  })

  // A 201 that is missing a field is not a session: storing the gap would sign the browser out with
  // no error at all, which is the worst possible answer to "your Node said yes".
  it.each([
    ['no credential', { id: 'd1' }],
    ['no id', { credential: 'K-SECRET' }],
  ])('a 201 with %s is an error and the stored session survives', async (_what, body) => {
    setCredential({ credential: 'OLD', id: 'o1' })
    stubFetch(json(201, body))
    expect(await pair('C')).toBe('Something went wrong.')
    expect([getToken(), getId()]).toEqual(['OLD', 'o1'])
  })
})

describe('connect', () => {
  const body = (c?: { body: string | null }) => JSON.parse(c?.body ?? 'null') as unknown

  it('trims a bare code and exchanges it', async () => {
    const calls = stubFetch(json(201, CRED))
    expect(await connect('  C  ')).toBeNull()
    expect(body(calls[0])).toEqual({ code: 'C' })
    expect(getToken()).toBe('K-SECRET')
  })

  it('extracts the code from a full pair link', async () => {
    const calls = stubFetch(json(201, CRED))
    await connect('http://127.0.0.1:8080/#code=C&x=1')
    expect(body(calls[0])).toEqual({ code: 'C' })
  })

  it('a link that 401s shows LINK_USED and never tries it as a token', async () => {
    const calls = stubFetch(err(401, 'invalid_code'))
    expect(await connect('http://h/#code=C')).toBe(LINK_USED)
    expect(calls).toHaveLength(1)
    expect(empty()).toBe(true)
  })

  it('a bare value that 401s is verified as a token and kept in the token slot only', async () => {
    const calls = stubFetch(err(401, 'invalid_code'), json(200, { as_of_seq: 1, sessions: [] }))
    expect(await connect('TOK')).toBeNull()
    expect(calls[1]?.url).toBe('/api/v1/sessions')
    expect(calls[1]?.headers.get('Authorization')).toBe('Bearer TOK')
    expect(sessionStorage.getItem('tsukuru.token')).toBe('TOK')
    expect(localStorage.length).toBe(0)
  })

  it('a wrong value is REJECTED, stored nowhere, and not echoed', async () => {
    stubFetch(err(401), err(401))
    const msg = await connect('WRONG-SECRET')
    expect(msg).toBe(REJECTED)
    expect(msg).not.toContain('WRONG-SECRET')
    expect(empty()).toBe(true)
  })

  it('an exchange outage or 5xx or 400 is an error with no verify call', async () => {
    const calls = stubFetch(new TypeError('boom'), err(500), err(400))
    expect(await connect('V')).toBe('Cannot reach the Node.')
    expect(await connect('V')).toBe('nope')
    expect(await connect('V')).toBe('nope')
    expect(calls).toHaveLength(3)
    expect(calls.every((c) => c.url === '/api/v1/auth/exchange')).toBe(true)
    expect(empty()).toBe(true)
  })
})

// D8: a window that already holds a login must not add a device every time a pair link is opened.
describe('pairUnlessHeld', () => {
  const ok = () => json(200, { as_of_seq: 0, sessions: [] })
  const urls = (calls: Array<{ url: string }>) => calls.map((c) => c.url)

  it('a working credential drops the code: one probe, no exchange, credential untouched', async () => {
    setCredential({ credential: 'OLD', id: 'o1' })
    const calls = stubFetch(ok())
    expect(await pairUnlessHeld('C')).toBeNull()
    expect(urls(calls)).toEqual(['/api/v1/sessions'])
    expect(calls[0]?.method).toBe('GET')
    expect(calls[0]?.headers.get('Authorization')).toBe('Bearer OLD')
    expect([getToken(), getId()]).toEqual(['OLD', 'o1'])
  })

  it('a credential the Node rejects (401) falls back to exchanging the code', async () => {
    setCredential({ credential: 'OLD', id: 'o1' })
    const calls = stubFetch(err(401, 'unauthenticated'), json(201, CRED))
    expect(await pairUnlessHeld('C')).toBeNull()
    expect(urls(calls)).toEqual(['/api/v1/sessions', '/api/v1/auth/exchange'])
    expect(JSON.parse(calls[1]?.body ?? '')).toEqual({ code: 'C' })
    expect([getToken(), getId()]).toEqual(['K-SECRET', 'd1'])
  })

  it('no held credential exchanges the code with no probe', async () => {
    const calls = stubFetch(json(201, CRED))
    expect(await pairUnlessHeld('C')).toBeNull()
    expect(urls(calls)).toEqual(['/api/v1/auth/exchange'])
    expect(getToken()).toBe('K-SECRET')
  })

  it.each([
    ['a network failure', () => new TypeError('boom')],
    ['a 500', () => err(500)],
    ['a 403', () => err(403)],
  ])('%s on the probe keeps the code and exchanges it (never left unpaired)', async (_what, fail) => {
    setCredential({ credential: 'OLD', id: 'o1' })
    const calls = stubFetch(fail(), json(201, CRED))
    expect(await pairUnlessHeld('C')).toBeNull()
    expect(urls(calls)).toEqual(['/api/v1/sessions', '/api/v1/auth/exchange'])
    expect(getToken()).toBe('K-SECRET')
  })

  it('a probe outage followed by a failed exchange keeps the held credential and says why', async () => {
    setCredential({ credential: 'OLD', id: 'o1' })
    stubFetch(new TypeError('boom'), err(401, 'invalid_code'))
    expect(await pairUnlessHeld('C')).toBe(LINK_USED)
    expect([getToken(), getId()]).toEqual(['OLD', 'o1'])
  })

  it('never logs, and no notice carries the code or a credential', async () => {
    const spies = (['log', 'info', 'warn', 'error', 'debug'] as const).map((m) =>
      vi.spyOn(console, m).mockImplementation(() => {}),
    )
    setCredential({ credential: 'OLD-SECRET', id: 'o1' })
    stubFetch(new TypeError('boom'), new TypeError('boom'))
    const msg = await pairUnlessHeld('CODE-SECRET')
    expect(msg).toBe('Cannot reach the Node.')
    expect(msg).not.toMatch(/CODE-SECRET|OLD-SECRET/)
    expect(spies.every((s) => s.mock.calls.length === 0)).toBe(true)
    vi.restoreAllMocks()
  })
})

describe('signOut', () => {
  const run = async () => {
    const seen: Array<[string, string | null]> = []
    await signOut((m) => seen.push([m, getToken()]))
    return seen
  }

  it('revokes the device, sets the message before the clear, then empties the store', async () => {
    setCredential({ credential: 'K', id: 'd1' })
    const calls = stubFetch(new Response(null, { status: 204 }))
    const seen = await run()
    expect([calls[0]?.method, calls[0]?.url, calls[0]?.headers.get('Authorization')]).toEqual([
      'DELETE',
      '/api/v1/auth/devices/d1',
      'Bearer K',
    ])
    expect(seen).toEqual([['', 'K']])
    expect(empty()).toBe(true)
  })

  it.each([[500], [0]])('a failed revoke (%i) clears locally and says NOT_REVOKED', async (status) => {
    setCredential({ credential: 'K', id: 'd1' })
    stubFetch(status ? err(status) : new TypeError('boom'))
    expect(await run()).toEqual([[NOT_REVOKED, 'K']])
    expect(empty()).toBe(true)
  })

  it.each([[401], [404]])('%i means already revoked: cleared with no notice', async (status) => {
    setCredential({ credential: 'K', id: 'd1' })
    stubFetch(err(status))
    expect(await run()).toEqual([['', 'K']])
    expect(empty()).toBe(true)
  })

  it('a token session only clears locally', async () => {
    setToken('TOK')
    const calls = stubFetch()
    await run()
    expect(calls).toHaveLength(0)
    expect(empty()).toBe(true)
  })
})
