import { ApiError, createClient } from "./client";

const T = "tok-SECRET_123";
const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const empty = (status: number) => new Response(null, { status });

type Call = { url: string; method: string; headers: Headers; body: string };

// A fetch stub that replays the queued answers (an Error rejects) and records each call.
function stub(...answers: (Response | Error)[]) {
  const calls: Call[] = [];
  const fetchImpl = (async (url: string, init: RequestInit = {}) => {
    calls.push({
      url,
      method: init.method ?? "GET",
      headers: new Headers(init.headers),
      body: (init.body as string | undefined) ?? "",
    });
    const a = answers.shift();
    if (!a) throw new Error("unexpected extra request");
    if (a instanceof Error) throw a;
    return a;
  }) as unknown as typeof fetch;
  return { calls, fetchImpl };
}

function make(...answers: (Response | Error)[]) {
  const s = stub(...answers);
  const onUnauthorized = jest.fn();
  let n = 0;
  const client = createClient({
    base: "https://node.example/",
    getToken: async () => T,
    onUnauthorized,
    uuid: () => `uuid-${++n}`,
    fetchImpl: s.fetchImpl,
  });
  return { ...s, client, onUnauthorized };
}

const caught = (p: Promise<unknown>) =>
  p.then(
    () => {
      throw new Error("expected a rejection");
    },
    (e: unknown) => e as ApiError,
  );

describe("requests", () => {
  it("sends Bearer on every call to an absolute URL, the credential nowhere else", async () => {
    const { calls, client } = make(
      json(200, { as_of_seq: 1, sessions: [] }),
      json(200, { command_id: "c1", state: "ACKNOWLEDGED" }),
      empty(202),
      empty(204),
    );
    await client.sessions();
    await client.reply("p 1", "once");
    await client.prompt("s1", "hi");
    await client.abort("s1");
    expect(calls.map((c) => [c.method, c.url])).toEqual([
      ["GET", "https://node.example/api/v1/sessions"],
      ["POST", "https://node.example/api/v1/approvals/p%201/reply"],
      ["POST", "https://node.example/api/v1/sessions/s1/prompt"],
      ["POST", "https://node.example/api/v1/sessions/s1/abort"],
    ]);
    for (const c of calls) {
      expect(c.headers.get("Authorization")).toBe(`Bearer ${T}`);
      expect(c.url).not.toContain(T);
      expect(c.body).not.toContain(T);
      expect([...c.headers.values()].filter((v) => v.includes(T))).toHaveLength(1);
    }
    expect(JSON.parse(calls[1].body)).toEqual({ reply: "once" });
    expect(JSON.parse(calls[2].body)).toEqual({ text: "hi" });
    expect(calls[3].body).toBe("{}");
  });

  it("sends a fresh Idempotency-Key on reply, prompt and abort only", async () => {
    const { calls, client } = make(
      json(200, { as_of_seq: 1, approvals: [] }),
      json(200, { command_id: "c1", state: "ACKNOWLEDGED" }),
      empty(202),
      empty(204),
    );
    await client.approvals();
    await client.reply("p1", "once");
    await client.prompt("s1", "hi");
    await client.abort("s1");
    expect(calls.map((c) => c.headers.get("Idempotency-Key"))).toEqual([null, "uuid-1", "uuid-2", "uuid-3"]);
  });

  it("sends no Authorization on exchange and does not clear on its 401", async () => {
    const { calls, client, onUnauthorized } = make(json(401, { error: { code: "unauthorized", message: "bad" } }));
    const e = await caught(client.exchange("CODE-1"));
    expect(e.status).toBe(401);
    expect(calls[0].headers.has("Authorization")).toBe(false);
    expect(JSON.parse(calls[0].body)).toEqual({ code: "CODE-1" });
    expect(onUnauthorized).not.toHaveBeenCalled();
  });
});

describe("errors", () => {
  it("maps the Node error envelope", async () => {
    const { client } = make(json(409, { error: { code: "conflict", message: "already resolved" } }));
    const e = await caught(client.reply("p1", "once"));
    expect(e).toBeInstanceOf(ApiError);
    expect([e.status, e.code, e.message]).toEqual([409, "conflict", "already resolved"]);
  });

  it("maps a body that is not the envelope to http_<status>", async () => {
    const { client } = make(new Response("<html>bad gateway</html>", { status: 502 }), json(500, { nope: 1 }));
    expect(await caught(client.sessions())).toMatchObject({ status: 502, code: "http_502" });
    expect(await caught(client.sessions())).toMatchObject({ status: 500, code: "http_500" });
  });

  it("maps a rejected fetch to network without its text", async () => {
    const { client } = make(new Error(`connect failed for Bearer ${T}`));
    const e = await caught(client.sessions());
    expect([e.status, e.code]).toEqual([0, "network"]);
    expect(e.message).not.toContain(T);
  });

  it("maps an unreadable success body to bad_body", async () => {
    const { client } = make(new Response("not json", { status: 200 }));
    expect(await caught(client.sessions())).toMatchObject({ code: "bad_body" });
  });

  it("redacts the credential if the Node echoes it in an error message", async () => {
    const { client } = make(json(400, { error: { code: "bad_request", message: `bad token ${T}` } }));
    const e = await caught(client.sessions());
    expect(e.message).not.toContain(T);
    expect(e.message).toContain("[redacted]");
  });

  it("keeps the credential out of every error and URL across failure shapes", async () => {
    const { calls, client } = make(
      json(500, { error: { code: "x", message: "boom" } }),
      new Response(T, { status: 503 }),
      new Error(T),
    );
    const errs = [await caught(client.sessions()), await caught(client.node()), await caught(client.devices())];
    for (const e of errs) expect(`${e.name} ${e.message} ${e.code} ${e.stack ?? ""}`).not.toContain(T);
    for (const c of calls) expect(c.url).not.toContain(T);
  });
});

