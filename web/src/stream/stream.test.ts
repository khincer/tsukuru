import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api, ApiError } from '../api/client'
import type { components } from '../api/schema'
import { json, stubFetch } from '../test/fetch'
import { lastSocket, stubTimer, stubWebSocket } from '../test/mockws'
import { getToken, setCredential, setToken } from '../token/token'
import { backoff, openStream, wsUrl, type StreamOptions, type StreamStatus } from './stream'

type Event = components['schemas']['Event']
type H = ReturnType<typeof harness>

const T = 'tok-SECRET_123'
const frame = (seq: number) => JSON.stringify({ seq, ts: 't', type: 'node.prompt', payload: {} })
const allSeqs = (n: number) => Array.from({ length: n }, (_, i) => i + 1)

// Everything the stream is handed is injected: the socket, the timer and the jitter. No wall clock.
function harness(o: Partial<StreamOptions> = {}) {
  const sockets = stubWebSocket()
  const timer = stubTimer()
  const events: Event[] = []
  const statuses: StreamStatus[] = []
  const calls = { onReset: 0, onUnauthorized: 0 }
  // fake signal sources: the real document/window would leak listeners across tests
  const doc = Object.assign(new EventTarget(), { visibilityState: 'visible' as DocumentVisibilityState })
  const win = new EventTarget()
  const stream = openStream({
    token: T,
    from: 0,
    rnd: () => 1,
    timer,
    signals: { doc, win },
    onEvent: (e) => events.push(e),
    onStatus: (s) => statuses.push(s),
    onReset: () => calls.onReset++,
    onUnauthorized: () => calls.onUnauthorized++,
    ...o,
  })
  return {
    sockets,
    timer,
    events,
    statuses,
    calls,
    stream,
    doc,
    win,
    ws: () => lastSocket(sockets),
    url: (i: number) => sockets[i]?.url ?? '',
    seqs: () => events.map((e) => e.seq),
  }
}

// Drops the current socket and runs the reconnect delay that follows it.
const drop = (h: H) => {
  h.ws().remoteClose(1006)
  h.timer.fire(h.timer.delays.length - 1)
}

// The failure that trips the probe: a backoff delay is not scheduled for it.
const fail = (h: H) => h.ws().remoteClose(1006)

// A probe the test settles by hand, so the async branch needs no polling.
function deferredProbe() {
  const calls: number[] = []
  let ok!: (v: number) => void
  let bad!: (e: unknown) => void
  const promise = new Promise<number>((res, rej) => {
    ok = res
    bad = rej
  })
  return { calls, ok, bad, probe: (from: number) => (calls.push(from), promise) }
}

// One turn of the macrotask queue drains the probe continuation.
const settled = () => new Promise((r) => setTimeout(r, 0))

// The file's `Event` is the API schema type, so the DOM one is reached through globalThis.
type Src = Pick<H, 'doc' | 'win'>
const fire = {
  visible: (h: Src) => h.doc.dispatchEvent(new globalThis.Event('visibilitychange')),
  online: (h: Src) => h.win.dispatchEvent(new globalThis.Event('online')),
  pageshow: (h: Src, persisted = true) =>
    h.win.dispatchEvent(Object.assign(new globalThis.Event('pageshow'), { persisted })),
}
const triggers = [
  ['visibilitychange (visible)', fire.visible],
  ['online', fire.online],
  ['pageshow (persisted)', fire.pageshow],
] as const

beforeEach(() => sessionStorage.clear())
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('handshake', () => {
  it('offers tsukuru.v1 and bearer.<token> as subprotocols, with the token in neither the URL nor a header', () => {
    const h = harness({ from: 7 })

    expect(h.url(0)).toBe(`ws://${location.host}/api/v1/ws?from_seq=7`)
    expect(h.ws().protocols).toEqual(['tsukuru.v1', `bearer.${T}`])
    expect(h.url(0)).not.toContain('token=')
    expect(h.url(0)).not.toContain(T)
  })

  it('wsUrl follows the page scheme, so an https page is wss and http is ws', () => {
    expect(wsUrl({ protocol: 'https:', host: 'h:1' })).toBe('wss://h:1')
    expect(wsUrl({ protocol: 'http:', host: 'h:1' })).toBe('ws://h:1')
    expect(wsUrl()).toBe(`ws://${location.host}`)
  })

  it('connects from seq 0 on the first try, with no snapshot to start from', () => {
    const h = harness({ from: 0 })

    expect(h.url(0)).toBe(`ws://${location.host}/api/v1/ws?from_seq=0`)
  })
})

