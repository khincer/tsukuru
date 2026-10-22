import { render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { gate, openGate, stubQueuedFetch, TOKEN } from '../test/harness'
import { json } from '../test/fetch'
import { setToken } from '../token/token'
import { SettingsScreen } from './SettingsScreen'

const INFO = { node_id: 'node-abc', version: '0.4.2', started_at: '2026-01-01T00:00:00Z' }

beforeEach(() => setToken(TOKEN))
afterEach(() => {
  vi.unstubAllGlobals()
  sessionStorage.clear()
})

const show = () => render(<SettingsScreen onSignOut={async () => {}} />)

it('shows the Settings title and the node id, version and start time as text', async () => {
  const calls = stubQueuedFetch(json(200, INFO))
  show()
  expect(screen.getByRole('heading', { level: 2, name: 'Settings' })).toBeInTheDocument()
  const card = screen.getByRole('heading', { level: 3, name: 'Node' }).parentElement as HTMLElement
  expect(await within(card).findByText('node-abc')).toBeInTheDocument()
  expect(within(card).getByText('0.4.2')).toBeInTheDocument()
  expect(within(card).getByText('2026-01-01T00:00:00Z')).toBeInTheDocument()
  expect(card.querySelector('dl')).not.toBeNull()
  expect(calls.map((c) => [c.method, c.url])).toEqual([['GET', '/api/v1/node']])
})

it('shows a loading text while the node is pending, then the error text in an alert', async () => {
  const pending = gate()
  stubQueuedFetch(pending)
  show()
  expect(screen.getByText('Loading node')).toBeInTheDocument()
  await openGate(() => pending.open({ error: { code: 'internal', message: 'node exploded' } }, 500))
  expect(await screen.findByRole('alert')).toHaveTextContent('node exploded')
  expect(screen.queryByText('Loading node')).toBeNull()
})

it('a node failure does not stop the Devices region from mounting', async () => {
  stubQueuedFetch(json(500, { error: { code: 'internal', message: 'node exploded' } }))
  show()
  expect(await screen.findByRole('alert')).toHaveTextContent('node exploded')
  expect(screen.getByRole('heading', { level: 3, name: 'Devices' })).toBeInTheDocument()
})
