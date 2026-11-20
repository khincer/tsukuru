import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { StrictMode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import { json, SIDE_PROJECT, stubSide, stubUsage } from '../test/fetch'
import {
  approvalsFor,
  boot,
  fold,
  gate,
  one,
  openGate,
  snap,
  statusEvent,
  stubQueuedFetch,
  TOKEN,
  type Gate,
} from '../test/harness'
import { lastSocket, stubWebSocket, type MockWebSocket } from '../test/mockws'
import { clearToken, getId, getToken, isSessionOnly, setCredential, setToken } from '../token/token'
import { parseRoute } from '../route'
import { App } from './App'
import { LINK_USED, NOT_REVOKED, pair, REJECTED, RESTARTED, SESSION_ONLY } from './session'
import { errorText, pillText } from './ui'

const KEY = 'tsukuru.token'
const CRED_KEY = 'tsukuru.credential'

// The prompt label is a contract with whoever is holding the printed link: the exact words tell them
// all three of a link, a code and a break-glass token are welcome here.
const PROMPT = 'Paste the pairing link, the pairing code, or a TSUKURU_TOKEN'

// What a 201 exchange hands back, and the session it leaves stored.
const CRED = { id: 'd1', name: 'Browser', credential: 'K-SECRET' }
const exchanged = () => json(201, CRED)
const withCredential = () => setCredential({ credential: CRED.credential, id: CRED.id })

// The pairing code, as an operator would paste it. Distinct enough that finding it anywhere but the one
// exchange body cannot be a coincidence.
const CODE = 'c0d3-s3cret'

// A 204 carries no body, so json() cannot build one: the Response constructor rejects a body there.
const noContent = () => new Response(null, { status: 204 })

// The same gate, opened with a real 204 rather than a body: it takes no arguments, unlike Gate.
function gate204(): { promise: Promise<Response>; open: () => void } {
  let open!: (r: Response) => void
  const promise = new Promise<Response>((r) => {
    open = r
  })
  return { promise, open: () => open(noContent()) }
}

const sessionsRes = (asOf: number, n = 1) =>
  json(200, {
    as_of_seq: asOf,
    sessions: Array.from({ length: n }, (_, i) => ({
      id: `s${i + 1}`,
      project_id: 'p1',
      directory: '.',
      title: `s${i + 1}`,
      updated: 0,
      status: 'idle',
    })),
  })

const approvalsRes = (asOf: number, n = 0) =>
  json(200, {
    as_of_seq: asOf,
    approvals: Array.from({ length: n }, (_, i) => ({
      permission_id: `per_${i}`,
      session_id: 's1',
      asked_seq: 1,
    })),
  })

const envelope = (status: number, message: string) => json(status, { error: { code: 'x', message } })

const htmlBody = (status: number) =>
  new Response(`<html><body>${status} served by a proxy</body></html>`, {
    status,
    headers: { 'Content-Type': 'text/html' },
  })

// node.error is in neither needsApprovals nor the unknown-session path, so folding it moves lastSeq
// and nothing else. Without an envelope session_id it triggers no request at all.
const inert = (seq: number, sessionId?: string) =>
  JSON.stringify({
    seq,
    ts: '2026-01-01T00:00:00Z',
    type: 'node.error',
    ...(sessionId ? { session_id: sessionId } : {}),
    payload: { op: 'abort', session_id: 's1', message: 'boom' },
  })

const asked = (seq: number) =>
  JSON.stringify({
    seq,
    ts: '2026-01-01T00:00:00Z',
    type: 'provider.permission.asked',
    payload: { permission_id: `per_${seq}`, session_id: 's1' },
  })

const range = (from: number, to: number, make: (n: number) => string) =>
  Array.from({ length: to - from + 1 }, (_, i) => make(from + i))

// Three closes that never opened, with the reconnect timer advanced: the streak reaches the REST
// probe. Needs fake timers, since backoff is otherwise wall-clock.
async function failThreeTimes(sockets: MockWebSocket[]): Promise<void> {
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      lastSocket(sockets).remoteClose()
      vi.advanceTimersByTime(30000)
    })
  }
}

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  sessionStorage.clear()
  history.replaceState(null, '', '/')
})

// --- pairing on load ---------------------------------------------------------------------

it('pairs once under StrictMode and shows Pairing until the exchange settles', async () => {
  const exchange = gate()
  const calls = stubQueuedFetch(exchange, sessionsRes(0), approvalsRes(0))
  const sockets = stubWebSocket()
  render(
    <StrictMode>
      <App pairing={pair('C')} />
    </StrictMode>,
  )

  // effects ran twice and still one request: the promise was made outside React, and Pairing is up
  expect(screen.getByText(/^Pairing/)).toBeInTheDocument()
  expect(calls).toHaveLength(1)
  expect(calls[0]?.url).toBe('/api/v1/auth/exchange')

  await openGate(() => exchange.open(CRED, 201))

  await screen.findByRole('status')
  expect(screen.queryByText(/^Pairing/)).toBeNull()
  expect([getToken(), getId()]).toEqual(['K-SECRET', 'd1'])
  expect(sockets[0]?.protocols).toEqual(['tsukuru.v1', 'bearer.K-SECRET'])
})

it('a used pairing code shows LINK_USED and stores nothing', async () => {
  const calls = stubQueuedFetch(envelope(401, 'unauthorized'))
  render(<App pairing={pair('C')} />)

  await screen.findByText(LINK_USED)
  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
  expect(localStorage.length + sessionStorage.length).toBe(0)
  expect(calls).toHaveLength(1)
})

it('a failed pairing link keeps the session already stored (AM4)', async () => {
  // the exchange is already in flight before the first render, so it takes the first response
  stubQueuedFetch(envelope(401, 'unauthorized'), sessionsRes(0), approvalsRes(0))
  stubWebSocket()
  withCredential()
  render(<App pairing={pair('C')} />)

  // a stale link must never sign a working browser out, so the shell loads and the notice is dropped
  await screen.findByRole('status')
  expect(screen.queryByText(LINK_USED)).toBeNull()
  expect(screen.queryByLabelText(PROMPT)).toBeNull()
  expect(getToken()).toBe('K-SECRET')
})

it('a stored credential loads the app and makes no exchange call', async () => {
  const calls = stubQueuedFetch(sessionsRes(3), approvalsRes(3))
  const sockets = stubWebSocket()
  withCredential()
  render(<App />)

  await screen.findByText(/sessions 1/)
  expect(calls.map((c) => c.url)).not.toContain('/api/v1/auth/exchange')
  expect(calls[0]?.headers.get('Authorization')).toBe('Bearer K-SECRET')
  expect(sockets[0]?.protocols).toEqual(['tsukuru.v1', 'bearer.K-SECRET'])
})

// --- signing out -------------------------------------------------------------------------

it('offers Sign out in the bar, beside the pill', async () => {
  stubQueuedFetch(sessionsRes(0), approvalsRes(0))
  stubWebSocket()
  withCredential()
  render(<App />)

  // one control group at the end of the bar: the transport state and the way out of it together
  const bar = document.querySelector('.bar') as HTMLElement
  const button = within(bar).getByRole('button', { name: /sign out/i })
  expect(within(bar).getByRole('status')).toBeInTheDocument()
  expect(button.parentElement).toBe(within(bar).getByRole('status').parentElement)
})

