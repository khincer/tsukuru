import { act, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { json, stubFetch, type Call } from './test/fetch'
import { stubWebSocket } from './test/mockws'
import { setCredential } from './token/token'

// One log, two events: main.tsx strips the fragment and React renders, and the ORDER is the contract.
// The code is in the URL for exactly one instant, before the first render exists.
const h = vi.hoisted(() => ({ order: [] as string[], root: null as { unmount(): void } | null }))

vi.mock('react-dom/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-dom/client')>()
  return {
    ...actual,
    createRoot: (container: Element | DocumentFragment) => {
      const root = actual.createRoot(container)
      return {
        // Records WHEN, then renders for real: the page has to actually exist to be audited.
        render: (node: ReactNode) => {
          h.order.push('render')
          root.render(node)
          h.root = root
        },
        unmount: () => root.unmount(),
      }
    },
  }
})

const PROMPT = 'Paste the pairing link, the pairing code, or a TSUKURU_TOKEN'
const CRED = { id: 'd1', name: 'Browser', credential: 'K-SECRET' }
const snap = () => json(200, { as_of_seq: 0, sessions: [] })
const approvals = () => json(200, { as_of_seq: 0, approvals: [] })

// main.tsx is a side-effect module — reading the URL, making the promise, rendering — so the registry
// is reset and it is imported fresh per row. The fragment is set through the REAL replaceState, before
// the spy goes up, so only main.tsx's own strip can land in the log.
async function boot(hash: string, ...queue: Array<Response | Error>): Promise<Call[]> {
  h.order.length = 0
  // built, not assigned: no HTML injection API in a repo that bans them, not even in a test
  const container = document.createElement('div')
  container.id = 'root'
  document.body.replaceChildren(container)
  history.replaceState(null, '', `/${hash}`)
  const replace = history.replaceState.bind(history)
  vi.spyOn(history, 'replaceState').mockImplementation((state, unused, url) => {
    h.order.push('replace')
    replace(state, unused, url)
  })
  const calls = stubFetch(...queue)
  stubWebSocket()
  await act(async () => {
    await import('./main')
  })
  return calls
}

// The real root has to go before the next row: a Shell left mounted would still hold its loaders and
// fire its boot calls into the NEXT row's fetch queue.
afterEach(async () => {
  await act(async () => {
    h.root?.unmount()
  })
  h.root = null
  document.body.replaceChildren()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  vi.resetModules()
})

it('strips #code= before the first render, exchanges it once, and stores it nowhere (W1)', async () => {
  const calls = await boot('#code=abc', json(201, CRED), snap(), approvals())

  expect(h.order).toEqual(['replace', 'render'])
  expect(calls[0]?.url).toBe('/api/v1/auth/exchange')
  // captured inside the fetch: the URL was already clean when the code left the browser
  expect(calls[0]?.hash).toBe('')
  expect(JSON.parse(calls[0]?.body ?? '')).toEqual({ code: 'abc' })
  expect(location.href).not.toContain('abc')
  expect(sessionStorage.length).toBe(0)
  // the code itself is gone; only the credential the Node handed back is on disk
  expect(localStorage.getItem('tsukuru.credential')).toBe(
    JSON.stringify({ credential: 'K-SECRET', id: 'd1' }),
  )
})

it('strips an empty #code= and exchanges nothing (W2)', async () => {
  const calls = await boot('#code=')

  expect(location.hash).toBe('')
  expect(calls).toHaveLength(0)
  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
})

it('leaves a route fragment alone and never exchanges it (W3)', async () => {
  setCredential({ credential: 'K-SECRET', id: 'd1' })
  const calls = await boot('#/sessions/s1', snap(), approvals())

  expect(location.hash).toBe('#/sessions/s1')
  expect(h.order).toEqual(['render'])
  // the stored credential outranks the fragment: the app boots, and only the boot calls are made
  expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions', '/api/v1/approvals?state=pending'])
  expect(localStorage.getItem('tsukuru.credential')).not.toBeNull()
})

it('ignores a legacy #token= fragment: nothing stored, nothing sent, the prompt shows (W4)', async () => {
  const calls = await boot('#token=abc')

  expect(location.hash).toBe('#token=abc')
  expect(calls).toHaveLength(0)
  expect(localStorage.length + sessionStorage.length).toBe(0)
  expect(screen.getByLabelText(PROMPT)).toBeInTheDocument()
})
