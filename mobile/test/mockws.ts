// A hand-driven WebSocket double: the test decides when it opens, which frames arrive and how it drops.
// close() is recorded rather than fired, so a client-side close differs from a remote drop.
export class MockWebSocket {
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onclose: ((e: { code: number }) => void) | null = null;
  readonly closeCodes: number[] = [];

  constructor(
    readonly url: string,
    readonly protocols?: string | string[],
  ) {}

  open = () => this.onopen?.();
  message = (data: string) => this.onmessage?.({ data });
  remoteClose = (code = 1006) => this.onclose?.({ code });
  close = (code?: number) => void this.closeCodes.push(code ?? 1000);
}

// Replaces the global WebSocket; returns every socket the client builds, oldest first.
export function stubWebSocket(): MockWebSocket[] {
  const sockets: MockWebSocket[] = [];
  // a function, not an arrow: the client calls `new WebSocket(...)`
  (globalThis as { WebSocket: unknown }).WebSocket = function (url: string, protocols?: string | string[]) {
    const ws = new MockWebSocket(url, protocols);
    sockets.push(ws);
    return ws;
  };
  return sockets;
}

// A recorded timer queue: a reconnect delay is something the test fires, never wall-clock time.
export function stubTimer() {
  const queue = new Map<number, () => void>();
  const delays: number[] = [];
  return {
    delays,
    set(fn: () => void, ms: number) {
      delays.push(ms);
      queue.set(delays.length - 1, fn);
      return delays.length - 1;
    },
    clear: (id: number) => void queue.delete(id),
    fire(id: number) {
      const fn = queue.get(id);
      queue.delete(id);
      fn?.();
    },
    pending: () => queue.size,
  };
}

// noUncheckedIndexedAccess-friendly: the last element of a list known to be non-empty.
export const lastOf = <T>(xs: T[]): T => xs[xs.length - 1] as T;