it('the bar ends with icon-only Settings and Sign out, each named by aria-label and a hover title', async () => {
  stubQueuedFetch(sessionsRes(0), approvalsRes(0))
  stubWebSocket()
  withCredential()
  history.replaceState(null, '', '/#/settings')
  render(<App />)
  const end = document.querySelector('.bar-end') as HTMLElement
  const settings = within(end).getByRole('link', { name: 'Settings' })
  const out = within(end).getByRole('button', { name: 'Sign out' })
  expect(settings).toHaveAttribute('href', '#/settings')
  expect(settings).toHaveAttribute('aria-current', 'page')
  for (const el of [settings, out]) {
    expect(el.textContent).toBe('')
    expect(el).toHaveAttribute('title', el.getAttribute('aria-label'))
    expect(el.querySelector('svg')).toHaveAttribute('aria-hidden', 'true')
  }
  expect([...end.children].slice(-2)).toEqual([settings, out])
  expect(within(screen.getByRole('navigation', { name: 'Primary' })).queryByRole('link', { name: 'Settings' })).toBeNull()
})

it('Sign out revokes the device, then clears every store and returns to the prompt', async () => {
  const calls = stubQueuedFetch(sessionsRes(0), approvalsRes(0), noContent())
  const sockets = stubWebSocket()
  withCredential()
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: /sign out/i }))

  await screen.findByLabelText(PROMPT)
  const revoke = calls[calls.length - 1] as { url: string; method: string; headers: Headers }
  expect(revoke.method).toBe('DELETE')
  expect(revoke.url).toBe('/api/v1/auth/devices/d1')
  // the credential is still held while the revoke is sent: it is the credential doing the revoking
  expect(revoke.headers.get('Authorization')).toBe('Bearer K-SECRET')
  // memory, localStorage and sessionStorage are all empty, and nothing pretends otherwise
  expect([getToken(), getId(), isSessionOnly()]).toEqual([null, null, false])
  expect(localStorage.length + sessionStorage.length).toBe(0)
  expect(lastSocket(sockets).closeCodes).toEqual([1000])
})

it('a revoke that fails still signs out here, and says the Node could not revoke', async () => {
  stubQueuedFetch(sessionsRes(0), approvalsRes(0), envelope(500, 'boom'))
  withCredential()
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: /sign out/i }))

  await screen.findByText(NOT_REVOKED)
  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
  expect(getToken()).toBeNull()
  expect(localStorage.length + sessionStorage.length).toBe(0)
})

it('Sign out on a pasted token sends nothing at all', async () => {
  const calls = stubQueuedFetch(sessionsRes(0), approvalsRes(0))
  setToken(TOKEN)
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: /sign out/i }))

  await screen.findByLabelText(PROMPT)
  // a token has no device on the Node to revoke: only the two boot calls were ever made
  expect(calls).toHaveLength(2)
  expect(calls.map((c) => c.method)).not.toContain('DELETE')
  expect(sessionStorage.getItem(KEY)).toBeNull()
})

it('Sign out is disabled until the revoke lands, so it cannot be sent twice', async () => {
  const revoke = gate204()
  stubQueuedFetch(sessionsRes(0), approvalsRes(0), revoke)
  stubWebSocket()
  withCredential()
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: /sign out/i }))

  await waitFor(() => expect(screen.getByRole('button', { name: /sign out/i })).toBeDisabled())
  await openGate(() => revoke.open())
  await screen.findByLabelText(PROMPT)
})

it('Sign out guards itself: two clicks before the button disables send one revoke', async () => {
  const revoke = gate204()
  const calls = stubQueuedFetch(sessionsRes(0), approvalsRes(0), revoke, noContent())
  stubWebSocket()
  withCredential()
  render(<App />)
  const button = await screen.findByRole('button', { name: /sign out/i })

  // one act, no render between the clicks: only the shell's own guard can stop the second
  act(() => {
    button.click()
    button.click()
  })
  await openGate(() => revoke.open())
  await screen.findByLabelText(PROMPT)
  expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1)
})

it('a 401 that lands while the revoke is in flight is the sign-out, not a restart', async () => {
  // Revoking closes this device's socket (1008) and its probe 401s, and client.ts clears the store on
  // any 401 — possibly before the DELETE answers. The operator asked for this, so RESTARTED is wrong.
  const revoke = gate204()
  stubQueuedFetch(sessionsRes(0), approvalsRes(0), revoke)
  stubWebSocket()
  withCredential()
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: /sign out/i }))
  act(() => clearToken())
  await openGate(() => revoke.open())
  await screen.findByLabelText(PROMPT)
  expect(screen.queryByText(RESTARTED)).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
})

it('a clean Sign out explains nothing: no revoked-session notice, no alert', async () => {
  stubQueuedFetch(sessionsRes(0), approvalsRes(0), noContent())
  stubWebSocket()
  withCredential()
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: /sign out/i }))

  // Nobody revoked anything: the operator asked for this, so there is nothing to explain. RESTARTED
  // is the sentence for a session that DIED, and it must not stand in for the button they pressed.
  await screen.findByLabelText(PROMPT)
  expect(screen.queryByText(RESTARTED)).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
})

// --- storage the browser refuses ---------------------------------------------------------

it('a blocked localStorage runs the session from memory and says it will not survive a reload', async () => {
  const calls = stubQueuedFetch(exchanged(), sessionsRes(0), approvalsRes(0))
  const sockets = stubWebSocket()
  const blocked = (): never => {
    throw new Error('storage blocked')
  }
  vi.spyOn(Storage.prototype, 'getItem').mockImplementation(blocked)
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(blocked)
  vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(blocked)
  const u = userEvent.setup()
  render(<App />)

  await u.type(await screen.findByLabelText(PROMPT), 'C')
  await u.click(screen.getByRole('button', { name: /connect/i }))

  // The exchange's 201 could not be stored, so the memory copy is the only one there is: the shell
  // still loads, and the requests carry the credential from it. Nothing threw out of any of it.
  await screen.findByText(SESSION_ONLY)
  expect(screen.getByText(SESSION_ONLY)).toHaveAttribute('role', 'status')
  expect(isSessionOnly()).toBe(true)
  expect(getToken()).toBe('K-SECRET')
  expect(calls[1]?.headers.get('Authorization')).toBe('Bearer K-SECRET')
  expect(screen.getByText(/sessions 1/)).toBeInTheDocument()
  expect(sockets[0]?.protocols).toEqual(['tsukuru.v1', 'bearer.K-SECRET'])
})

// --- the prompt --------------------------------------------------------------------------

it('renders only the paste form with nothing stored, and calls nothing', () => {
  const calls = stubQueuedFetch()
  const sockets = stubWebSocket()
  render(<App />)

  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
  expect(screen.queryByRole('status')).toBeNull()
  expect(screen.queryByRole('main')).toBeNull()
  expect(calls).toHaveLength(0)
  expect(sockets).toHaveLength(0)
})

it('a pasted pair link is exchanged as its code and lands in the credential slot', async () => {
  const calls = stubQueuedFetch(exchanged(), sessionsRes(0), approvalsRes(0))
  const sockets = stubWebSocket()
  const u = userEvent.setup()
  render(<App />)

  await u.type(screen.getByLabelText(PROMPT), 'http://127.0.0.1:8080/#code=C&x=1')
  await u.click(screen.getByRole('button', { name: /connect/i }))

  await screen.findByRole('status')
  expect(JSON.parse(calls[0]?.body ?? '')).toEqual({ code: 'C' })
  expect(calls[0]?.headers.get('Authorization')).toBeNull()
  // the credential slot only: the code itself is stored nowhere, and only {credential, id} is kept
  expect(JSON.parse(localStorage.getItem(CRED_KEY) ?? '')).toEqual({
    credential: 'K-SECRET',
    id: 'd1',
  })
  expect(sessionStorage.getItem(KEY)).toBeNull()
  expect(sockets[0]?.protocols).toEqual(['tsukuru.v1', 'bearer.K-SECRET'])
})