describe('frames', () => {
  it('drops duplicates and older events on resume, so 1..5 then 4..7 is 1..7 exactly once', () => {
    const h = harness()
    h.ws().open()
    for (const seq of [1, 2, 3, 4, 5]) h.ws().message(frame(seq))
    drop(h)
    h.ws().open()
    for (const seq of [4, 5, 6, 7]) h.ws().message(frame(seq))

    expect(h.seqs()).toEqual([1, 2, 3, 4, 5, 6, 7])
    expect(h.url(1)).toBe(`ws://${location.host}/api/v1/ws?from_seq=5`)
  })

  it('drops a malformed frame and keeps the socket open for the next valid one', () => {
    const h = harness()
    h.ws().open()
    for (const bad of [
      'not json',
      '{"type":"node.prompt"}',
      '{"seq":"3","type":"node.prompt"}',
      '{"seq":4}',
      '[1,2]',
      '7',
      'null',
    ]) {
      h.ws().message(bad)
    }
    h.ws().message(frame(1))

    expect(h.seqs()).toEqual([1])
    expect(h.ws().closeCodes).toEqual([])
    expect(h.sockets).toHaveLength(1)
  })
})

describe('backoff', () => {
  it('doubles from the base with full jitter, capped', () => {
    expect([1, 2, 3, 4].map((n) => backoff(n, { rnd: () => 1 }))).toEqual([1000, 2000, 4000, 8000])
    expect(backoff(5, { rnd: () => 1 })).toBe(16000)
    expect(backoff(10, { rnd: () => 1 })).toBe(30000)
    expect(backoff(10, { rnd: () => 0 })).toBe(0)
    expect(backoff(3, { rnd: () => 0.5 })).toBe(2000)
    expect(backoff(3, { base: 100, cap: 250, rnd: () => 1 })).toBe(250)
  })

  it('schedules the delay the failure count asks for, and a live socket resets it to the base', () => {
    const h = harness()
    drop(h)
    expect(h.timer.delays).toEqual([1000])
    drop(h)
    expect(h.timer.delays).toEqual([1000, 2000])
    h.ws().open()
    drop(h)
    expect(h.timer.delays).toEqual([1000, 2000, 1000])
  })
})

describe('a slow consumer', () => {
  it('goes connecting -> live -> reconnecting, resumes at the last seq and stays in order', () => {
    const h = harness()
    expect(h.statuses).toEqual(['connecting'])
    h.ws().open()
    for (const seq of allSeqs(20)) h.ws().message(frame(seq))
    h.ws().remoteClose(1006)
    expect(h.statuses).toEqual(['connecting', 'live', 'reconnecting'])

    drop(h)
    expect(h.sockets).toHaveLength(2)
    expect(h.url(1)).toBe(`ws://${location.host}/api/v1/ws?from_seq=20`)
    h.ws().open()
    for (const seq of allSeqs(25).slice(20)) h.ws().message(frame(seq))

    expect(h.seqs()).toEqual(allSeqs(25))
    expect(h.statuses.at(-1)).toBe('live')
  })
})

describe('stop', () => {
  it('cancels the pending reconnect, closes an open socket with 1000 and ignores late callbacks', () => {
    const h = harness()
    h.ws().open()
    h.ws().remoteClose(1006)
    expect(h.timer.pending()).toBe(1)

    h.stream.stop()
    expect(h.timer.pending()).toBe(0)
    h.timer.fire(0)
    h.ws().message(frame(99))
    h.ws().remoteClose(1006)
    expect(h.sockets).toHaveLength(1)
    expect(h.events).toEqual([])
    expect(h.statuses).toEqual(['connecting', 'live', 'reconnecting'])

    const open = harness()
    open.ws().open()
    open.stream.stop()
    expect(open.ws().closeCodes).toEqual([1000])
  })
})

