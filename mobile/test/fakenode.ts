// A Node the test steers: what the snapshots say and how prompt/abort are answered. Records every call.
export type Call = { url: string; method: string; headers: Record<string, string>; body?: string };

export const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
// project_id is the provider's stamp and deliberately differs from the Tsukuru project
export const sessionOf = (id: string, title: string, status = "idle", project: string | null = null, provider = "claude") => ({
  id,
  project_id: "provider-stamp",
  directory: "/work/" + id,
  title,
  updated: 1,
  provider,
  status,
  project,
});
export const projectOf = (id: string, name: string, path = "/work") => ({
  id,
  name,
  path,
  created_at: "2026-01-01T00:00:00Z",
  sessions: {},
  waiting: 0,
  busy: 0,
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
    projects: [] as unknown[],
    projectsFailures: 0,
    providers: [{ name: "claude", status: "available" }] as unknown[],
    repo: async (): Promise<Response> => json(200, { git: false }),
    create: async (): Promise<Response> => json(202, { session_id: "s-new" }),
    // when set, the sessions snapshot waits for it
    sessionsGate: null as Promise<void> | null,
    // how many sessions snapshots answer 500 before the real one
    sessionsFailures: 0,
    control: async (): Promise<Response> => new Response(null, { status: 202 }),
    reply: async (): Promise<Response> => json(200, { command_id: "c1", state: "ACKNOWLEDGED" }),
  };
  const fetchImpl = jest.fn(async (url: string, init: RequestInit = {}) => {
    calls.push({ url, method: init.method ?? "GET", headers: (init.headers ?? {}) as Record<string, string>, body: init.body as string });
    if (url.endsWith("/approvals?state=pending")) return json(200, { as_of_seq: 1, approvals: world.approvals });
    if (url.endsWith("/reply")) return world.reply();
    if (/\/projects\/[^/]+\/sessions$/.test(url)) return world.create();
    if (url.endsWith("/repo")) return world.repo();
    if (url.endsWith("/providers")) return json(200, { providers: world.providers });
    if (url.endsWith("/projects")) {
      if (world.projectsFailures > 0) {
        world.projectsFailures--;
        return json(500, { error: { code: "internal", message: "boom" } });
      }
      return json(200, { as_of_seq: 1, projects: world.projects });
    }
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