it('a pasted bare code is trimmed, exchanged once and loads the app', async () => {
  const calls = stubQueuedFetch(exchanged(), sessionsRes(0), approvalsRes(0))
  const u = userEvent.setup()
  render(<App />)

  await u.type(screen.getByLabelText(PROMPT), '  C  ')
  await u.click(screen.getByRole('button', { name: /connect/i }))

  await screen.findByRole('status')
  expect(JSON.parse(calls[0]?.body ?? '')).toEqual({ code: 'C' })
  expect(getId()).toBe('d1')
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/auth/exchange',
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
  ])
})

it('a pasted TSUKURU_TOKEN is verified after the exchange 401 and stays per-tab', async () => {
  const calls = stubQueuedFetch(
    envelope(401, 'unauthorized'),
    sessionsRes(0), // the token verify, the one call a rejected code buys
    sessionsRes(0), // the boot load that follows the store
    approvalsRes(0),
  )
  const u = userEvent.setup()
  render(<App />)

  await u.type(screen.getByLabelText(PROMPT), TOKEN)
  await u.click(screen.getByRole('button', { name: /connect/i }))

  await screen.findByRole('status')
  expect(sessionStorage.getItem(KEY)).toBe(TOKEN)
  expect(localStorage.length).toBe(0) // a pasted token is never localStorage
  expect(calls[0]?.headers.get('Authorization')).toBeNull()
  expect(calls[1]?.headers.get('Authorization')).toBe(`Bearer ${TOKEN}`)
})

it('a wrong value is REJECTED, echoed nowhere and keeps the form', async () => {
  const calls = stubQueuedFetch(envelope(401, 'unauthorized'), envelope(401, 'unauthorized'))
  const sockets = stubWebSocket()
  const u = userEvent.setup()
  render(<App />)

  await u.type(screen.getByLabelText(PROMPT), 'wrong-value')
  await u.click(screen.getByRole('button', { name: /connect/i }))

  await screen.findByText(REJECTED)
  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
  expect(document.body.textContent).not.toContain('wrong-value')
  expect(localStorage.length + sessionStorage.length).toBe(0)
  expect(sockets).toHaveLength(0)
  expect(calls).toHaveLength(2)
})

it('an exchange outage says the Node is unreachable and never verifies a token', async () => {
  const calls = stubQueuedFetch(new TypeError('Failed to fetch'))
  stubWebSocket()
  const u = userEvent.setup()
  render(<App />)

  await u.type(screen.getByLabelText(PROMPT), TOKEN)
  await u.click(screen.getByRole('button', { name: /connect/i }))

  await screen.findByText(/cannot reach the Node/i)
  expect(calls).toHaveLength(1)
  expect(calls[0]?.url).toBe('/api/v1/auth/exchange')
  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
})

it('shows an inline error and calls nothing for an empty submit', async () => {
  const calls = stubQueuedFetch()
  const u = userEvent.setup()
  render(<App />)

  await u.type(screen.getByLabelText(PROMPT), '   ')
  await u.click(screen.getByRole('button', { name: /connect/i }))

  await screen.findByText(/nothing to paste/i)
  expect(calls).toHaveLength(0)
})

it('clears the credential on a 401, closes the stream and explains the restart', async () => {
  stubQueuedFetch(envelope(401, 'unauthorized'), envelope(401, 'unauthorized'))
  const sockets = stubWebSocket()
  withCredential()
  render(<App />)

  await screen.findByLabelText(PROMPT)
  expect(localStorage.length + sessionStorage.length).toBe(0)
  expect(lastSocket(sockets).closeCodes).toEqual([1000])
  expect(screen.getByText(RESTARTED)).toBeInTheDocument()
})

it('resets the state and re-hydrates from seq 0 after a successful paste', async () => {
  const calls = stubQueuedFetch(
    sessionsRes(0), // boot on the stale credential
    approvalsRes(0),
    envelope(401, 'unauthorized'), // the refetch that rejects it
    exchanged(), // the pasted code
    sessionsRes(0), // re-hydrate after the store
    approvalsRes(0),
  )
  const sockets = stubWebSocket()
  const u = userEvent.setup()
  setCredential({ credential: 'stale', id: 'd0' })
  render(<App />)

  await screen.findByRole('status')
  await fold(lastSocket(sockets), inert(7))
  expect(screen.getByText(/log 7/)).toBeInTheDocument()

  await fold(lastSocket(sockets), asked(8))
  await screen.findByLabelText(PROMPT)

  await u.type(screen.getByLabelText(PROMPT), 'C')
  await u.click(screen.getByRole('button', { name: /connect/i }))
  await screen.findByRole('status')

  expect(screen.getByText(/log 0/)).toBeInTheDocument()
  expect(screen.getByText(/events 0/)).toBeInTheDocument()
  expect(sockets).toHaveLength(2)
  expect(lastSocket(sockets).url).toContain('from_seq=0')
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
    '/api/v1/approvals?state=pending',
    '/api/v1/auth/exchange',
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
  ])
})

it('shows a 403 access-denied message and keeps the credential', async () => {
  stubQueuedFetch(envelope(403, 'origin not allowed'), envelope(403, 'origin not allowed'))
  withCredential()
  render(<App />)

  await screen.findByText(/access denied/i)
  expect(getToken()).toBe('K-SECRET')
  expect(localStorage.getItem(CRED_KEY)).not.toBeNull()
})

it('shows a generic 502 message for an HTML error body and injects nothing', async () => {
  stubQueuedFetch(htmlBody(502), htmlBody(502))
  setToken(TOKEN)
  render(<App />)

  await screen.findByText(/502/)
  // the HTML body reached no node: no element was built from it and none of its text is on the page
  expect(document.querySelectorAll('img, script, style, iframe, object')).toHaveLength(0)
  expect(document.body.textContent).not.toContain('served by a proxy')
})

it('shows "cannot reach the Node" on a network failure', async () => {
  stubQueuedFetch(new TypeError('Failed to fetch'), new TypeError('Failed to fetch'))
  setToken(TOKEN)
  render(<App />)

  await screen.findByText(/cannot reach the Node/i)
})

it('offers a Retry on 502 and refetches when it is pressed', async () => {
  const calls = stubQueuedFetch(htmlBody(502), htmlBody(502), sessionsRes(7), approvalsRes(7))
  setToken(TOKEN)
  const u = userEvent.setup()
  render(<App />)

  const retry = await screen.findByRole('button', { name: /retry/i })
  expect(calls).toHaveLength(2)
  await u.click(retry)

  await screen.findByText(/sessions 1/)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(calls).toHaveLength(4)
})

it('maps every status to a message and never leaks the token', () => {
  // a stored token, so "never leaks" is a real claim and not a vacuous one on an empty sessionStorage
  setToken(TOKEN)
  expect(errorText(new ApiError(0, 'network', 'cannot reach the Node'))).toMatch(/cannot reach the Node/i)
  expect(errorText(new ApiError(401, 'unauthorized', 'unauthorized'))).toMatch(/rejected/i)
  expect(errorText(new ApiError(403, 'origin_forbidden', 'origin not allowed'))).toMatch(/access denied/i)
  expect(errorText(new ApiError(404, 'not_found', 'session not found'))).toMatch(/not found/i)
  expect(errorText(new ApiError(400, 'bad_request', 'from_seq must be positive'))).toBe(
    'from_seq must be positive',
  )
  expect(errorText(new ApiError(413, 'payload_too_large', 'body too large'))).toBe('body too large')
  expect(errorText(new ApiError(415, 'unsupported_media_type', 'expected application/json'))).toBe(
    'expected application/json',
  )
  expect(errorText(new ApiError(502, 'http_502', 'request failed with status 502'))).toMatch(/502/)
  expect(errorText(new Error('boom'))).not.toContain(TOKEN)
  expect(pillText('denied')).toMatch(/access denied/i)
})

