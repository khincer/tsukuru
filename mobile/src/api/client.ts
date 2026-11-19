// Ported from web/src/api/client.ts. Differences: an absolute base URL (there is no origin in
// React Native), a credential supplied by the caller, and a uuid generator injected for tests.
import type { components } from "./schema";

type Schemas = components["schemas"];
export type SessionsResponse = Schemas["SessionsResponse"];
export type ApprovalsResponse = Schemas["ApprovalsResponse"];
export type ReplyResponse = Schemas["ReplyResponse"];
export type Reply = Schemas["Reply"];
export type Device = Schemas["Device"];
export type NodeInfo = Schemas["NodeInfo"];
export type ProjectsResponse = Schemas["ProjectsResponse"];
export type ProvidersResponse = Schemas["ProvidersResponse"];
export type RepoSummary = Schemas["RepoSummary"];

// status 0 / code 'network' when fetch rejects; a body that is not the error envelope is `http_<status>`.
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

export type ClientOptions = {
  base: string;
  getToken: () => string | null | Promise<string | null>;
  // the stored credential was refused: the owner clears the store and returns to pairing
  onUnauthorized: () => void | Promise<void>;
  uuid: () => string;
  fetchImpl?: typeof fetch;
};

type Req = { method?: string; body?: unknown; idempotent?: boolean; auth?: boolean; keep?: boolean };

const enc = encodeURIComponent;

export function createClient(o: ClientOptions) {
  const base = o.base.replace(/\/+$/, "");
  const doFetch = o.fetchImpl ?? fetch;

  // The credential goes only in the Authorization header: not the URL, not an error message.
  // idempotent: a fresh Idempotency-Key per call, i.e. per user action; it is header-only.
  async function request(path: string, r: Req = {}): Promise<{ res: Response; token: string | null }> {
    const auth = r.auth ?? true;
    const token = auth ? await o.getToken() : null;
    const headers: Record<string, string> = {};
    if (r.idempotent) headers["Idempotency-Key"] = o.uuid();
    if (token) headers.Authorization = `Bearer ${token}`;
    if (r.body !== undefined) headers["Content-Type"] = "application/json";
    let res: Response;
    try {
      res = await doFetch(`${base}/api/v1${path}`, {
        method: r.method ?? "GET",
        headers,
        body: r.body === undefined ? undefined : JSON.stringify(r.body),
      });
    } catch {
      throw new ApiError(0, "network", "cannot reach the Node"); // the raw failure text is dropped on purpose
    }
    if (res.ok) return { res, token };
    // auth:false calls (exchange) carry no stored credential; keep:true leaves the clearing to the caller
    if (res.status === 401 && auth && !r.keep) await o.onUnauthorized();
    throw await toError(res, token);
  }

  async function toError(res: Response, token: string | null): Promise<ApiError> {
    try {
      const { error } = (await res.json()) as Partial<Schemas["Error"]>;
      if (typeof error?.code === "string" && typeof error.message === "string") {
        const message = token ? error.message.split(token).join("[redacted]") : error.message;
        return new ApiError(res.status, error.code, message);
      }
    } catch {
      // not JSON (a proxy or HTML page): fall through to the generic error
    }
    return new ApiError(res.status, `http_${res.status}`, `request failed with status ${res.status}`);
  }

  async function read<T>(p: Promise<{ res: Response }>): Promise<T> {
    const { res } = await p;
    try {
      return (await res.json()) as T;
    } catch {
      throw new ApiError(res.status, "bad_body", "unexpected response body");
    }
  }

  return {
    sessions: () => read<SessionsResponse>(request("/sessions")),
    approvals: () => read<ApprovalsResponse>(request("/approvals?state=pending")),
    reply: (pid: string, reply: Reply) =>
      read<ReplyResponse>(request(`/approvals/${enc(pid)}/reply`, { method: "POST", body: { reply }, idempotent: true })),
    // 202 and 204 carry no body: it is not read
    prompt: async (sid: string, text: string) => {
      await request(`/sessions/${enc(sid)}/prompt`, { method: "POST", body: { text }, idempotent: true });
    },
    // the Node decodes a JSON body on abort as well, so send `{}`
    abort: async (sid: string) => {
      await request(`/sessions/${enc(sid)}/abort`, { method: "POST", body: {}, idempotent: true });
    },
    // the code is the credential here: no Authorization, and a 401 must not clear a stored session
    exchange: (code: string) =>
      read<Schemas["ExchangeResult"]>(request("/auth/exchange", { method: "POST", body: { code }, auth: false })),
    // the Expo token travels only in this body; the Node answers 204 and never returns it
    putPushToken: async (token: string) => {
      await request("/auth/push-token", { method: "PUT", body: { token } });
    },
    deletePushToken: async () => {
      await request("/auth/push-token", { method: "DELETE" });
    },
    // projects and providers (spec 2026-11-02 sections 1-4): reads carry no Idempotency-Key
    projects: () => read<ProjectsResponse>(request("/projects")),
    providers: () => read<ProvidersResponse>(request("/providers")),
    repo: (id: string) => read<RepoSummary>(request(`/projects/${enc(id)}/repo`)),
    // one Start is one call, so one fresh Idempotency-Key; the Node answers 202 with the new id
    createSession: (projectId: string, provider: string, prompt: string) =>
      read<Schemas["CreateSessionResponse"]>(
        request(`/projects/${enc(projectId)}/sessions`, { method: "POST", body: { provider, prompt }, idempotent: true }),
      ),
    devices: () => read<Device[]>(request("/auth/devices")),
    node: () => read<NodeInfo>(request("/node")),
    // the log head: what the stream asks after repeated failures to learn of a revoked credential or a reset log
    probe: async (from: number) =>
      (await read<Schemas["EventsResponse"]>(request(`/events?from_seq=${from}&limit=1`))).as_of_seq,
    // 401/404 mean the device is already gone: the caller wanted it revoked, so that is success.
    // The caller clears the store after sign-out, so a 401 here must not do it first.
    revoke: async (id: string) => {
      try {
        await request(`/auth/devices/${enc(id)}`, { method: "DELETE", keep: true });
      } catch (e) {
        if (!(e instanceof ApiError && (e.status === 401 || e.status === 404))) throw e;
      }
    },
  };
}

export type Client = ReturnType<typeof createClient>;
