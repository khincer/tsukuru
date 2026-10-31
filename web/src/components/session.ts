import { api, ApiError } from '../api/client'
import { clearToken, getId, getToken, setCredential, setToken } from '../token/token'
import { errorText } from './ui'

// Notices carry no request data: a code, credential or token is never interpolated into a sentence.
export const LINK_USED = 'That pairing link was already used or is invalid.'
export const REJECTED = 'Rejected: not a valid pairing code or token for this Node.'
export const RESTARTED =
  'This session is no longer valid: it was revoked or the Node was reset. Open a pairing link or paste a code.'
export const NOT_REVOKED = 'Signed out here, but the Node could not revoke this device.'
export const SESSION_ONLY = 'This browser blocked storage: you will be signed out on reload.'

const is401 = (e: unknown) => e instanceof ApiError && e.status === 401

// null = paired, else a notice. A failed exchange never touches storage, so a working session survives.
async function exchange(code: string): Promise<string | null> {
  try {
    const { credential, id } = await api.exchange(code)
    setCredential({ credential, id })
    return null
  } catch (e) {
    return is401(e) ? LINK_USED : errorText(e)
  }
}

export const pair = exchange

// A window that already holds a login must not add a device each time a pair link is opened (the
// desktop shell opens one on every launch). One side-effect-free authenticated read says whether the
// held login still works: 2xx drops the code. Anything else (401, an outage, a 5xx) exchanges it as
// before, so a failed probe can cost one extra device but never leaves the user unpaired. A 401 also
// clears the dead credential (client.ts), and a failed exchange still keeps whatever login is held.
export async function pairUnlessHeld(code: string): Promise<string | null> {
  if (getToken() !== null) {
    try {
      await api.sessions()
      return null
    } catch {
      // not proven good: fall through and use the code
    }
  }
  return exchange(code)
}

// A pasted link only exchanges. A bare value that the exchange 401s may be a TSUKURU_TOKEN: verify it with one call.
export async function connect(input: string): Promise<string | null> {
  const raw = input.trim()
  const link = /#code=([^&\s]*)/.exec(raw)
  const msg = await exchange(link ? (link[1] ?? '') : raw)
  if (msg !== LINK_USED || link) return msg
  try {
    await api.sessions(raw)
  } catch (e) {
    return is401(e) ? REJECTED : errorText(e)
  }
  setToken(raw)
  return null
}

// Revoke our own device, report, then clear: clearToken re-renders at once, so the message goes first.
export async function signOut(setMsg: (m: string) => void): Promise<void> {
  const id = getId()
  let notice = ''
  if (id) {
    try {
      await api.revoke(id)
    } catch {
      notice = NOT_REVOKED
    }
  }
  setMsg(notice)
  clearToken()
}