it('shows the stream state in the header pill', async () => {
  stubQueuedFetch(sessionsRes(0), approvalsRes(0))
  const sockets = stubWebSocket()
  setToken(TOKEN)
  render(<App />)

  expect(await screen.findByRole('status')).toHaveTextContent('connecting')
  await act(async () => {
    lastSocket(sockets).open()
  })
  expect(screen.getByRole('status')).toHaveTextContent('live')
  await act(async () => {
    lastSocket(sockets).remoteClose()
  })
  expect(screen.getByRole('status')).toHaveTextContent('reconnecting')
})

it('shows access denied when the handshake probe is refused', async () => {
  vi.useFakeTimers()
  const calls = stubQueuedFetch(sessionsRes(0), approvalsRes(0), envelope(403, 'origin forbidden'))
  const sockets = stubWebSocket()
  setToken(TOKEN)
  render(<App />)
  await act(async () => {})

  await failThreeTimes(sockets)
  await act(async () => {})

  expect(screen.getByRole('status')).toHaveTextContent(/access denied/i)
  expect(calls[2]?.url).toBe('/api/v1/events?from_seq=0&limit=1')
})

it('never puts the token anywhere but the Authorization header and the subprotocol', async () => {
  const spies = (['log', 'info', 'warn', 'error', 'debug'] as const).map((level) =>
    vi.spyOn(console, level).mockImplementation(() => {}),
  )
  const calls = stubQueuedFetch(
    sessionsRes(0),
    approvalsRes(0),
    envelope(500, 'boom'),
    envelope(401, 'unauthorized'),
  )
  const sockets = stubWebSocket()
  setToken(TOKEN)
  render(<App />)

  await screen.findByRole('status')
  await fold(lastSocket(sockets), asked(1))
  await screen.findByText(/boom/)
  await fold(lastSocket(sockets), asked(2))
  await screen.findByLabelText(PROMPT)

  // non-vacuous: the run really did reach REST, the socket and both error paths
  expect(calls).toHaveLength(4)
  expect(sockets.length).toBeGreaterThan(0)
  expect(calls.some((c) => c.headers.get('Authorization') === `Bearer ${TOKEN}`)).toBe(true)

  for (const c of calls) expect(c.url).not.toContain(TOKEN)
  for (const ws of sockets) expect(ws.url).not.toContain(TOKEN)
  expect(sockets[0]?.protocols).toEqual(['tsukuru.v1', `bearer.${TOKEN}`])

  const logged = spies
    .flatMap((s) => s.mock.calls.map((args) => args.map((a) => String(a)).join(' ')))
    .join('\n')
  expect(logged).not.toContain(TOKEN)
  expect(location.href).not.toContain(TOKEN)
  expect(document.body.textContent).not.toContain(TOKEN)
  expect(JSON.stringify(history.state)).not.toContain(TOKEN)
})

// The same audit for the OTHER two secrets, and the run the token row cannot make: a code is exchanged
// and then spent, so the credential it produced has to survive a 500 and a revoke that fails.
it('never puts the pairing code or the credential anywhere but the exchange body and the auth headers', async () => {
  const spies = (['log', 'info', 'warn', 'error', 'debug'] as const).map((level) =>
    vi.spyOn(console, level).mockImplementation(() => {}),
  )
  const calls = stubQueuedFetch(
    exchanged(),
    sessionsRes(0),
    approvalsRes(0),
    envelope(500, 'boom'), // the refetch an asked event asks for
    envelope(500, 'revoke failed'), // the revoke that fails
  )
  const sockets = stubWebSocket()
  const u = userEvent.setup()
  render(<App />)

  await u.type(screen.getByLabelText(PROMPT), CODE)
  await u.click(screen.getByRole('button', { name: /connect/i }))
  await screen.findByRole('status')
  await fold(lastSocket(sockets), asked(1))
  await screen.findByText(/boom/)
  await u.click(screen.getByRole('button', { name: /sign out/i }))
  await screen.findByText(NOT_REVOKED)

  // non-vacuous: the run really did exchange, boot REST, hold a socket, hit a 500 and fail a revoke
  expect(calls).toHaveLength(5)
  expect(sockets.length).toBeGreaterThan(0)
  expect(calls.some((c) => c.headers.get('Authorization') === `Bearer ${CRED.credential}`)).toBe(true)

  // The code reached exactly one place: the body of the one request that spends it. The credential
  // reached exactly two: the Authorization header and the socket subprotocol.
  expect(calls.filter((c) => c.body?.includes(CODE) === true).map((c) => c.url)).toEqual([
    '/api/v1/auth/exchange',
  ])
  expect(sockets[0]?.protocols).toEqual(['tsukuru.v1', `bearer.${CRED.credential}`])

  const logged = spies
    .flatMap((s) => s.mock.calls.map((args) => args.map((a) => String(a)).join(' ')))
    .join('\n')
  const everywhere = [
    logged,
    location.href,
    document.body.textContent ?? '',
    JSON.stringify(history.state),
    ...calls.map((c) => c.url), // the bodies are left out: the exchange body IS the code, by design
    ...sockets.map((s) => s.url),
  ].join('\n')
  expect(everywhere).not.toContain(CODE)
  expect(everywhere).not.toContain(CRED.credential)
  // and the code never rides a header or the subprotocol either: it has no business being a credential
  expect(calls.some((c) => c.headers.get('Authorization')?.includes(CODE) === true)).toBe(false)
  expect(sockets.some((s) => String(s.protocols).includes(CODE))).toBe(false)
})

it('S8: a snapshot overtaken by the stream does not reset', async () => {
  const sessionsGate = gate()
  const approvalsGate = gate()
  const calls = stubQueuedFetch(sessionsGate, approvalsGate)
  const sockets = stubWebSocket()
  setToken(TOKEN)
  render(<App />)

  await fold(lastSocket(sockets), ...range(1, 5, inert))
  expect(screen.getByText(/log 5/)).toBeInTheDocument()

  // sessions lands; only now is the approvals request sent, capturing at = 5
  await openGate(() => sessionsGate.open({ as_of_seq: 5, sessions: [] }))
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
  ])

  await fold(lastSocket(sockets), ...range(6, 10, inert))
  expect(screen.getByText(/log 10/)).toBeInTheDocument()

  // as_of_seq 8 is behind the point the request was issued from (5) but ahead of nothing: 8 > 5,
  // so this is a stale snapshot, not a reset
  await openGate(() => approvalsGate.open({ as_of_seq: 8, approvals: [] }))

  expect(screen.getByText(/log 10/)).toBeInTheDocument()
  expect(screen.getByText(/events 10/)).toBeInTheDocument()
  expect(sockets).toHaveLength(1)
})

it('S8: a snapshot behind the log clears the state and re-hydrates from 0', async () => {
  const firstGate = gate()
  const staleGate = gate()
  const calls = stubQueuedFetch(firstGate, approvalsRes(0), staleGate, sessionsRes(0), approvalsRes(0))
  const sockets = stubWebSocket()
  setToken(TOKEN)
  render(<App />)

  // the unknown session_id on the first event queues a sessions refetch behind the mount request
  await fold(lastSocket(sockets), ...range(1, 50, (n) => inert(n, 's_new')))
  expect(screen.getByText(/log 50/)).toBeInTheDocument()

  await openGate(() => firstGate.open({ as_of_seq: 50, sessions: [] }))
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
    '/api/v1/sessions',
  ])

  await openGate(() => staleGate.open({ as_of_seq: 3, sessions: [] }))

  expect(screen.getByText(/log 0/)).toBeInTheDocument()
  expect(screen.getByText(/events 0/)).toBeInTheDocument()
  expect(sockets).toHaveLength(2)
  expect(lastSocket(sockets).url).toContain('from_seq=0')
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
    '/api/v1/sessions',
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
  ])
})

