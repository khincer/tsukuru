import { useEffect, useState } from 'react'

export type Route =
  | { name: 'projects' }
  | { name: 'project'; id: string }
  | { name: 'session'; id: string }
  | { name: 'approvals' }
  | { name: 'add' }
  | { name: 'settings' }
  | { name: 'notfound' }

// Hash routing, no router: the fragment is the whole route. An id is one decoded segment, so a
// malformed escape lands on notfound instead of throwing and taking the whole render down with it.
export function parseRoute(hash: string): Route {
  const path = hash.startsWith('#') ? hash.slice(1) : hash
  if (path === '' || path === '/') return { name: 'projects' }
  if (!path.startsWith('/')) return { name: 'notfound' }

  const parts = path.slice(1).split('/')
  const [kind, id, extra] = parts
  if (extra !== undefined) return { name: 'notfound' }
  if (kind === 'projects' && id === undefined) return { name: 'projects' }
  if (kind === 'approvals' && id === undefined) return { name: 'approvals' }
  // The Activity tab is gone (spec 2026-11-02 section 4): an old bookmark lands on the home.
  if (kind === 'activity' && id === undefined) return { name: 'projects' }
  if (kind === 'add' && id === undefined) return { name: 'add' }
  if (kind === 'settings' && id === undefined) return { name: 'settings' }
  if (!id) return { name: 'notfound' }

  const decoded = decodeSegment(id)
  if (decoded === null || (kind !== 'projects' && kind !== 'sessions')) return { name: 'notfound' }
  return { name: kind === 'projects' ? 'project' : 'session', id: decoded }
}

export const projectHref = (id: string): string => `#/projects/${encodeURIComponent(id)}`
export const addHref = '#/add'
export const sessionHref = (id: string): string => `#/sessions/${encodeURIComponent(id)}`

function decodeSegment(v: string): string | null {
  try {
    return decodeURIComponent(v)
  } catch {
    return null
  }
}

export function useRoute(): Route {
  const [route, setRoute] = useState<Route>(() => parseRoute(location.hash))
  useEffect(() => {
    const onHashChange = () => setRoute(parseRoute(location.hash))
    window.addEventListener('hashchange', onHashChange)
    return () => window.removeEventListener('hashchange', onHashChange)
  }, [])
  return route
}