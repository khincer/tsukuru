const KEY = 'tsukuru.token'
const PREFIX = '#token='
const listeners = new Set<() => void>()

const notify = () => listeners.forEach((fn) => fn())

export function getToken(): string | null {
  return sessionStorage.getItem(KEY)
}

// Returns false (and stores nothing) for an empty or whitespace-only value.
export function setToken(t: string): boolean {
  const v = t.trim()
  if (!v) return false
  sessionStorage.setItem(KEY, v)
  notify()
  return true
}

export function clearToken(): void {
  sessionStorage.removeItem(KEY)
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

// A `#token=` fragment is stored (replacing any stale token) and always stripped from the
// URL without adding a history entry. Any other fragment (a route) is left untouched.
export function takeTokenFromUrl(): void {
  if (!location.hash.startsWith(PREFIX)) return
  setToken(decode(location.hash.slice(PREFIX.length)))
  history.replaceState(history.state, '', location.pathname + location.search)
}