it('S8: the handshake probe carries the from_seq captured when it was issued', async () => {
  vi.useFakeTimers()
  const probeGate = gate()
  const calls = stubQueuedFetch(sessionsRes(0), approvalsRes(0), probeGate)
  const sockets = stubWebSocket()
  setToken(TOKEN)
  render(<App />)

  await fold(lastSocket(sockets), ...range(1, 5, inert))
  await failThreeTimes(sockets)
  expect(calls[2]?.url).toBe('/api/v1/events?from_seq=5&limit=1')

  // the log advances while the probe is in flight: the captured from_seq is not re-read on arrival
  await fold(lastSocket(sockets), ...range(6, 10, inert))
  await openGate(() => probeGate.open({ as_of_seq: 5, events: [] }))
  expect(screen.getByText(/log 10/)).toBeInTheDocument()
  expect(screen.getByText(/events 10/)).toBeInTheDocument()

  // as_of_seq 5 equals the issue point, not below it, so this is a resume: the reconnect that follows
  // continues from 10. A re-read of lastSeq on arrival, or any reset, would reopen at 0 and zero the log.
  await act(async () => {
    vi.advanceTimersByTime(30000)
  })
  expect(screen.getByText(/log 10/)).toBeInTheDocument()
  expect(screen.getByText(/events 10/)).toBeInTheDocument()

  // Only the FIRST socket may sit at 0: that is the boot connect, before any event was folded. Every
  // socket after it is a reconnect and must resume from the log.
  expect(sockets[0]?.url).toContain('from_seq=0')
  for (const ws of sockets.slice(1)) expect(ws.url).not.toContain('from_seq=0')
  expect(lastSocket(sockets).url).toContain('from_seq=10')
})

// --- routing and the project screens -------------------------------------------------

const projectLinks = () => document.querySelectorAll('a[href^="#/projects/"]')
const onProject = () => history.replaceState(null, '', '/#/projects/p1')

it('the home is the projects the Node registered, each a lane linking to its project', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  const u = userEvent.setup()
  render(<App />)

  const lanes = await screen.findByRole('region', { name: 'Across your projects, last 2 hours' })
  const lane = within(lanes).getByRole('link', { name: /^p1/ })
  expect(lane).toHaveAttribute('href', '#/projects/p1')
  expect(screen.getByRole('heading', { level: 2, name: 'Projects' })).toBeInTheDocument()
  // the home names projects; it does not list a quiet project's sessions
  expect(screen.queryByText('i18n work')).toBeNull()

  await u.click(lane)

  expect(await screen.findByText('i18n work')).toBeInTheDocument()
})

it('a project holds the sessions the Node put in it, never the ones a provider stamped with its id', async () => {
  boot(
    snap(0, [one(), one({ id: 's2', project: null, project_id: 'p1', title: 'stamped only' })]),
    approvalsRes(0),
  )
  onProject()
  render(<App />)

  expect(await screen.findByText('i18n work')).toBeInTheDocument()
  expect(screen.queryByText('stamped only')).toBeNull()
})

it.each(['#/sessions/nope', '#/projects/nope', '#/zzz'])('%s is not found and links back', async (hash) => {
  boot(snap(0, [one()]), approvalsRes(0))
  history.replaceState(null, '', `/${hash}`)
  render(<App />)

  expect(await within(screen.getByRole('main')).findByRole('link', { name: /projects/i })).toHaveAttribute('href', '#/')
  expect(screen.queryByText('i18n work')).toBeNull()
})

it('#/projects/{id} opens that project even when there is only one', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  onProject()
  render(<App />)

  expect(await screen.findByText('i18n work')).toBeInTheDocument()
  expect(projectLinks()).toHaveLength(0)
})

it('shows Loading until the sessions snapshot lands, never an empty state', async () => {
  const sessionsGate = gate()
  boot(sessionsGate, approvalsRes(0))
  render(<App />)

  expect(screen.getByText('Loading')).toBeInTheDocument()
  expect(screen.queryByRole('link', { name: /^p1/ })).toBeNull()

  await openGate(() => sessionsGate.open({ as_of_seq: 0, sessions: [] }))
  expect(await screen.findByRole('link', { name: /^p1/ })).toBeInTheDocument()
})

it('shows Loading until the project list lands too', async () => {
  const projectsGate = gate()
  stubSide({ projects: [projectsGate] })
  boot(snap(0, [one()]), approvalsRes(0))
  render(<App />)

  await act(async () => {})
  expect(screen.getByText('Loading')).toBeInTheDocument()

  await openGate(() => projectsGate.open({ as_of_seq: 0, projects: [SIDE_PROJECT] }))
  expect(await screen.findByRole('link', { name: /^p1/ })).toBeInTheDocument()
})

it('a failed project read says why and Retry reads it again', async () => {
  const sideCalls = stubSide({ projects: [envelope(502, 'provider down')] })
  boot(snap(0, [one()]), approvalsRes(0), snap(0, [one()]), approvalsRes(0))
  const u = userEvent.setup()
  render(<App />)

  expect(await screen.findByRole('alert')).toHaveTextContent('The agent provider is unavailable — provider down')
  await u.click(screen.getByRole('button', { name: 'Retry' }))

  expect(await screen.findByRole('link', { name: /^p1/ })).toBeInTheDocument()
  expect(sideCalls.filter((c) => c.url === '/api/v1/projects')).toHaveLength(2)
})
it('removing a project goes home and re-reads the projects, the sessions and the approvals', async () => {
  const sideCalls = stubSide({ projects: [json(200, { as_of_seq: 0, projects: [SIDE_PROJECT] }), json(200, { as_of_seq: 0, projects: [] })] })
  const { calls } = boot(snap(0, [one()]), approvalsRes(0), new Response(null, { status: 204 }), snap(0, [one({ project: null })]), approvalsRes(0))
  onProject()
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: 'Remove' }))
  await u.click(screen.getByRole('button', { name: 'Remove project' }))

  await waitFor(() => expect(location.hash).toBe('#/'))
  await waitFor(() => expect(sideCalls.filter((c) => c.url === '/api/v1/projects')).toHaveLength(2))
  expect(calls.map((c) => [c.method, c.url])).toEqual([
    ['GET', '/api/v1/sessions'],
    ['GET', '/api/v1/approvals?state=pending'],
    ['DELETE', '/api/v1/projects/p1'],
    ['GET', '/api/v1/sessions'],
    ['GET', '/api/v1/approvals?state=pending'],
  ])
})
it('starting a session from a project opens it once the sessions snapshot holds it', async () => {
  const { calls } = boot(
    snap(0, [one()]),
    approvalsRes(0),
    json(202, { session_id: 'ses_9' }),
    snap(1, [one(), one({ id: 'ses_9', title: 'fresh start' })]),
  )
  onProject()
  const u = userEvent.setup()
  render(<App />)

  await u.click(await screen.findByRole('button', { name: 'New session' }))
  await screen.findByRole('radio', { name: /Fake/ })
  await u.type(screen.getByRole('textbox', { name: 'First prompt' }), 'go')
  await u.click(screen.getByRole('button', { name: 'Start' }))

  expect(await screen.findByRole('heading', { level: 2, name: 'fresh start' })).toBeInTheDocument()
  expect(location.hash).toBe('#/sessions/ses_9')
  expect(calls.map((c) => [c.method, c.url])).toEqual([
    ['GET', '/api/v1/sessions'],
    ['GET', '/api/v1/approvals?state=pending'],
    ['POST', '/api/v1/projects/p1/sessions'],
    ['GET', '/api/v1/sessions'],
  ])
})
it('with no project the app opens on "Add your first project", and adding one opens it', async () => {
  const p2 = { ...SIDE_PROJECT, id: 'prj-new', name: 'Fresh', path: '/x' }
  stubSide({
    projects: [json(200, { as_of_seq: 0, projects: [] }), json(200, { as_of_seq: 0, projects: [p2] })],
    suggestions: [json(200, { suggestions: [{ path: '/x', name: 'Fresh', sessions: { fake: 1 }, git: false }] })],
  })
  boot(snap(0, []), approvalsRes(0), json(201, p2), snap(0, []), approvalsRes(0))
  const u = userEvent.setup()
  render(<App />)

  expect(await screen.findByRole('heading', { level: 2, name: 'Add your first project' })).toBeInTheDocument()
  await u.click(await screen.findByRole('button', { name: 'Add Fresh' }))

  await waitFor(() => expect(location.hash).toBe('#/projects/prj-new'))
  expect(await screen.findByRole('heading', { level: 2, name: 'Fresh' })).toBeInTheDocument()
})

