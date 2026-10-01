import { beforeEach, describe, expect, it, vi } from 'vitest'
import { clearToken, getToken, setToken, subscribe, takeTokenFromUrl } from './token'

const KEY = 'tsukuru.token'

beforeEach(() => {
  sessionStorage.clear()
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
