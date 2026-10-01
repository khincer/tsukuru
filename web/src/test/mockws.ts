import { vi } from 'vitest'

// A hand-driven WebSocket double: the test decides when the socket opens, which frames arrive and
// how it drops. close() is recorded rather than fired, so a test can tell the client's own close
// apart from a server-side drop (which arrives through remoteClose).
export class MockWebSocket {
  onopen: (() => void) | null = null
  onmessage: ((e: { data: string }) => void) | null = null
  onclose: ((e: { code: number }) => void) | null = null
  onerror: (() => void) | null = null
  readonly closeCodes: number[] = []

  constructor(
    readonly url: string,
    readonly protocols?: string | string[],
  ) {}

  open(): void {
    this.onopen?.()
  }

  message(data: string): void {
    this.onmessage?.({ data })
  }

  // The server (or the network) closed the socket.
  remoteClose(code = 1006): void {
    this.onclose?.({ code })
  }

  close(code?: number): void {
    this.closeCodes.push(code ?? 1000)
  }
}

// Replaces global WebSocket and returns every socket the client constructs, oldest first.
// Undo with vi.unstubAllGlobals().
export function stubWebSocket(): MockWebSocket[] {
  const sockets: MockWebSocket[] = []
  // a function, not an arrow: the client calls `new WebSocket(...)`
  vi.stubGlobal('WebSocket', function (url: string, protocols?: string | string[]) {
    const ws = new MockWebSocket(url, protocols)
    sockets.push(ws)
    return ws
  })
  return sockets
}

// noUncheckedIndexedAccess: the socket the client is currently on is the last one it built.
export const lastSocket = (sockets: MockWebSocket[]): MockWebSocket =>
  sockets[sockets.length - 1] as MockWebSocket

export interface FakeTimer {
  set(fn: () => void, ms: number): number
  clear(id: number): void
  delays: number[]
  fire(id: number): void
  pending(): number
}

// A recorded timer queue, so a reconnect delay is something the test fires, never wall-clock time.
export function stubTimer(): FakeTimer {
  const queue = new Map<number, () => void>()
  const delays: number[] = []
  return {
    delays,
    set(fn, ms) {
      const id = delays.length
      delays.push(ms)
      queue.set(id, fn)
      return id
    },
    clear(id) {
      queue.delete(id)
    },
    fire(id) {
      const fn = queue.get(id)
      queue.delete(id)
      fn?.()
    },
    pending: () => queue.size,
  }
}
