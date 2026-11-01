// Ported from web/src/stream/stream.ts. Differences: an absolute base URL, and resume signals come from
// an injected source (React Native AppState and NetInfo, see signals.ts) instead of document/window.
import { ApiError } from "../api/client";
import type { components } from "../api/schema";

type Event = components["schemas"]["Event"];

// 'stopped' is part of the union for a consumer that renders the status; stop() itself is silent.
export type StreamStatus = "connecting" | "live" | "reconnecting" | "unauthorized" | "denied" | "stopped";

// Consecutive failures that never opened before the REST log is asked what it has.
export const PROBE_AFTER = 3;

export type Signals = { subscribe(onResume: () => void): () => void };

export interface StreamOptions {
  base: string;
  token: string;
  from: number;
  onEvent(e: Event): void;
  onStatus(s: StreamStatus): void;
  onReset(): void;
  onUnauthorized?(): void;
  // the REST log's head: how a rotated credential or a reset log shows through an opaque socket close
  probe(from: number): Promise<number>;
  signals: Signals;
  rnd?: () => number;
  timer?: { set: (fn: () => void, ms: number) => number; clear: (id: number) => void };
}

// Exponential backoff with full jitter: the bound doubles per consecutive failure and rnd() picks a
// point in 0..bound, so two phones that come back together do not retry in lockstep.
export function backoff(n: number, o: { base?: number; cap?: number; rnd?: () => number } = {}): number {
  const { base = 1000, cap = 30000, rnd = Math.random } = o;
  return rnd() * Math.min(cap, base * 2 ** (n - 1));
}

// The Node's base URL as a WebSocket origin: https is wss, http is ws.
export function wsUrl(base: string): string {
  return base.replace(/\/+$/, "").replace(/^http/i, "ws");
}

// One WebSocket to the whole log, resumed from the last seq seen. The token rides in a subprotocol
// and nowhere else: never the query string, never a header, never a log line.
export function openStream(o: StreamOptions): { stop(): void } {
  const { token, onEvent, onStatus, onReset, probe } = o;
  const rnd = o.rnd ?? Math.random;
  const timer = o.timer ?? { set: (fn, ms) => setTimeout(fn, ms) as unknown as number, clear: (id) => clearTimeout(id) };

  let last = o.from;
  let fails = 0;
  let opened = false;
  let stopped = false;
  let probing = false;
  let pending: number | undefined;
  let socket: WebSocket | null = null;

  function connect(): void {
    if (stopped) return;
    onStatus("connecting");
    // one text frame per event with seq > from_seq, per the WS contract in openapi.yaml
    const ws = new WebSocket(`${wsUrl(o.base)}/api/v1/ws?from_seq=${last}`, ["tsukuru.v1", `bearer.${token}`]);
    socket = ws;
    opened = false;
    ws.onopen = () => {
      if (stopped) return;
      opened = true;
      fails = 0;
      onStatus("live");
    };
    ws.onmessage = (e) => onFrame(String(e.data));
    ws.onclose = (e) => onDrop(e.code);
  }

  function onFrame(data: string): void {
    if (stopped) return;
    let parsed: unknown;
    try {
      parsed = JSON.parse(data);
    } catch {
      return; // a frame this client cannot read is dropped, never a reason to close the socket
    }
    if (typeof parsed !== "object" || parsed === null) return;
    const e = parsed as { seq?: unknown; type?: unknown };
    if (typeof e.seq !== "number" || typeof e.type !== "string") return;
    if (e.seq <= last) return; // duplicate or older: the server resends what the client already has
    last = e.seq;
    onEvent(parsed as Event);
  }

  // A drop after a live socket is one failure, not a streak. 1008 is the Node's policy close (a
  // revoked device): ask REST now instead of after three failures.
  function onDrop(code: number): void {
    if (stopped) return;
    fails = opened ? 1 : fails + 1;
    opened = false;
    socket = null;
    if (code === 1008 || fails % PROBE_AFTER === 0) void runProbe();
    else retry();
  }

  function retry(): void {
    if (stopped) return;
    onStatus("reconnecting");
    pending = timer.set(() => {
      pending = undefined;
      connect();
    }, backoff(fails, { rnd }));
  }

  // `from` is captured when the probe is issued and never re-read on arrival: a log that advanced
  // while the request was in flight is not a reset.
  async function runProbe(): Promise<void> {
    const from = last;
    probing = true;
    try {
      const asOf = await probe(from);
      if (stopped) return;
      if (asOf < from) {
        last = 0;
        onReset();
        connect();
        return;
      }
      retry();
    } catch (reason) {
      if (stopped) return;
      const code = reason instanceof ApiError ? reason.status : 0;
      if (code === 401) {
        stopped = true; // terminal: a resume signal must not reopen the stream
        onStatus("unauthorized");
        o.onUnauthorized?.();
      } else if (code === 403) {
        stopped = true; // the credential is valid, this origin is not: the UI shows access denied
        onStatus("denied");
      } else {
        retry();
      }
    } finally {
      probing = false;
    }
  }

  // Back in the foreground or back online: the socket may be dead without the OS saying so, so skip
  // the wait and reconnect now. Ignored while connecting or probing, so a burst builds one socket.
  function nudge(): void {
    if (stopped || probing || (socket && !opened)) return;
    if (pending !== undefined) {
      timer.clear(pending);
      pending = undefined;
    }
    if (socket) {
      // detached first: a late close from the old socket must never count as a failure
      socket.onopen = socket.onmessage = socket.onclose = null;
      socket.close(1000);
      socket = null;
    }
    fails = 0;
    connect();
  }

  const unsubscribe = o.signals.subscribe(nudge);

  function stop(): void {
    stopped = true;
    unsubscribe();
    if (pending !== undefined) {
      timer.clear(pending);
      pending = undefined;
    }
    socket?.close(1000);
    socket = null;
  }

  connect();
  return { stop };
}
