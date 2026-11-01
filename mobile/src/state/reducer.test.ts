import { initialState, isReset, needsApprovals, reducer, type State } from "./reducer";
import type { components } from "../api/schema";

type Event = components["schemas"]["Event"];
type Session = components["schemas"]["Session"];
type Approval = components["schemas"]["Approval"];

const ev = (seq: number, type: string, payload: object = {}) => ({ seq, ts: "t", type, payload }) as unknown as Event;
const status = (seq: number, sid: string, type: string) =>
  ev(seq, "provider.session.status", { session_id: sid, raw: { status: { type } } });
const run = (s: State, ...events: Event[]) => reducer(s, { type: "events", events });

describe("events", () => {
  it("appends in order and ignores a seq at or below lastSeq", () => {
    const s = run(initialState, ev(1, "node.prompt"), ev(2, "node.prompt"), ev(2, "node.prompt"), ev(1, "node.prompt"));
    expect(s.events.map((e) => e.seq)).toEqual([1, 2]);
    expect(s.lastSeq).toBe(2);
  });

  it("returns the same state when nothing is new", () => {
    const s = run(initialState, ev(3, "node.prompt"));
    expect(run(s, ev(3, "node.prompt"))).toBe(s);
  });

  it("keeps the newest busy/idle per session and ignores other status types", () => {
    const s = run(initialState, status(1, "a", "busy"), status(2, "a", "idle"), status(3, "a", "retry"), status(4, "b", "busy"));
    expect(s.status).toEqual({ a: { value: "idle", seq: 2 }, b: { value: "busy", seq: 4 } });
  });

  it("tracks a command's latest transition", () => {
    const s = run(
      initialState,
      ev(1, "command.transitioned", { command_id: "c1", state: "queued" }),
      ev(2, "command.transitioned", { command_id: "c1", state: "done", reason: "ok" }),
    );
    expect(s.commands).toEqual({ c1: { state: "done", reason: "ok", seq: 2 } });
  });
});

describe("snapshots", () => {
  const sess = (id: string, st: string) => ({ id, status: st }) as unknown as Session;

  it("a sessions snapshot sets the list and only overrides a status older than as_of_seq", () => {
    const live = run(initialState, status(5, "a", "busy"));
    const s = reducer(live, {
      type: "sessions",
      res: { sessions: [sess("a", "idle"), sess("b", "idle")], as_of_seq: 3 } as never,
    });
    expect(s.sessions.map((x) => x.id)).toEqual(["a", "b"]);
    expect(s.status).toEqual({ a: { value: "busy", seq: 5 }, b: { value: "idle", seq: 3 } });
  });

  it("an approvals snapshot replaces the list unless it is older than the one held", () => {
    const ap = (id: string) => ({ id }) as unknown as Approval;
    const s1 = reducer(initialState, { type: "approvals", res: { approvals: [ap("x")], as_of_seq: 4 } as never });
    expect(s1.approvals).toEqual([ap("x")]);
    expect(reducer(s1, { type: "approvals", res: { approvals: [], as_of_seq: 3 } as never })).toBe(s1);
    expect(reducer(s1, { type: "approvals", res: { approvals: [ap("y")], as_of_seq: 4 } as never }).approvals).toEqual([ap("y")]);
  });

  it("reset returns the initial state", () => {
    expect(reducer(run(initialState, ev(1, "node.prompt")), { type: "reset" })).toBe(initialState);
  });
});

describe("what asks for a fresh approvals snapshot", () => {
  it("only the events that can change the pending list", () => {
    for (const type of ["provider.permission.asked", "provider.permission.replied", "command.transitioned", "node.abort"]) {
      expect(needsApprovals(ev(1, type))).toBe(true);
    }
    for (const type of ["provider.session.status", "provider.session.error", "node.prompt", "node.error"]) {
      expect(needsApprovals(ev(1, type))).toBe(false);
    }
  });

  it("a snapshot behind the log position it was requested at means the log was reset", () => {
    expect(isReset(3, 5)).toBe(true);
    expect(isReset(5, 5)).toBe(false);
    expect(isReset(9, 5)).toBe(false);
  });
});
