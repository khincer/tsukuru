import { api, ApiError } from '../api/client'
import type { components } from '../api/schema'

type Event = components['schemas']['Event']

// 'stopped' is part of the union for a consumer that renders the status, but the machine below has
// no stop transition: stop() is terminal and silent, and the hook unmounts with it.
export type StreamStatus = 'connecting' | 'live' | 'reconnecting' | 'unauthorized' | 'denied' | 'stopped'

// Consecutive failures that never opened before the REST log is asked what it has.
export const PROBE_AFTER = 3

export interface StreamOptions {
  token: string
  from: number
  onEvent(e: Event): void
  onStatus(s: StreamStatus): void
  onReset(): void
  // Optional: a caller that only renders the status (the hook) has nothing to do on a 401, since
  // the stored token is already cleared by client.ts.
  onUnauthorized?(): void
  probe?(from: number): Promise<number>
  rnd?: () => number
  timer?: { set: (fn: () => void, ms: number) => number; clear: (id: number) => void }
  // Where the resume signals come from; injectable so a test owns the listeners.
  signals?: { doc: EventTarget & { visibilityState: DocumentVisibilityState }; win: EventTarget }
}

// Exponential backoff with full jitter: the bound doubles per consecutive failure and rnd() picks a
// point in 0..bound, so a browser that reloads twice does not retry in lockstep. Base and cap are
// injectable so a test asserts the schedule without waiting on real milliseconds.
export function backoff(
  n: number,
  o: { base?: number; cap?: number; rnd?: () => number } = {},
): number {
  const { base = 1000, cap = 30000, rnd = Math.random } = o
  return rnd() * Math.min(cap, base * 2 ** (n - 1))
}

// The page's own origin as a WebSocket origin: an https page must use wss or the browser blocks the
// upgrade as mixed content. Pure, so the scheme is testable without a document.
export function wsUrl(loc: { protocol: string; host: string } = location): string {
  return `${loc.protocol === 'https:' ? 'wss' : 'ws'}://${loc.host}`
}

// One WebSocket to the whole log, resumed from the last seq seen. The token rides in a subprotocol
// and nowhere else: never the query string, never a header, never a log line.
export function openStream(o: StreamOptions): { stop(): void } {
  const { token, onEvent, onStatus, onReset } = o
  const rnd = o.rnd ?? Math.random
  const timer = o.timer ?? { set: (fn, ms) => setTimeout(fn, ms), clear: (id) => clearTimeout(id) }
  const probe = o.probe ?? api.probe
  const { doc, win } = o.signals ?? { doc: document, win: window }

  let last = o.from
  let fails = 0
  let opened = false
  let stopped = false
  let probing = false
  let pending: number | undefined
  let socket: WebSocket | null = null

  function connect(): void {
    if (stopped) return
    onStatus('connecting')
    // one text frame per event with seq > from_seq, per the WS contract in openapi.yaml
    const ws = new WebSocket(`${wsUrl()}/api/v1/ws?from_seq=${last}`, ['tsukuru.v1', `bearer.${token}`])
    socket = ws
    opened = false
    ws.onopen = () => {
      if (stopped) return
      opened = true
      fails = 0
      onStatus('live')
    }
    ws.onmessage = (e) => onFrame(e.data)
    ws.onclose = (e) => onDrop(e.code)
  }

  function onFrame(data: string): void {
    if (stopped) return
    let parsed: unknown
    try {
      parsed = JSON.parse(data)
    } catch {
      return // a frame this client cannot read is dropped, never a reason to close the socket
    }
    if (typeof parsed !== 'object' || parsed === null) return
    const e = parsed as { seq?: unknown; type?: unknown }
    if (typeof e.seq !== 'number' || typeof e.type !== 'string') return
    if (e.seq <= last) return // duplicate or older: the server resends what the client already has
    last = e.seq
    onEvent(parsed as Event)
  }

  // A drop after a live socket is one failure, not the start of a streak: the log is fine, the
  // connection was not. Only failures that never opened accumulate towards a probe.
  // 1008 is the Node's policy close (a revoked device): ask REST now instead of after three failures.
  function onDrop(code: number): void {
    if (stopped) return
    fails = opened ? 1 : fails + 1
    opened = false
    socket = null // dead: nothing left to close or to wait on
    if (code === 1008 || fails % PROBE_AFTER === 0) void runProbe()
    else retry()
  }

  function retry(): void {
    if (stopped) return
    onStatus('reconnecting')
    pending = timer.set(() => {
      pending = undefined
      connect()
    }, backoff(fails, { rnd }))
  }

  // The browser hides the WS status behind an opaque close, so REST is what reveals a rotated token
  // or a log that was reset underneath us. `from` is captured when the probe is issued and never
  // re-read on arrival: a log that advanced while the request was in flight is not a reset.
  async function runProbe(): Promise<void> {
    const from = last
    probing = true
    try {
      const asOf = await probe(from)
      if (stopped) return
      if (asOf < from) {
        last = 0
        onReset()
        connect()
        return
      }
      retry()
    } catch (reason) {
      if (stopped) return
      const code = (reason as ApiError).status
      if (code === 401) {
        // client.ts already cleared the stored token on this 401, so the stream only reports it.
        stopped = true // terminal: a resume signal must not reopen the stream
        onStatus('unauthorized')
        o.onUnauthorized?.()
      } else if (code === 403) {
        // the token is valid, this origin is not: keep it, the UI shows access denied
        stopped = true
        onStatus('denied')
      } else {
        retry()
      }
    } finally {
      probing = false
    }
  }

  // A resume signal (tab visible again, network back, page restored from the bfcache) means the
  // socket may be dead without the browser knowing yet, so skip the wait and reconnect now.
  // Ignored while a socket is still connecting or a probe is in flight, so a burst of signals builds
  // one socket and a probe that resolves to "reset" cannot leave two live ones.
  function nudge(): void {
    if (stopped || probing || (socket && !opened)) return
    if (pending !== undefined) {
      timer.clear(pending)
      pending = undefined
    }
    if (socket) {
      // detached first: a late close from the old socket must never count as a failure
      socket.onopen = socket.onmessage = socket.onclose = null
      socket.close(1000)
      socket = null
    }
    fails = 0
    connect()
  }

  function onSignal(e: globalThis.Event): void {
    if (e.type === 'visibilitychange' && doc.visibilityState !== 'visible') return
    if (e.type === 'pageshow' && !(e as PageTransitionEvent).persisted) return
    nudge()
  }

  function stop(): void {
    stopped = true
    doc.removeEventListener('visibilitychange', onSignal)
    win.removeEventListener('online', onSignal)
    win.removeEventListener('pageshow', onSignal)
    if (pending !== undefined) {
      timer.clear(pending)
      pending = undefined
    }
    socket?.close(1000)
    socket = null
  }

  doc.addEventListener('visibilitychange', onSignal)
  win.addEventListener('online', onSignal)
  win.addEventListener('pageshow', onSignal)
  connect()
  return { stop }
}
