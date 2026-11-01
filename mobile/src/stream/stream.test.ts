import { ApiError } from "../api/client";
import type { components } from "../api/schema";
import { lastOf, stubTimer, stubWebSocket } from "../../test/mockws";
import { backoff, openStream, wsUrl, type StreamOptions, type StreamStatus } from "./stream";

type Event = components["schemas"]["Event"];
type H = ReturnType<typeof harness>;

const T = "tok-SECRET_123";
const BASE = "https://node.example";
const frame = (seq: number) => JSON.stringify({ seq, ts: "t", type: "node.prompt", payload: {} });
const seqsTo = (n: number) => Array.from({ length: n }, (_, i) => i + 1);

// Everything the stream is handed is injected: socket, timer, jitter, resume signals.
function harness(o: Partial<StreamOptions> = {}) {
  const sockets = stubWebSocket();
  const timer = stubTimer();
  const events: Event[] = [];
  const statuses: StreamStatus[] = [];
  const calls = { onReset: 0, onUnauthorized: 0, resume: [] as (() => void)[], unsub: 0 };
  const stream = openStream({
    base: BASE,
    token: T,
    from: 0,
    rnd: () => 1,
    timer,
    signals: { subscribe: (fn) => (calls.resume.push(fn), () => void calls.unsub++) },
    onEvent: (e) => events.push(e),
    onStatus: (s) => statuses.push(s),
    onReset: () => void calls.onReset++,
    onUnauthorized: () => void calls.onUnauthorized++,
    probe: async () => 0,
    ...o,
  });
  const ws = () => lastOf(sockets);
  return { sockets, timer, events, statuses, calls, stream, ws, seqs: () => events.map((e) => e.seq) };
}

const fail = (h: H) => h.ws().remoteClose(1006);
const drop = (h: H) => (fail(h), h.timer.fire(h.timer.delays.length - 1));
const settled = () => new Promise((r) => setTimeout(r, 0));
const tripProbe = (h: H) => (drop(h), drop(h), fail(h));

function deferredProbe() {
  const calls: number[] = [];
  let ok!: (v: number) => void;
  const promise = new Promise<number>((res) => (ok = res));
  return { calls, ok, probe: (from: number) => (calls.push(from), promise) };
}

describe("handshake", () => {
  it("offers tsukuru.v1 and bearer.<token>, with the token in neither the URL nor anywhere else", () => {
    const h = harness({ from: 7 });
    expect(h.ws().url).toBe("wss://node.example/api/v1/ws?from_seq=7");
    expect(h.ws().protocols).toEqual(["tsukuru.v1", `bearer.${T}`]);
    expect(h.ws().url).not.toContain(T);
  });

  it("wsUrl maps https to wss, http to ws and drops trailing slashes", () => {
    expect(wsUrl("https://h:1/")).toBe("wss://h:1");
    expect(wsUrl("http://h:1")).toBe("ws://h:1");
  });
});

describe("frames", () => {
  it("drops duplicates and older events on resume: 1..5 then 4..7 is 1..7 once", () => {
    const h = harness();
    h.ws().open();
    for (const seq of [1, 2, 3, 4, 5]) h.ws().message(frame(seq));
    drop(h);
    h.ws().open();
    for (const seq of [4, 5, 6, 7]) h.ws().message(frame(seq));
    expect(h.seqs()).toEqual([1, 2, 3, 4, 5, 6, 7]);
    expect(h.sockets[1].url).toBe("wss://node.example/api/v1/ws?from_seq=5");
  });

  it("drops unreadable frames and keeps the socket for the next valid one", () => {
    const h = harness();
    h.ws().open();
    for (const bad of ["not json", '{"type":"x"}', '{"seq":"3","type":"x"}', '{"seq":4}', "[1,2]", "null"]) h.ws().message(bad);
    h.ws().message(frame(1));
    expect(h.seqs()).toEqual([1]);
    expect(h.ws().closeCodes).toEqual([]);
  });
});

describe("backoff", () => {
  it("doubles with full jitter up to the cap", () => {
    expect([1, 2, 3, 4].map((n) => backoff(n, { rnd: () => 1 }))).toEqual([1000, 2000, 4000, 8000]);
    expect(backoff(10, { rnd: () => 1 })).toBe(30000);
    expect(backoff(3, { rnd: () => 0.5 })).toBe(2000);
    expect(backoff(10, { rnd: () => 0 })).toBe(0);
  });

  it("a live socket resets the delay to the base", () => {
    const h = harness();
    drop(h);
    drop(h);
    expect(h.timer.delays).toEqual([1000, 2000]);
    h.ws().open();
    drop(h);
    expect(h.timer.delays).toEqual([1000, 2000, 1000]);
    expect(h.statuses.slice(0, 3)).toEqual(["connecting", "reconnecting", "connecting"]);
  });

  it("uses the real timer by default", () => {
    jest.useFakeTimers();
    try {
      const h = harness({ timer: undefined });
      fail(h);
      expect(h.sockets).toHaveLength(1);
      jest.advanceTimersByTime(1000);
      expect(h.sockets).toHaveLength(2);
    } finally {
      jest.useRealTimers();
    }
  });
});

