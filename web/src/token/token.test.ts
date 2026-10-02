import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  clearToken,
  getId,
  getToken,
  isSessionOnly,
  setCredential,
  setToken,
  subscribe,
  takeCodeFromUrl,
  takeTokenFromUrl,
} from './token'

const KEY = 'tsukuru.token'
const CRED = 'tsukuru.credential'

beforeEach(() => {
  sessionStorage.clear()
  localStorage.clear()
  history.replaceState(null, '', '/')
  vi.restoreAllMocks()
})

describe('takeTokenFromUrl', () => {
  it('stores the fragment token and strips it without a new history entry (Stripped)', () => {
    history.replaceState({ k: 1 }, '', '/p?q=1#token=abc')
    const len = history.length

    takeTokenFromUrl()

    expect(sessionStorage.getItem(KEY)).toBe('abc')
    expect(location.hash).toBe('')
    expect(location.href).not.toContain('token')
    expect(history.length).toBe(len)
    expect(location.pathname).toBe('/p')
    expect(location.search).toBe('?q=1')
    expect(history.state).toEqual({ k: 1 })
  })

  it('keeps base64url tokens with - and _ byte-exact', () => {
    history.replaceState(null, '', '/#token=Ab-_9x_-Zz')
    takeTokenFromUrl()
    expect(getToken()).toBe('Ab-_9x_-Zz')
    expect(location.hash).toBe('')
  })

  it('replaces a stale stored token (Replaces stale)', () => {
    sessionStorage.setItem(KEY, 'old')
    history.replaceState(null, '', '/#token=new')
    takeTokenFromUrl()
    expect(getToken()).toBe('new')
  })

  it('strips an empty value and keeps the prior token', () => {
    sessionStorage.setItem(KEY, 'keep')
    history.replaceState(null, '', '/#token=')
    takeTokenFromUrl()
    expect(getToken()).toBe('keep')
    expect(location.hash).toBe('')
  })

  it('strips a whitespace-only value and stores nothing', () => {
    history.replaceState(null, '', '/#token=%20%20')
    takeTokenFromUrl()
    expect(getToken()).toBeNull()
    expect(location.hash).toBe('')
  })

  it('trims percent-encoded surrounding spaces (added)', () => {
    history.replaceState(null, '', '/#token=%20tok%20')
    takeTokenFromUrl()
    expect(getToken()).toBe('tok')
  })

  it('strips a fragment with a malformed escape instead of throwing (added)', () => {
    history.replaceState(null, '', '/#token=%E0%A4%A')
    takeTokenFromUrl()
    expect(location.hash).toBe('')
    expect(getToken()).toBe('%E0%A4%A')
  })

  it('leaves a route fragment untouched (Route preserved)', () => {
    sessionStorage.setItem(KEY, 'keep')
    history.replaceState(null, '', '/#/sessions/s1')
    const spy = vi.spyOn(history, 'replaceState')

    takeTokenFromUrl()

    expect(spy).not.toHaveBeenCalled()
    expect(location.hash).toBe('#/sessions/s1')
    expect(getToken()).toBe('keep')
  })

  it('does nothing when there is no fragment', () => {
    takeTokenFromUrl()
    expect(getToken()).toBeNull()
    expect(location.href).toBe('http://localhost:3000/')
  })
})

describe('token store', () => {
  it('getToken is null when absent and returns the stored value otherwise', () => {
    expect(getToken()).toBeNull()
    sessionStorage.setItem(KEY, 'x')
    expect(getToken()).toBe('x')
  })

  it('setToken trims and stores; returns false on empty and stores nothing', () => {
    expect(setToken('  tok  ')).toBe(true)
    expect(getToken()).toBe('tok')
    expect(setToken('   ')).toBe(false)
    expect(setToken('')).toBe(false)
    expect(getToken()).toBe('tok')
  })

  it('clearToken removes the token and notifies subscribers', () => {
    setToken('tok')
    const fn = vi.fn()
    subscribe(fn)
    clearToken()
    expect(getToken()).toBeNull()
    expect(fn).toHaveBeenCalledTimes(1)
  })

  it('setToken notifies subscribers only when it stores', () => {
    const fn = vi.fn()
    subscribe(fn)
    setToken('')
    expect(fn).not.toHaveBeenCalled()
    setToken('tok')
    expect(fn).toHaveBeenCalledTimes(1)
  })

  it('subscribe returns an unsubscribe', () => {
    const fn = vi.fn()
    const off = subscribe(fn)
    off()
    setToken('tok')
    clearToken()
    expect(fn).not.toHaveBeenCalled()
  })
})