it('#/add is the same screen with the plain heading once projects exist', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  history.replaceState(null, '', '/#/add')
  render(<App />)

  expect(await screen.findByRole('heading', { level: 2, name: 'Add project' })).toBeInTheDocument()
  expect(within(screen.getByRole('navigation', { name: 'Primary' })).getByRole('link', { name: 'Projects' })).toHaveAttribute('aria-current', 'page')
})
it('renders the title and the directory as text, never as markup', async () => {
  const xss = '<img src=x onerror=alert(1)><script>x()</script>'
  boot(snap(0, [one({ title: xss, directory: xss })]), approvalsRes(0))
  onProject()
  render(<App />)

  expect(await screen.findAllByText(xss)).toHaveLength(2)
  expect(document.querySelectorAll('img, script')).toHaveLength(0)
})

it('a busy session shows the working glyph and the count from the snapshot', async () => {
  boot(snap(0, [one({ status: 'busy' })]), approvalsFor(0, 's1', 2))
  onProject()
  render(<App />)

  // a busy session with a pending approval is waiting, not working: the header counts it once
  expect(await screen.findByText('◐ Waiting', { selector: '.lane-state' })).toBeInTheDocument()
  expect(screen.getByText('1 session · 1 waiting · 0 working')).toBeInTheDocument()
  const waiting = screen.getByRole('region', { name: 'Waiting for you' })
  expect(within(waiting).getAllByRole('button', { name: 'Approve' })).toHaveLength(2)
})

it('a busy session shows the working glyph on its lane', async () => {
  boot(snap(0, [one({ status: 'busy' })]), approvalsRes(0))
  onProject()
  render(<App />)

  expect(await screen.findByText('● Working', { selector: '.lane-state' })).toBeInTheDocument()
})

it('the count follows the snapshot, not the asked event', async () => {
  const refetch = gate()
  const { calls, sockets } = boot(
    snap(0, [one()]),
    approvalsFor(0, 's1', 0), // nothing pending at boot
    refetch, // the one the asked event asks for
  )
  onProject()
  render(<App />)
  await screen.findByText('i18n work')
  expect(screen.getByText('Nothing is waiting.')).toBeInTheDocument()

  await fold(lastSocket(sockets), asked(1))

  // the event is folded but its refetch has not landed: deriving the count here would show 1
  expect(screen.queryByRole('region', { name: 'Waiting for you' })).toBeNull()
  expect(screen.queryByText('◐ Waiting')).toBeNull()
  expect(calls).toHaveLength(3)

  const pending = { permission_id: 'per_1', session_id: 's1', asked_seq: 1, project: 'p1' }
  await openGate(() => refetch.open({ as_of_seq: 1, approvals: [pending] }))

  expect(await screen.findByRole('region', { name: 'Waiting for you' })).toBeInTheDocument()
  expect(screen.getByText('One is waiting now.')).toBeInTheDocument()
})

it('the badge flips to idle from a stream event, with no reload', async () => {
  const { calls, sockets } = boot(snap(0, [one({ status: 'busy' })]), approvalsRes(0))
  onProject()
  render(<App />)
  expect(await screen.findByText('● Working', { selector: '.lane-state' })).toBeInTheDocument()
  const before = calls.length

  await fold(lastSocket(sockets), statusEvent(1, 'idle'))

  expect(screen.getByText('○ Idle', { selector: '.lane-state' })).toBeInTheDocument()
  expect(screen.queryByText('● Working')).toBeNull()
  expect(calls).toHaveLength(before)
})

it('a session with no status seen shows the unknown badge, with no glyph', async () => {
  boot(snap(0, [one({ status: 'unknown' })]), approvalsRes(0))
  onProject()
  render(<App />)

  const word = await screen.findByText('Status unknown', { selector: '.lane-state' })
  expect(word.textContent).not.toMatch(/[●○◐]/)
})

it('percent-encodes a session link', async () => {
  const id = 'C:/Users/me/proj a'
  boot(snap(0, [one({ id, title: 'spaced out' })]), approvalsRes(0))
  onProject()
  render(<App />)

  await userEvent.click(await screen.findByText('spaced out'))
  const href = screen.getByRole('link', { name: 'Open the session' }).getAttribute('href') ?? ''
  expect(href).toBe('#/sessions/C%3A%2FUsers%2Fme%2Fproj%20a')
  expect(parseRoute(href)).toEqual({ name: 'session', id })
})

it('an event for an unknown session id triggers a coalesced sessions refetch', async () => {
  const { calls, sockets } = boot(
    snap(0, [one()]),
    approvalsRes(0),
    snap(1, [one(), one({ id: 's_new', title: 'brand new' })]),
  )
  onProject()
  render(<App />)
  await screen.findByText('i18n work')

  await fold(lastSocket(sockets), statusEvent(1, 'idle', 's_new'))

  expect(await screen.findByText('brand new', { selector: '.lane-title' })).toBeInTheDocument()
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
    '/api/v1/sessions',
  ])
})

// A frame can land between the commit that shows a snapshot and the passive effects after it. The
// MutationObserver fires in that gap (a microtask after the DOM write, before React's scheduled
// effects), so the stream must already hold the handler that knows the snapshot's sessions.
it('a frame right after the snapshot commits is matched against that snapshot', async () => {
  const { calls, sockets } = boot(snap(0, [one()]), approvalsRes(0))
  const landed = new Promise<void>((resolve) => {
    const mo = new MutationObserver(() => {
      if (!document.body.textContent?.includes('i18n work')) return
      mo.disconnect()
      lastSocket(sockets).message(statusEvent(1, 'idle', 's1'))
      resolve()
    })
    mo.observe(document.body, { childList: true, subtree: true, characterData: true })
  })
  onProject()
  render(<App />)
  await landed
  await act(async () => {})

  expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions', '/api/v1/approvals?state=pending'])
})
// --- the shell: landmarks, focus, the pending count ----------------------------------------

// A hash change is delivered on a later task, like a real navigation.
async function goto(hash: string): Promise<void> {
  location.hash = hash
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0))
  })
}

