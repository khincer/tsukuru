// A Node the test steers: what the snapshots say and how prompt/abort are answered. Records every call.
export type Call = { url: string; method: string; headers: Record<string, string>; body?: string };

export const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
export const sessionOf = (id: string, title: string, status = "idle") => ({
  id,
  project_id: "p",
  directory: "/work/" + id,
  title,
  updated: 1,
  status,
});
export const statusEvent = (seq: number, sid: string, type: "busy" | "idle") =>
  JSON.stringify({
    seq,
    ts: "2026-01-01T00:00:00Z",
    type: "provider.session.status",
    session_id: sid,
    payload: { session_id: sid, raw: { status: { type } } },
  });

export function fakeNode() {
  const calls: Call[] = [];
  const world = {
    sessions: [] as unknown[],
    approvals: [] as unknown[],
    // when set, the sessions snapshot waits for it
    sessionsGate: null as Promise<void> | null,
    // how many sessions snapshots answer 500 before the real one
    sessionsFailures: 0,
    control: async (): Promise<Response> => new Response(null, { status: 202 }),
  };
  const fetchImpl = jest.fn(async (url: string, init: RequestInit = {}) => {
    calls.push({ url, method: init.method ?? "GET", headers: (init.headers ?? {}) as Record<string, string>, body: init.body as string });
    if (url.endsWith("/approvals?state=pending")) return json(200, { as_of_seq: 1, approvals: world.approvals });
    if (url.endsWith("/sessions")) {
      await world.sessionsGate;
      if (world.sessionsFailures > 0) {
        world.sessionsFailures--;
        return json(500, { error: { code: "internal", message: "boom" } });
      }
      return json(200, { as_of_seq: 1, sessions: world.sessions });
    }
    if (url.endsWith("/prompt") || url.endsWith("/abort")) return world.control();
    throw new Error("unexpected " + url);
  });
  const sent = (suffix: string) => calls.filter((c) => c.url.endsWith(suffix));
  return { world, fetchImpl, calls, sent };
}