describe("401", () => {
  it("clears the store through onUnauthorized when the stored credential is refused", async () => {
    const { client, onUnauthorized } = make(json(401, { error: { code: "unauthorized", message: "no" } }));
    expect(await caught(client.sessions())).toMatchObject({ status: 401 });
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });

  it("revoke treats 401 and 404 as success and does not clear", async () => {
    const { calls, client, onUnauthorized } = make(empty(401), empty(404), empty(204));
    await client.revoke("dev 1");
    await client.revoke("dev 1");
    await client.revoke("dev 1");
    expect(calls[0]).toMatchObject({ method: "DELETE", url: "https://node.example/api/v1/auth/devices/dev%201" });
    expect(onUnauthorized).not.toHaveBeenCalled();
  });

  it("revoke still fails on other statuses", async () => {
    const { client } = make(json(500, { error: { code: "internal", message: "x" } }));
    expect(await caught(client.revoke("d1"))).toMatchObject({ status: 500 });
  });
});

describe("probe", () => {
  it("reads the log head with one event, authenticated, and a 401 clears through onUnauthorized", async () => {
    const { calls, client, onUnauthorized } = make(json(200, { events: [], as_of_seq: 42 }), empty(401));
    expect(await client.probe(7)).toBe(42);
    expect(calls[0].url).toBe("https://node.example/api/v1/events?from_seq=7&limit=1");
    expect(calls[0].headers.get("Authorization")).toBe(`Bearer ${T}`);
    expect(await caught(client.probe(7))).toMatchObject({ status: 401 });
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });
});

describe("push token", () => {
  const PUSH = "ExponentPushToken[SENTINEL-PUSH]";

  it("sends the token only in the PUT body, authenticated, and DELETE carries none", async () => {
    const { calls, client } = make(empty(204), empty(204));
    await client.putPushToken(PUSH);
    await client.deletePushToken();
    expect(calls[0]).toMatchObject({ url: "https://node.example/api/v1/auth/push-token", method: "PUT", body: JSON.stringify({ token: PUSH }) });
    expect(calls[0].headers.get("Authorization")).toBe(`Bearer ${T}`);
    expect(calls[1]).toMatchObject({ url: "https://node.example/api/v1/auth/push-token", method: "DELETE", body: "" });
  });

  it("raises an error that does not carry the token when the Node refuses it", async () => {
    const { client } = make(json(400, { error: { code: "bad_request", message: "bad" } }));
    const err = await caught(client.putPushToken(PUSH));
    expect(err).toMatchObject({ status: 400 });
    expect(String((err as Error).message) + String((err as Error).stack)).not.toContain(PUSH);
  });
});

describe("projects, providers and new sessions", () => {
  it("reads projects, providers and a repository summary without an Idempotency-Key", async () => {
    const { calls, client } = make(
      json(200, { as_of_seq: 3, projects: [] }),
      json(200, { providers: [{ name: "claude", status: "available" }] }),
      json(200, { git: false }),
    );
    expect(await client.projects()).toEqual({ as_of_seq: 3, projects: [] });
    expect((await client.providers()).providers[0]!.name).toBe("claude");
    expect(await client.repo("p 1")).toEqual({ git: false });
    expect(calls.map((c) => [c.method, c.url])).toEqual([
      ["GET", "https://node.example/api/v1/projects"],
      ["GET", "https://node.example/api/v1/providers"],
      ["GET", "https://node.example/api/v1/projects/p%201/repo"],
    ]);
    for (const c of calls) {
      expect(c.headers.get("Idempotency-Key")).toBeNull();
      expect(c.headers.get("Authorization")).toBe(`Bearer ${T}`);
    }
  });

  it("creates a session with one fresh Idempotency-Key per call and returns its id", async () => {
    const { calls, client } = make(json(202, { session_id: "s9" }), json(202, { session_id: "s10" }));
    expect(await client.createSession("p1", "claude", "fix the tests")).toEqual({ session_id: "s9" });
    await client.createSession("p1", "claude", "again");
    expect(calls[0]!.method).toBe("POST");
    expect(calls[0]!.url).toBe("https://node.example/api/v1/projects/p1/sessions");
    expect(JSON.parse(calls[0]!.body)).toEqual({ provider: "claude", prompt: "fix the tests" });
    expect(calls[0]!.headers.get("Idempotency-Key")).toBe("uuid-1");
    expect(calls[1]!.headers.get("Idempotency-Key")).toBe("uuid-2");
  });

  it("surfaces the error code of a refused start", async () => {
    const { client } = make(json(503, { error: { code: "provider_unavailable", message: "x" } }));
    const e = await caught(client.createSession("p1", "opencode", "hi"));
    expect(e.code).toBe("provider_unavailable");
    expect(e.status).toBe(503);
  });
});