const loaded = () => waitFor(() => expect(screen.queryByText('Loading')).toBeNull())

it.each(['#/', '#/approvals', '#/sessions/s1', '#/nope'])(
  '%s has exactly one banner, one Primary navigation and one main',
  async (hash) => {
    boot(snap(0, [one()]), approvalsRes(0))
    history.replaceState(null, '', `/${hash}`)
    render(<App />)
    await loaded()

    expect(screen.getAllByRole('banner')).toHaveLength(1)
    expect(screen.getAllByRole('navigation')).toHaveLength(1)
    expect(screen.getByRole('navigation', { name: 'Primary' })).toBeInTheDocument()
    expect(screen.getAllByRole('main')).toHaveLength(1)
  },
)

it('the token prompt has no navigation and calls nothing', () => {
  const calls = stubQueuedFetch()
  render(<App />)

  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
  expect(screen.queryByRole('navigation')).toBeNull()
  expect(calls).toHaveLength(0)
})

it('does not move focus on first load', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  history.replaceState(null, '', '/#/approvals')
  render(<App />)
  await loaded()

  expect(document.activeElement).toBe(document.body)
})

it('a route change to a screen with a heading focuses that h2', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  render(<App />)
  await loaded()

  await goto('#/approvals')

  expect(screen.getByRole('heading', { level: 2, name: 'Approvals' })).toHaveFocus()
})

it('a route change to a session keeps focus on its h2', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  render(<App />)
  await loaded()

  await goto('#/sessions/s1')

  expect(document.activeElement?.tagName).toBe('H2')
  expect(screen.queryByRole('heading', { name: 'Commands', hidden: true })).toBeNull()
})

it('a route change to a screen without a heading focuses main', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  render(<App />)
  await loaded()

  await goto('#/nope')

  expect(screen.getByRole('main')).toHaveFocus()
})

it('a refetch or an event keeps focus where it is', async () => {
  const { sockets } = boot(snap(0, [one()]), approvalsRes(0), approvalsRes(1, 1))
  render(<App />)
  await loaded()
  await goto('#/approvals')
  // the operator has moved on to another control; data arriving must not pull focus back
  const signOut = screen.getByRole('button', { name: /sign out/i })
  act(() => signOut.focus())

  await fold(lastSocket(sockets), asked(1))
  await screen.findByText('per_0')

  expect(signOut).toHaveFocus()
})

it('the nav count is the snapshot size, live, and counts approvals of sessions not loaded yet', async () => {
  const { sockets } = boot(snap(0, [one()]), approvalsFor(0, 's9', 2), approvalsFor(1, 's9', 1))
  render(<App />)

  expect(await screen.findByRole('link', { name: 'Approvals (2)' })).toHaveAttribute('href', '#/approvals')

  await fold(lastSocket(sockets), asked(1))

  expect(await screen.findByRole('link', { name: 'Approvals (1)' })).toBeInTheDocument()
  expect(screen.queryByRole('link', { name: 'Approvals (2)' })).toBeNull()
})

it('the approvals route renders the inbox and marks only Approvals current', async () => {
  boot(snap(0, [one()]), approvalsFor(0, 's1', 1))
  history.replaceState(null, '', '/#/approvals')
  render(<App />)

  const main = screen.getByRole('main')
  expect(await within(main).findByRole('heading', { level: 2, name: 'Approvals' })).toBeInTheDocument()
  expect(within(main).getByRole('button', { name: 'Approve' })).toBeInTheDocument()
  const nav = screen.getByRole('navigation', { name: 'Primary' })
  expect(within(nav).getByRole('link', { name: 'Approvals (1)' })).toHaveAttribute('aria-current', 'page')
  expect(within(nav).getByRole('link', { name: 'Projects' })).not.toHaveAttribute('aria-current')
})

it('an old #/activity bookmark lands on Projects: the Activity tab is gone', async () => {
  boot(snap(0, [one()]), approvalsRes(0))
  history.replaceState(null, '', '/#/activity')
  render(<App />)
  await loaded()

  const main = screen.getByRole('main')
  expect(within(main).queryByText('That address holds nothing.')).toBeNull()
  expect(within(main).queryByRole('heading', { name: 'Activity' })).toBeNull()
  const nav = screen.getByRole('navigation', { name: 'Primary' })
  expect(within(nav).queryByRole('link', { name: 'Activity' })).toBeNull()
  expect(within(nav).getByRole('link', { name: 'Projects' })).toHaveAttribute('aria-current', 'page')
})

// --- the project chronicle: one row per command ---------------------------------------

// A command step as the Node streams it. The envelope project_id is whatever the Node had (often
// nothing), which is why the project screen must not scope by it.
const step = (seq: number, commandId: string, sessionId: string, state: string, envProject = '') =>
  JSON.stringify({
    seq,
    ts: `2026-01-01T00:00:${String(seq).padStart(2, '0')}Z`,
    type: 'command.transitioned',
    session_id: sessionId,
    project_id: envProject,
    payload: { command_id: commandId, kind: 'reply_permission', state, permission_id: 'per_1', reply: 'once' },
  })

// Two projects: p1 holds s1 and s2, p2 holds s3. The Node registers both.
const twoProjects = () => {
  stubSide({ projects: [json(200, { as_of_seq: 0, projects: [SIDE_PROJECT, { ...SIDE_PROJECT, id: 'p2', name: 'p2', path: 'C:\\work\\p2' }] })] })
  return snap(0, [
    one(),
    one({ id: 's2', title: 'second' }),
    one({ id: 's3', project_id: 'p2', project: 'p2', title: 'billing work' }),
  ])
}

it('a project’s chronicle folds the commands of its held sessions into one row each, linking to its session', async () => {
  const { sockets } = boot(twoProjects(), approvalsRes(0), approvalsRes(9), approvalsRes(9), approvalsRes(9))
  history.replaceState(null, '', '/#/projects/p1')
  render(<App />)
  await loaded()

  await fold(
    lastSocket(sockets),
    step(1, 'cmd-1', 's1', 'REQUESTED'),
    step(2, 'cmd-1', 's1', 'SUCCEEDED'),
    step(3, 'cmd-2', 's2', 'REQUESTED'),
    step(4, 'cmd-3', 's3', 'REQUESTED'),
  )

  const main = screen.getByRole('main')
  expect(within(main).getByRole('heading', { level: 3, name: 'Chronicle' })).toBeInTheDocument()
  // newest first, and never one row per transition
  const rows = main.querySelectorAll('li[data-command]')
  expect([...rows].map((r) => r.getAttribute('data-command'))).toEqual(['cmd-2', 'cmd-1'])
  const hrefs = [...rows].map((r) => r.querySelector('a')?.getAttribute('href'))
  expect(hrefs).toEqual(['#/sessions/s2', '#/sessions/s1'])
  expect(within(main).queryByText(/REQUESTED/)).toBeNull()
  expect(main.querySelector('[data-command="cmd-3"]')).toBeNull()
})

it('a command whose envelope project_id is empty still lists under its held session project', async () => {
  const { sockets } = boot(twoProjects(), approvalsRes(0), approvalsRes(9))
  history.replaceState(null, '', '/#/projects/p1')
  render(<App />)
  await loaded()

  await fold(lastSocket(sockets), step(1, 'cmd-1', 's1', 'REQUESTED', ''))

  const row = screen.getByRole('main').querySelector('li[data-command="cmd-1"]')
  expect(row).not.toBeNull()
  expect(row?.querySelector('a')).toHaveAttribute('href', '#/sessions/s1')
})