describe('the handshake probe', () => {
  it('asks the REST log for its head after three failures that never opened, from the last seq', async () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    drop(h)
    drop(h)
    fail(h)

    expect(p.calls).toEqual([0])
    expect(h.timer.pending()).toBe(0)
    p.ok(500)
    await settled()
    // the streak is unbroken, so the delay keeps doubling instead of resetting to the base
    expect(h.statuses.at(-1)).toBe('reconnecting')
    expect(h.timer.delays).toEqual([1000, 2000, 4000])
  })

  it('401 is terminal: unauthorized, no new socket, no timer left, token cleared', async () => {
    setToken(T)
    const h = harness({ probe: api.probe })
    stubFetch(json(401, { error: { code: 'unauthorized', message: 'bad token' } }))
    drop(h)
    drop(h)
    fail(h)
    const built = h.sockets.length
    await settled()

    expect(h.statuses.at(-1)).toBe('unauthorized')
    expect(h.calls.onUnauthorized).toBe(1)
    expect(h.sockets).toHaveLength(built)
    expect(h.timer.pending()).toBe(0)
    expect(getToken()).toBeNull()
  })

  it('403 is terminal too but keeps the token, and does not prompt for a new one', async () => {
    setToken(T)
    const h = harness({ probe: api.probe })
    stubFetch(json(403, { error: { code: 'host_forbidden', message: 'denied' } }))
    drop(h)
    drop(h)
    fail(h)
    const built = h.sockets.length
    await settled()

    expect(h.statuses.at(-1)).toBe('denied')
    expect(h.calls.onUnauthorized).toBe(0)
    expect(h.sockets).toHaveLength(built)
    expect(h.timer.pending()).toBe(0)
    expect(getToken()).toBe(T)
  })

  it('a rejected probe keeps backing off and probes again at the sixth failure', async () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    drop(h)
    drop(h)
    fail(h)
    p.bad(new ApiError(0, 'network', 'cannot reach the Node'))
    await settled()
    expect(h.statuses.at(-1)).toBe('reconnecting')
    expect(h.calls.onUnauthorized).toBe(0)

    drop(h)
    drop(h)
    fail(h)
    expect(p.calls).toEqual([0, 0])
  })

  it('a head behind the last seq means the log was reset: rewind, report and reconnect from 0 now', async () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    h.ws().open()
    for (const seq of allSeqs(20)) h.ws().message(frame(seq))
    h.ws().remoteClose(1006)
    h.timer.fire(0)
    h.ws().remoteClose(1006)
    h.timer.fire(1)
    fail(h)
    expect(p.calls).toEqual([20])
    expect(h.timer.pending()).toBe(0)

    p.ok(3)
    await settled()
    expect(h.calls.onReset).toBe(1)
    expect(h.sockets).toHaveLength(4)
    expect(h.url(3)).toBe(`ws://${location.host}/api/v1/ws?from_seq=0`)
    expect(h.timer.pending()).toBe(0)

    h.ws().open()
    h.ws().message(frame(1))
    expect(h.seqs()).toEqual(allSeqs(20).concat(1))
  })

  it('does not read a reset into a log that simply advanced while the probe was in flight', async () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    h.ws().open()
    for (const seq of allSeqs(20)) h.ws().message(frame(seq))
    h.ws().remoteClose(1006)
    h.timer.fire(0)
    h.ws().remoteClose(1006)
    h.timer.fire(1)
    fail(h)
    expect(p.calls).toEqual([20])

    h.ws().message(frame(21)) // the live socket delivered before the probe answered
    p.ok(20) // the head the request actually read, now behind what the client holds
    await settled()

    expect(h.calls.onReset).toBe(0)
    expect(h.statuses.at(-1)).toBe('reconnecting')
    expect(h.timer.pending()).toBe(1)
  })

  it('a 1008 close probes at once, with no backoff timer', async () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    h.ws().open()
    h.ws().remoteClose(1008)

    expect(p.calls).toEqual([0])
    expect(h.timer.delays).toEqual([])
    p.ok(0) // the log is fine: the ordinary backoff retry resumes
    await settled()
    expect(h.statuses.at(-1)).toBe('reconnecting')
    expect(h.timer.pending()).toBe(1)
  })

  it('a 1008 whose probe is 401 is unauthorized and the client clears the store', async () => {
    setCredential({ credential: 'K', id: 'd1' })
    const h = harness({ probe: api.probe, token: 'K' })
    stubFetch(json(401, { error: { code: 'unauthorized', message: 'revoked' } }))
    h.ws().remoteClose(1008)
    await settled()

    expect(h.statuses.at(-1)).toBe('unauthorized')
    expect(h.calls.onUnauthorized).toBe(1)
    expect(h.timer.pending()).toBe(0)
    expect(getToken()).toBeNull()
  })

  it('a non-1008 close does not probe before the third failure; the credential rides the subprotocol only', () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe, token: 'K' })
    h.ws().remoteClose(1006)
    expect(p.calls).toEqual([])
    expect(h.timer.delays).toEqual([1000])
    expect(h.ws().protocols).toEqual(['tsukuru.v1', 'bearer.K'])
    expect(h.url(0)).not.toContain('K')
  })

  it('never probes while the socket keeps opening, however often it drops', () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    for (let i = 0; i < 4; i++) {
      h.ws().open()
      drop(h)
    }

    expect(p.calls).toEqual([])
    expect(h.timer.delays).toEqual([1000, 1000, 1000, 1000])
  })
})

