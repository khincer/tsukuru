const KEY = 'tsukuru.token'
const CRED = 'tsukuru.credential'
const CODE = '#code='
const listeners = new Set<() => void>()

type Held = { value: string; id: string | null }

// Set only when a storage write failed: it then outranks anything storage still holds.
let memory: Held | null = null

const notify = () => listeners.forEach((fn) => fn())

// Every storage access can throw (blocked, quota, private mode): never let it escape.
function attempt<T>(fn: () => T): T | null {
  try {
    return fn()
  } catch {
    return null
  }
}

function read(): Held | null {
  if (memory) return memory
  const raw = attempt(() => localStorage.getItem(CRED))
  if (raw) {
    try {
      const c = JSON.parse(raw) as { credential?: unknown; id?: unknown }
      if (typeof c.credential === 'string' && c.credential && typeof c.id === 'string') {
        return { value: c.credential, id: c.id }
      }
    } catch {
      // unreadable slot: fall through to the token slot
    }
  }
  const t = attempt(() => sessionStorage.getItem(KEY))
  return t ? { value: t, id: null } : null
}

export const getToken = (): string | null => read()?.value ?? null
export const getId = (): string | null => read()?.id ?? null
export const isSessionOnly = (): boolean => memory !== null

// Device credential from a code exchange: localStorage, replacing any pasted token. A STORAGE failure
// never throws — the credential then lives in memory for this page only. A credential the Node did not
// fully hand back is a different thing and does throw: storing the gap would write a record that read()
// rejects, which reads back as signed out with no error anywhere. The message carries no response data.
export function setCredential(c: { credential: string; id: string }): void {
  if (!c.credential || !c.id) throw new Error('the Node returned no credential')
  memory = null
  const ok =
    attempt(() => {
      localStorage.setItem(CRED, JSON.stringify(c))
      return true
    }) === true
  attempt(() => sessionStorage.removeItem(KEY))
  if (!ok) memory = { value: c.credential, id: c.id }
  notify()
}

// A pasted TSUKURU_TOKEN: per-tab sessionStorage only, never localStorage.
// Returns false (and stores nothing) for an empty or whitespace-only value.
export function setToken(t: string): boolean {
  const v = t.trim()
  if (!v) return false
  memory = null
  const ok =
    attempt(() => {
      sessionStorage.setItem(KEY, v)
      return true
    }) === true
  if (!ok) memory = { value: v, id: null }
  notify()
  return true
}

export function clearToken(): void {
  memory = null
  attempt(() => localStorage.removeItem(CRED))
  attempt(() => sessionStorage.removeItem(KEY))
  notify()
}

export function subscribe(fn: () => void): () => void {
  listeners.add(fn)
  return () => void listeners.delete(fn)
}

// Browsers percent-encode spaces in a fragment; a base64url token is unaffected by decoding.
// A malformed escape falls back to the raw value (it is still stripped and the server rejects it).
function decode(v: string): string {
  try {
    return decodeURIComponent(v)
  } catch {
    return v
  }
}

// Reads a `#code=` fragment and strips it synchronously (no new history entry, history.state kept);
// the code is stored nowhere. Any other fragment (a route, a legacy `#token=`) is left untouched.
export function takeCodeFromUrl(): string | null {
  if (!location.hash.startsWith(CODE)) return null
  const code = decode(location.hash.slice(CODE.length)).trim()
  history.replaceState(history.state, '', location.pathname + location.search)
  return code || null
}