it('an envelope project_id naming another project does not move a command out of its held session project', async () => {
  const { sockets } = boot(twoProjects(), approvalsRes(0), approvalsRes(9))
  history.replaceState(null, '', '/#/projects/p1')
  render(<App />)
  await loaded()

  await fold(lastSocket(sockets), step(1, 'cmd-1', 's1', 'REQUESTED', 'p2'))

  expect(screen.getByRole('main').querySelector('li[data-command="cmd-1"]')).not.toBeNull()
})

it('a project with nothing in its chronicle says so, and has no command rows', async () => {
  boot(twoProjects(), approvalsRes(0))
  history.replaceState(null, '', '/#/projects/p2')
  render(<App />)
  await loaded()

  const main = screen.getByRole('main')
  expect(within(main).getByRole('heading', { level: 3, name: 'Chronicle' })).toBeInTheDocument()
  expect(within(main).queryByRole('heading', { name: 'Commands' })).toBeNull()
  expect(within(main).getByText('Nothing has happened yet.')).toBeInTheDocument()
  expect(main.querySelectorAll('li[data-command]')).toHaveLength(0)
})

it('route focus stays on the project h2, not on the Chronicle h3', async () => {
  boot(twoProjects(), approvalsRes(0))
  render(<App />)
  await loaded()

  await goto('#/projects/p1')

  const h3 = screen.getByRole('heading', { level: 3, name: 'Chronicle' })
  expect(document.activeElement?.tagName).toBe('H2')
  expect(document.activeElement).toHaveTextContent('p1')
  expect(h3).not.toHaveFocus()
})

it('command rows add no request beyond the snapshot and approvals reads', async () => {
  const { calls, sockets } = boot(twoProjects(), approvalsRes(0), approvalsRes(9), approvalsRes(9))
  history.replaceState(null, '', '/#/projects/p1')
  render(<App />)
  await loaded()

  await fold(lastSocket(sockets), step(1, 'cmd-1', 's1', 'REQUESTED'), step(2, 'cmd-1', 's1', 'FAILED'))
  // the project chronicle holds the command row; the session screen shows the same commands in its feed
  expect(screen.getByRole('main').querySelector('li[data-command="cmd-1"]')).not.toBeNull()
  await goto('#/sessions/s1')

  expect(screen.getByRole('main').querySelector('li[data-seq="2"]')).not.toBeNull()
  expect(calls.length).toBeGreaterThanOrEqual(2)
  for (const c of calls) expect(['/api/v1/sessions', '/api/v1/approvals?state=pending']).toContain(c.url)
})

const NODE_CONFIG = { listen_addr: '127.0.0.1:7878', public_url: null, allowed_origins: [], static_token: false, web_client: 'none', claude_permission_mode: null, opencode_url: null }

it('renders Settings while the sessions snapshot is still pending, with no Loading gate', async () => {
  const sessionsGate = gate() // never opened: the sessions read stays in flight for the whole test
  // Child effects fetch before Shell's reload, so answer by URL, not by queue order.
  const calls: string[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      calls.push(url)
      if (url === '/api/v1/node') return json(200, { node_id: 'node-abc', version: '0.4.2', started_at: '2026-01-01T00:00:00Z', provider: { name: 'fake', capabilities: { start_session: false, always_reply: false, permissions_durable: true, transcripts: true, queued_prompts: true, usage: true } } })
      if (url === '/api/v1/node/config') return json(200, NODE_CONFIG)
      if (url === '/api/v1/auth/devices')
        return json(200, [
          { id: 'd1', name: 'laptop', created_at: '2026-01-02T03:04:00Z', last_used_at: null, revoked_at: null, current: true, push: false },
        ])
      if (url === '/api/v1/sessions') return sessionsGate.promise
      return approvalsRes(0)
    }),
  )
  stubWebSocket()
  setToken(TOKEN)
  history.replaceState(null, '', '/#/settings')
  render(<App />)

  expect(await screen.findByRole('heading', { level: 2, name: 'Settings' })).toBeInTheDocument()
  expect(await screen.findByText('node-abc')).toBeInTheDocument()
  const row = (await screen.findByText('laptop')).closest('li') as HTMLElement
  expect(within(row).getByText('This device')).toBeInTheDocument()
  expect(calls).toContain('/api/v1/sessions') // the sessions read really is pending
  expect(screen.queryByText('Loading')).toBeNull()
  expect(screen.getByRole('link', { name: 'Settings' })).toHaveAttribute('aria-current', 'page')
})

// Settings is the second door to the same sign-out: it must behave like the bar button.
function stubSettingsApp(del: Response | Promise<Response>) {
  const calls: Array<[string, string]> = []
  const devices = [
    { id: 'd1', name: 'laptop', created_at: '2026-01-02T03:04:00Z', last_used_at: null, revoked_at: null, current: true, push: false },
    { id: 'd2', name: 'phone', created_at: '2026-01-02T03:04:00Z', last_used_at: null, revoked_at: null, current: false, push: false },
  ]
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? 'GET'
      calls.push([method, url])
      if (method === 'DELETE') return del
      if (url === '/api/v1/auth/devices') return json(200, devices)
      if (url === '/api/v1/node') return json(200, { node_id: 'node-abc', version: '0.4.2', started_at: '2026-01-01T00:00:00Z', provider: { name: 'fake', capabilities: { start_session: false, always_reply: false, permissions_durable: true, transcripts: true, queued_prompts: true, usage: true } } })
      if (url === '/api/v1/node/config') return json(200, NODE_CONFIG)
      if (url === '/api/v1/sessions') return sessionsRes(0)
      return approvalsRes(0)
    }),
  )
  stubWebSocket()
  withCredential()
  history.replaceState(null, '', '/#/settings')
  return calls
}

it('revoking the current device from Settings signs out cleanly: one DELETE, no RESTARTED notice', async () => {
  const calls = stubSettingsApp(noContent())
  const u = userEvent.setup()
  render(<App />)

  const row = (await screen.findByText('laptop')).closest('li') as HTMLElement
  await u.click(within(row).getByRole('button', { name: 'Revoke' }))
  await u.click(within(row).getByRole('button', { name: 'Confirm' }))

  await screen.findByLabelText(PROMPT)
  expect(calls.filter(([m]) => m === 'DELETE')).toEqual([['DELETE', '/api/v1/auth/devices/d1']])
  expect(screen.queryByText(RESTARTED)).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
})

it('while the current device is being revoked, every Revoke and the bar Sign out are disabled', async () => {
  const revoke = gate204()
  stubSettingsApp(revoke.promise)
  const u = userEvent.setup()
  render(<App />)

  const row = (await screen.findByText('laptop')).closest('li') as HTMLElement
  const other = (await screen.findByText('phone')).closest('li') as HTMLElement
  await u.click(within(row).getByRole('button', { name: 'Revoke' }))
  await u.click(within(row).getByRole('button', { name: 'Confirm' }))

  await waitFor(() => expect(within(other).getByRole('button', { name: 'Revoke' })).toBeDisabled())
  expect(screen.getByRole('button', { name: /sign out/i })).toBeDisabled()
  await openGate(() => revoke.open())
  await screen.findByLabelText(PROMPT)
})

it('the sessions list never reads usage: the line lives in the session header only', async () => {
  boot(snap(0, [one(), one({ id: 's2', title: 'billing work' })]), approvalsRes(0))
  const usageCalls = stubUsage()
  history.replaceState(null, '', '/#/projects/p1')
  render(<App />)

  expect(await screen.findByText('i18n work', { selector: '.lane-title' })).toBeInTheDocument()
  expect(screen.getByText('billing work', { selector: '.lane-title' })).toBeInTheDocument()
  await act(async () => {})
  expect(usageCalls).toHaveLength(0)
})
