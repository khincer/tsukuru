import { clearToken, getToken } from '../token/token'
import type { components } from './schema'

type Schemas = components['schemas']
export type SessionsResponse = Schemas['SessionsResponse']
export type ApprovalsResponse = Schemas['ApprovalsResponse']
export type ReplyResponse = Schemas['ReplyResponse']
export type Reply = Schemas['Reply']
export type GitStatus = Schemas['GitStatus']
export type MessagesResponse = Schemas['MessagesResponse']
export type SessionUsage = Schemas['SessionUsage']
export type Usage = Schemas['Usage']
export type Device =Schemas['Device']
export type NodeInfo = Schemas['NodeInfo']
export type NodeConfig = Schemas['NodeConfig']
export type PairingCode = Schemas['PairingCode']
export type ProjectSummary = Schemas['ProjectSummary']
export type ProviderStatus = Schemas['ProviderStatus']
export type RepoSummary = Schemas['RepoSummary']
export type DirsResponse = Schemas['DirsResponse']
export type Suggestion = Schemas['Suggestion']

// status 0 / code 'network' when fetch rejects; a body that is not the error envelope is `http_<status>`.
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

const enc = encodeURIComponent

// Never put the token anywhere but the Authorization header: not the URL, not an error message.
// idempotent: a fresh Idempotency-Key per call, i.e. per user action (a retry after a 502 is a new action).
// A missing crypto.randomUUID throws here, before fetch: no weaker fallback key. The key is header-only.
async function request(
  path: string,
  o: { method?: string; body?: unknown; token?: string; idempotent?: boolean } = {},
): Promise<Response> {
  const token = o.token ?? getToken()
  const headers: Record<string, string> = {}
  if (o.idempotent) headers['Idempotency-Key'] = crypto.randomUUID()
  if (token) headers.Authorization = `Bearer ${token}`
  if (o.body !== undefined) headers['Content-Type'] = 'application/json'
  let res: Response
  try {
    res = await fetch(`/api/v1${path}`, {
      method: o.method ?? 'GET',
      headers,
      body: o.body === undefined ? undefined : JSON.stringify(o.body),
    })
  } catch {
    throw new ApiError(0, 'network', 'cannot reach the Node') // the raw failure text is dropped on purpose
  }
  if (res.ok) return res
  // only the stored token is cleared: sessions(t) verifies a pasted token that was never stored
  if (res.status === 401 && o.token === undefined) clearToken()
  throw await toError(res)
}

async function toError(res: Response): Promise<ApiError> {
  try {
    const { error } = (await res.json()) as Partial<Schemas['Error']>
    if (typeof error?.code === 'string' && typeof error.message === 'string') {
      return new ApiError(res.status, error.code, error.message)
    }
  } catch {
    // not JSON (a proxy or HTML page): fall through to the generic error
  }
  return new ApiError(res.status, `http_${res.status}`, `request failed with status ${res.status}`)
}

async function read<T>(res: Response): Promise<T> {
  try {
    return (await res.json()) as T
  } catch {
    throw new ApiError(res.status, 'bad_body', 'unexpected response body')
  }
}

export const api = {
  sessions: async (token?: string) => read<SessionsResponse>(await request('/sessions', { token })),
  approvals: async () => read<ApprovalsResponse>(await request('/approvals?state=pending')),
  // a read, so no Idempotency-Key; not_git_repo is a 200 answer, not a failure to catch
  gitStatus: async (sid: string) =>
    read<GitStatus>(await request(`/git/status?session_id=${enc(sid)}`)),
  // a read, so no Idempotency-Key. No limit is sent: the Node's default (50) applies.
  messages: async (sid: string) =>
    read<MessagesResponse>(await request(`/sessions/${enc(sid)}/messages`)),
  // a read, so no Idempotency-Key. supported:false is a 200 answer, not a failure to catch.
  usage: async (sid: string) => read<SessionUsage>(await request(`/sessions/${enc(sid)}/usage`)),
  reply: async (pid: string, reply: Reply) =>
    read<ReplyResponse>(await request(`/approvals/${enc(pid)}/reply`, { method: 'POST', body: { reply }, idempotent: true })),
  // 202 and 204 carry no body: it is not read
  prompt: async (sid: string, text: string) => {
    await request(`/sessions/${enc(sid)}/prompt`, { method: 'POST', body: { text }, idempotent: true })
  },
  // the Node decodes a JSON body on abort as well, so send `{}`
  abort: async (sid: string) => {
    await request(`/sessions/${enc(sid)}/abort`, { method: 'POST', body: {}, idempotent: true })
  },
  // token '' = send no Authorization: the code is the credential here, and a 401 must not clear a stored session
  exchange: async (code: string) =>
    read<Schemas['ExchangeResult']>(await request('/auth/exchange', { method: 'POST', body: { code }, token: '' })),
  devices: async () => read<Device[]>(await request('/auth/devices')),
  // a fresh one-time code for a phone; no body and nothing in the URL, the bearer rides the header only
  pairingCode: async () => read<PairingCode>(await request('/auth/pairing-code', { method: 'POST' })),
  node: async () => read<NodeInfo>(await request('/node')),
  // read-only: the Node's configuration comes only from its environment, never from a client
  nodeConfig: async () => read<NodeConfig>(await request('/node/config')),
  // 401/404 mean the device is already gone: the caller wanted it revoked, so that is success.
  // The credential is passed explicitly so a 401 does not clear the store: signOut clears after its message.
  revoke: async (id: string) => {
    try {
      await request(`/auth/devices/${enc(id)}`, { method: 'DELETE', token: getToken() ?? '' })
    } catch (e) {
      if (!(e instanceof ApiError && (e.status === 401 || e.status === 404))) throw e
    }
  },
  // --- projects, providers and folders (spec 2026-11-02 sections 1-4) ---
  // Reads carry no Idempotency-Key. Project edits are not commands (the Node answers them at once,
  // and a second rename or delete is harmless), so only starting a session gets one.
  providers: async () => read<Schemas['ProvidersResponse']>(await request('/providers')),
  projects: async () => read<Schemas['ProjectsResponse']>(await request('/projects')),
  createProject: async (path: string, name?: string) =>
    read<Schemas['Project']>(
      await request('/projects', { method: 'POST', body: name === undefined ? { path } : { path, name } }),
    ),
  renameProject: async (id: string, name: string) =>
    read<Schemas['Project']>(await request(`/projects/${enc(id)}`, { method: 'PATCH', body: { name } })),
  deleteProject: async (id: string) => {
    await request(`/projects/${enc(id)}`, { method: 'DELETE' })
  },
  suggestions: async () => read<Schemas['SuggestionsResponse']>(await request('/projects/suggestions')),
  // The folder rides the query as the API defines it; it is never logged or put anywhere else.
  dirs: async (path?: string) =>
    read<Schemas['DirsResponse']>(await request(path === undefined ? '/fs/dirs' : `/fs/dirs?path=${enc(path)}`)),
  repo: async (id: string) => read<Schemas['RepoSummary']>(await request(`/projects/${enc(id)}/repo`)),
  createSession: async (projectId: string, provider: string, prompt: string) =>
    read<Schemas['CreateSessionResponse']>(
      await request(`/projects/${enc(projectId)}/sessions`, {
        method: 'POST',
        body: { provider, prompt },
        idempotent: true,
      }),
    ),
  // the head of the log as_of_seq, used to detect a reset
  probe: async (from: number) =>
    (await read<Schemas['EventsResponse']>(await request(`/events?from_seq=${from}&limit=1`))).as_of_seq,
}