describe('nudge', () => {
  it.each(triggers)('%s cancels the backoff and reconnects at once from the last seq', (_n, trigger) => {
    const h = harness()
    h.ws().open()
    for (const seq of [1, 2, 3]) h.ws().message(frame(seq))
    h.ws().remoteClose(1006)
    expect(h.statuses.at(-1)).toBe('reconnecting')
    expect(h.timer.pending()).toBe(1)

    trigger(h)

    expect(h.sockets).toHaveLength(2)
    expect(h.url(1)).toBe(`ws://${location.host}/api/v1/ws?from_seq=3`)
    expect(h.timer.pending()).toBe(0)
    expect(h.statuses.at(-1)).toBe('connecting')
  })

  it.each([
    ['a pending backoff', false],
    ['an open socket', true],
  ])('ignores a hidden visibilitychange and a non-persisted pageshow with %s', (_n, open) => {
    const h = harness()
    const first = h.ws()
    if (open) first.open()
    else first.remoteClose(1006)
    const pending = h.timer.pending()

    h.doc.visibilityState = 'hidden'
    fire.visible(h)
    fire.pageshow(h, false)

    expect(h.sockets).toHaveLength(1)
    expect(h.timer.pending()).toBe(pending)
    expect(first.closeCodes).toEqual([])
  })

  it('on an open socket closes it once, reopens from the last seq and ignores the old socket afterwards', () => {
    const h = harness()
    const old = h.ws()
    old.open()
    for (const seq of allSeqs(9)) old.message(frame(seq))

    fire.online(h)
    expect(old.closeCodes).toEqual([1000])
    expect(h.sockets).toHaveLength(2)
    expect(h.url(1)).toBe(`ws://${location.host}/api/v1/ws?from_seq=9`)

    const statuses = [...h.statuses]
    old.remoteClose(1006)
    old.message(frame(10))

    expect(h.timer.pending()).toBe(0)
    expect(h.statuses).toEqual(statuses)
    expect(h.sockets).toHaveLength(2)
    expect(h.seqs()).toEqual(allSeqs(9))
  })

  it('resets the failure streak: after two failures that never opened the next delay is the base', () => {
    const h = harness()
    drop(h)
    h.ws().remoteClose(1006)
    expect(h.timer.delays).toEqual([1000, 2000])

    fire.online(h)
    h.ws().remoteClose(1006)

    expect(h.timer.delays.at(-1)).toBe(1000)
  })

  it('a burst of signals builds one socket: nudges are ignored while one is connecting', () => {
    const h = harness()
    h.ws().open()
    fire.online(h)
    expect(h.sockets).toHaveLength(2)

    fire.visible(h)
    fire.online(h)
    fire.pageshow(h)

    expect(h.sockets).toHaveLength(2)
    expect(h.ws().closeCodes).toEqual([])
  })

  it('ignores a nudge while a probe is in flight and leaves its outcome to decide', async () => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    drop(h)
    drop(h)
    fail(h)
    expect(p.calls).toEqual([0])

    fire.online(h)
    expect(h.sockets).toHaveLength(3)

    p.ok(0) // not a reset: the ordinary backoff retry follows
    await settled()
    expect(h.sockets).toHaveLength(3)
    expect(h.timer.pending()).toBe(1)
    expect(h.statuses.at(-1)).toBe('reconnecting')

    // the settled probe no longer holds nudges back: the pending retry is skipped
    fire.online(h)
    expect(h.sockets).toHaveLength(4)
    expect(h.timer.pending()).toBe(0)
  })

  it.each([
    [401, 'unauthorized'],
    [403, 'denied'],
  ])('stays terminal after a %i probe: no socket and no status change', async (code, status) => {
    const p = deferredProbe()
    const h = harness({ probe: p.probe })
    drop(h)
    drop(h)
    fail(h)
    p.bad(new ApiError(code, 'x', 'x'))
    await settled()
    expect(h.statuses.at(-1)).toBe(status)
    const built = h.sockets.length
    const seen = h.statuses.length

    fire.visible(h)
    fire.online(h)
    fire.pageshow(h)

    expect(h.sockets).toHaveLength(built)
    expect(h.statuses).toHaveLength(seen)
  })

  // Deviation from the spec ("zero registered listeners"): a plain EventTarget cannot enumerate its
  // listeners, so the teardown is asserted through spies on add/removeEventListener.
  it('stop() removes the three listeners it added and later signals build nothing', () => {
    const doc = Object.assign(new EventTarget(), { visibilityState: 'visible' as DocumentVisibilityState })
    const win = new EventTarget()
    const added = [vi.spyOn(doc, 'addEventListener'), vi.spyOn(win, 'addEventListener')]
    const removed = [vi.spyOn(doc, 'removeEventListener'), vi.spyOn(win, 'removeEventListener')]
    const h = harness({ signals: { doc, win } })
    h.ws().open()

    h.stream.stop()
    const built = h.sockets.length
    fire.visible({ doc, win })
    fire.online({ doc, win })
    fire.pageshow({ doc, win })

    expect(h.sockets).toHaveLength(built)
    expect(added[0]?.mock.calls.map((c) => [c[0], c[1]])).toEqual(
      removed[0]?.mock.calls.map((c) => [c[0], c[1]]),
    )
    expect(added[1]?.mock.calls.map((c) => [c[0], c[1]])).toEqual(
      removed[1]?.mock.calls.map((c) => [c[0], c[1]]),
    )
    expect(added[0]?.mock.calls.map((c) => c[0])).toEqual(['visibilitychange'])
    expect(added[1]?.mock.calls.map((c) => c[0])).toEqual(['online', 'pageshow'])
  })

  it('unmount (stop) with a pending reconnect timer builds no socket and leaves no listener', () => {
    const doc = Object.assign(new EventTarget(), { visibilityState: 'visible' as DocumentVisibilityState })
    const win = new EventTarget()
    const removed = [vi.spyOn(doc, 'removeEventListener'), vi.spyOn(win, 'removeEventListener')]
    const h = harness({ signals: { doc, win } })
    h.ws().remoteClose(1006)
    expect(h.timer.pending()).toBe(1)

    h.stream.stop()
    h.timer.fire(0)
    fire.online({ doc, win })

    expect(h.sockets).toHaveLength(1)
    expect(removed[0]).toHaveBeenCalledTimes(1)
    expect(removed[1]).toHaveBeenCalledTimes(2)
  })

  it('applies each event once across a nudge: 1..5, nudge, then 4..7 resent is 1..7', () => {
    const h = harness()
    h.ws().open()
    for (const seq of [1, 2, 3, 4, 5]) h.ws().message(frame(seq))

    fire.online(h)
    expect(h.url(1)).toBe(`ws://${location.host}/api/v1/ws?from_seq=5`)
    h.ws().open()
    for (const seq of [4, 5, 6, 7]) h.ws().message(frame(seq))

    expect(h.seqs()).toEqual([1, 2, 3, 4, 5, 6, 7])
  })
})