describe('takeCodeFromUrl', () => {
  it('strips #code= via replaceState, returns the code, stores nowhere (W1)', () => {
    history.replaceState({ k: 1 }, '', '/p?q=1#code=C1')
    const len = history.length

    expect(takeCodeFromUrl()).toBe('C1')

    expect(location.hash).toBe('')
    expect(history.length).toBe(len)
    expect(location.pathname).toBe('/p')
    expect(location.search).toBe('?q=1')
    expect(history.state).toEqual({ k: 1 })
    expect(sessionStorage.length + localStorage.length).toBe(0)
    expect(getToken()).toBeNull()
  })

  it('strips an empty code and returns null (W2)', () => {
    history.replaceState(null, '', '/#code=')
    expect(takeCodeFromUrl()).toBeNull()
    expect(location.hash).toBe('')
  })

  it('leaves a route fragment untouched (W3)', () => {
    history.replaceState(null, '', '/#/sessions/s1')
    const spy = vi.spyOn(history, 'replaceState')
    expect(takeCodeFromUrl()).toBeNull()
    expect(spy).not.toHaveBeenCalled()
    expect(location.hash).toBe('#/sessions/s1')
  })

  it('ignores a legacy #token= fragment (W4)', () => {
    history.replaceState(null, '', '/#token=x')
    expect(takeCodeFromUrl()).toBeNull()
    expect(location.hash).toBe('#token=x')
    expect(getToken()).toBeNull()
    expect(sessionStorage.length + localStorage.length).toBe(0)
  })
})

describe('credential store', () => {
  it('setCredential persists {credential,id} in localStorage and survives a reload (W9)', async () => {
    setCredential({ credential: 'K', id: 'd1' })
    expect(JSON.parse(localStorage.getItem(CRED)!)).toEqual({ credential: 'K', id: 'd1' })
    expect(getToken()).toBe('K')
    expect(getId()).toBe('d1')

    vi.resetModules()
    const fresh = await import('./token')
    expect(fresh.getToken()).toBe('K')
    expect(fresh.getId()).toBe('d1')
  })

  it('a pasted token lives only in sessionStorage (W11)', () => {
    setToken('T')
    expect(sessionStorage.getItem(KEY)).toBe('T')
    expect(localStorage.length).toBe(0)
    expect(getId()).toBeNull()
  })

  it('a credential removes the token slot', () => {
    setToken('T')
    setCredential({ credential: 'K', id: 'd1' })
    expect(sessionStorage.getItem(KEY)).toBeNull()
    expect(getToken()).toBe('K')
  })

  it('blocked storage: never throws, memory wins, session-only (W10)', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(isSessionOnly()).toBe(false)
    expect(() => setCredential({ credential: 'K', id: 'd1' })).not.toThrow()
    expect(getToken()).toBe('K')
    expect(getId()).toBe('d1')
    expect(isSessionOnly()).toBe(true)
    expect(() => clearToken()).not.toThrow()
    expect(getToken()).toBeNull()
    expect(isSessionOnly()).toBe(false)
  })

  it('a failed write beats a stale stored credential', () => {
    localStorage.setItem(CRED, JSON.stringify({ credential: 'old', id: 'o' }))
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota')
    })
    setCredential({ credential: 'new', id: 'n' })
    expect(getToken()).toBe('new')
    expect(getId()).toBe('n')
  })

  it('a stored credential wins over a token slot; garbage in the slot is ignored', () => {
    sessionStorage.setItem(KEY, 'T')
    localStorage.setItem(CRED, 'not json')
    expect(getToken()).toBe('T')
    localStorage.setItem(CRED, JSON.stringify({ credential: 'K', id: 'd1' }))
    expect(getToken()).toBe('K')
  })

  it('clearToken wipes memory and both storages and notifies', () => {
    setCredential({ credential: 'K', id: 'd1' })
    sessionStorage.setItem(KEY, 'T')
    const fn = vi.fn()
    subscribe(fn)
    clearToken()
    expect(localStorage.length + sessionStorage.length).toBe(0)
    expect(getToken()).toBeNull()
    expect(getId()).toBeNull()
    expect(fn).toHaveBeenCalledTimes(1)
  })
})
