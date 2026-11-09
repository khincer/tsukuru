import { act, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it } from 'vitest'
import { addHref, parseRoute, projectHref, sessionHref, useRoute } from './route'

beforeEach(() => {
  history.replaceState(null, '', '/')
})

describe('parseRoute', () => {
  it('reads the projects route from #/ and from an empty hash', () => {
    expect(parseRoute('#/')).toEqual({ name: 'projects' })
    expect(parseRoute('')).toEqual({ name: 'projects' })
  })

  it('reads a project and a session route', () => {
    expect(parseRoute('#/projects/p1')).toEqual({ name: 'project', id: 'p1' })
    expect(parseRoute('#/sessions/s1')).toEqual({ name: 'session', id: 's1' })
  })

  it('decodes a percent-encoded segment', () => {
    expect(parseRoute('#/sessions/a%2Fb')).toEqual({ name: 'session', id: 'a/b' })
    expect(parseRoute('#/projects/a%2Fb')).toEqual({ name: 'project', id: 'a/b' })
  })

  it('falls back to notfound for a malformed escape instead of throwing (added)', () => {
    expect(parseRoute('#/sessions/%E0%A4%A')).toEqual({ name: 'notfound' })
    expect(parseRoute('#/projects/%E0%A4%A')).toEqual({ name: 'notfound' })
  })

  it('rejects an unknown route, a missing id and a trailing slash', () => {
    expect(parseRoute('#/zzz')).toEqual({ name: 'notfound' })
    expect(parseRoute('#/sessions/')).toEqual({ name: 'notfound' })
    expect(parseRoute('#/projects/')).toEqual({ name: 'notfound' })
    expect(parseRoute('#/sessions/s1/')).toEqual({ name: 'notfound' })
    expect(parseRoute('#/sessions/s1/extra')).toEqual({ name: 'notfound' })
  })
})

describe('approvals route', () => {
  it('reads #/approvals and nothing longer', () => {
    expect(parseRoute('#/approvals')).toEqual({ name: 'approvals' })
    expect(parseRoute('#/approvals/x')).toEqual({ name: 'notfound' })
    expect(parseRoute('#/approvals/')).toEqual({ name: 'notfound' })
  })
})

describe('activity route (removed)', () => {
  it('an old #/activity link lands on the projects home', () => {
    expect(parseRoute('#/activity')).toEqual({ name: 'projects' })
    expect(parseRoute('#/activity/x')).toEqual({ name: 'notfound' })
  })
})

describe('add project route', () => {
  it('reads #/add and nothing longer', () => {
    expect(parseRoute('#/add')).toEqual({ name: 'add' })
    expect(parseRoute('#/add/x')).toEqual({ name: 'notfound' })
    expect(addHref).toBe('#/add')
  })
})

describe('settings route', () => {
  it('reads #/settings and nothing longer', () => {
    expect(parseRoute('#/settings')).toEqual({ name: 'settings' })
    expect(parseRoute('#/settings/x')).toEqual({ name: 'notfound' })
    expect(parseRoute('#/settings/')).toEqual({ name: 'notfound' })
  })
})

describe('hrefs', () => {
  it('round-trips an id through the parser', () => {
    for (const id of ['p1', 'a/b', 'a b', 'ses_x-1']) {
      expect(parseRoute(projectHref(id))).toEqual({ name: 'project', id })
      expect(parseRoute(sessionHref(id))).toEqual({ name: 'session', id })
    }
  })
})

describe('useRoute', () => {
  it('renders the initial hash and follows hashchange', async () => {
    const { result } = renderHook(() => useRoute())
    expect(result.current).toEqual({ name: 'projects' })

    location.hash = '#/sessions/s1'
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(result.current).toEqual({ name: 'session', id: 's1' })

    location.hash = '#/zzz'
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(result.current).toEqual({ name: 'notfound' })
  })

  it('renders the hash present at mount and stops listening after unmount', async () => {
    history.replaceState(null, '', '/#/projects/p1')
    let renders = 0
    const { result, unmount } = renderHook(() => {
      renders++
      return useRoute()
    })
    expect(result.current).toEqual({ name: 'project', id: 'p1' })

    // unmount removes the listener, so the hashchange a live hook acts on must render nothing
    const before = renders
    unmount()
    location.hash = '#/sessions/s1'
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(renders).toBe(before)
  })
})