describe("the probe", () => {
  it("asks REST after three failures that never opened, from the last seq, and keeps backing off", async () => {
    const p = deferredProbe();
    const h = harness({ probe: p.probe });
    tripProbe(h);
    expect(p.calls).toEqual([0]);
    expect(h.timer.pending()).toBe(0);
    p.ok(500);
    await settled();
    expect(h.statuses.at(-1)).toBe("reconnecting");
    expect(h.timer.delays).toEqual([1000, 2000, 4000]);
  });

  it("a 1008 policy close probes at once", () => {
    const p = deferredProbe();
    const h = harness({ probe: p.probe });
    h.ws().open();
    h.ws().remoteClose(1008);
    expect(p.calls).toEqual([0]);
  });

  it("401 is terminal: unauthorized, no new socket, no timer, and a resume signal reopens nothing", async () => {
    const h = harness({ probe: () => Promise.reject(new ApiError(401, "unauthorized", "no")) });
    tripProbe(h);
    const built = h.sockets.length;
    await settled();
    expect(h.statuses.at(-1)).toBe("unauthorized");
    expect(h.calls.onUnauthorized).toBe(1);
    h.calls.resume[0]();
    expect(h.sockets).toHaveLength(built);
    expect(h.timer.pending()).toBe(0);
  });

  it("403 is terminal as denied and does not report an unauthorized credential", async () => {
    const h = harness({ probe: () => Promise.reject(new ApiError(403, "host_forbidden", "no")) });
    tripProbe(h);
    const built = h.sockets.length;
    await settled();
    expect(h.statuses.at(-1)).toBe("denied");
    expect(h.calls.onUnauthorized).toBe(0);
    expect(h.sockets).toHaveLength(built);
  });

  it("a network failure of the probe keeps backing off", async () => {
    const h = harness({ probe: () => Promise.reject(new ApiError(0, "network", "x")) });
    tripProbe(h);
    await settled();
    expect(h.statuses.at(-1)).toBe("reconnecting");
    expect(h.calls.onUnauthorized).toBe(0);
  });

  it("a head behind the last seq is a reset: rewind, report, reconnect from 0 now", async () => {
    const p = deferredProbe();
    const h = harness({ probe: p.probe });
    h.ws().open();
    for (const seq of seqsTo(20)) h.ws().message(frame(seq));
    tripProbe(h);
    expect(p.calls).toEqual([20]);
    p.ok(3);
    await settled();
    expect(h.calls.onReset).toBe(1);
    expect(h.ws().url).toBe("wss://node.example/api/v1/ws?from_seq=0");
    h.ws().open();
    h.ws().message(frame(1));
    expect(h.seqs()).toEqual([...seqsTo(20), 1]);
  });

  it("does not read a reset into a log that advanced while the probe was in flight", async () => {
    const p = deferredProbe();
    const h = harness({ probe: p.probe });
    h.ws().open();
    for (const seq of seqsTo(20)) h.ws().message(frame(seq));
    tripProbe(h);
    h.ws().message(frame(21));
    p.ok(20);
    await settled();
    expect(h.calls.onReset).toBe(0);
    expect(h.statuses.at(-1)).toBe("reconnecting");
  });
});

describe("resume signals", () => {
  it("skip the wait: cancel the pending retry and reconnect now with the delay reset", () => {
    const h = harness();
    drop(h);
    fail(h);
    expect(h.timer.pending()).toBe(1);
    h.calls.resume[0]();
    expect(h.timer.pending()).toBe(0);
    expect(h.sockets).toHaveLength(3);
    fail(h);
    expect(h.timer.delays.at(-1)).toBe(1000);
  });

  it("replace a live socket, detaching the old one so its late close counts for nothing", () => {
    const h = harness();
    h.ws().open();
    const old = h.ws();
    h.calls.resume[0]();
    expect(old.closeCodes).toEqual([1000]);
    expect(h.sockets).toHaveLength(2);
    old.remoteClose(1006);
    expect(h.timer.pending()).toBe(0);
  });

  it("are ignored while a socket is still connecting", () => {
    const h = harness();
    h.calls.resume[0]();
    expect(h.sockets).toHaveLength(1);
  });
});

describe("stop", () => {
  it("cancels the retry, closes an open socket with 1000, unsubscribes and ignores late callbacks", () => {
    const h = harness();
    h.ws().open();
    fail(h);
    expect(h.timer.pending()).toBe(1);
    h.stream.stop();
    expect(h.timer.pending()).toBe(0);
    expect(h.calls.unsub).toBe(1);
    h.ws().message(frame(99));
    expect(h.events).toEqual([]);

    const open = harness();
    open.ws().open();
    open.stream.stop();
    expect(open.ws().closeCodes).toEqual([1000]);
  });
});
