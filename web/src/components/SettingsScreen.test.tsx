import { render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { gate, openGate, TOKEN } from '../test/harness'
import { json } from '../test/fetch'
import { setToken } from '../token/token'
import { SettingsScreen } from './SettingsScreen'

const INFO = { node_id: 'node-abc', version: '0.4.2', started_at: '2026-01-01T00:00:00Z' }

beforeEach(() => setToken(TOKEN))
afterEach(() => {
  vi.unstubAllGlobals()
  sessionStorage.clear()
})

type Dev = { id: string; name: string; created_at: string; last_used_at: string | null; revoked_at: string | null; current: boolean }
const dev = (id: string, over: Partial<Dev> = {}): Dev => ({
  id,
  name: `device ${id}`,
  created_at: '2026-01-02T03:04:00Z',
  last_used_at: '2026-02-03T04:05:00Z',
  revoked_at: null,
  current: false,
  ...over,
})
const local = (ts: string) => new Date(ts).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// Answer by method and URL: the devices and node reads start in the same effect pass.
function stubApi(devices: Array<Dev | Response> | Response | Promise<Response>, node: Response | Promise<Response> = json(200, INFO)) {
  const calls: Array<[string, string]> = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? 'GET'
      calls.push([method, url])
      if (url === '/api/v1/node') return node
      if (url === '/api/v1/auth/devices' && method === 'GET')
        return Array.isArray(devices) ? json(200, devices) : devices
      throw new Error(`unexpected ${method} ${url}`)
    }),
  )
  return calls
}

const show = () => render(<SettingsScreen onSignOut={async () => {}} />)

it('shows the Settings title and the node id, version and start time as text', async () => {
  const calls = stubApi([])
  show()
  expect(screen.getByRole('heading', { level: 2, name: 'Settings' })).toBeInTheDocument()
  const card = screen.getByRole('heading', { level: 3, name: 'Node' }).parentElement as HTMLElement
  expect(await within(card).findByText('node-abc')).toBeInTheDocument()
  expect(within(card).getByText('0.4.2')).toBeInTheDocument()
  expect(within(card).getByText('2026-01-01T00:00:00Z')).toBeInTheDocument()
  expect(card.querySelector('dl')).not.toBeNull()
  expect(calls).toContainEqual(['GET', '/api/v1/node'])
})

it('shows a loading text while the node is pending, then the error text in an alert', async () => {
  const pending = gate()
  stubApi([], pending.promise)
  show()
  expect(screen.getByText('Loading node')).toBeInTheDocument()
  await openGate(() => pending.open({ error: { code: 'internal', message: 'node exploded' } }, 500))
  expect(await screen.findByRole('alert')).toHaveTextContent('node exploded')
  expect(screen.queryByText('Loading node')).toBeNull()
})

it('a node failure does not stop the Devices region from mounting', async () => {
  stubApi([], json(500, { error: { code: 'internal', message: 'node exploded' } }))
  show()
  expect(await screen.findByRole('alert')).toHaveTextContent('node exploded')
  expect(screen.getByRole('heading', { level: 3, name: 'Devices' })).toBeInTheDocument()
})

const devicesRegion = () => screen.getByRole('heading', { level: 3, name: 'Devices' }).parentElement as HTMLElement
const rowOf = (name: string) => screen.getByText(name).closest('li') as HTMLElement

it('lists active devices first in server order, then revoked ones muted with their date as text', async () => {
  stubApi([
    dev('A', { revoked_at: '2026-03-04T05:06:00Z' }),
    dev('B', { current: true }),
    dev('C', { last_used_at: null }),
  ])
  show()
  const region = devicesRegion()
  await within(region).findByText('device B')
  const items = within(region).getAllByRole('listitem')
  const [first, second, third] = items as [HTMLElement, HTMLElement, HTMLElement]
  expect(items.map((li) => within(li).getByText(/^device /).textContent)).toEqual(['device B', 'device C', 'device A'])
  expect(within(third).getByText(`Revoked ${local('2026-03-04T05:06:00Z')}`)).toBeInTheDocument()
  expect(within(first).queryByText(/^Revoked/)).toBeNull()
  expect(third).toHaveClass('device-revoked')
  expect(first).not.toHaveClass('device-revoked')
  expect(second).not.toHaveClass('device-revoked')
  // created and last used are local date+time text; a never-used device says "never"
  expect(within(first).getByText(new RegExp(local('2026-01-02T03:04:00Z').replace(/[()+.]/g, '\$&')))).toBeInTheDocument()
  expect(within(first).getByText(new RegExp(local('2026-02-03T04:05:00Z').replace(/[()+.]/g, '\$&')))).toBeInTheDocument()
  expect(within(second).getByText(/never/)).toBeInTheDocument()
  expect(within(first).queryByText(/never/)).toBeNull()
})

it('marks "This device" only on the current row, and revoked rows have no Revoke button', async () => {
  stubApi([dev('A', { revoked_at: '2026-03-04T05:06:00Z' }), dev('B', { current: true }), dev('C')])
  show()
  await screen.findByText('device B')
  expect(screen.getAllByText('This device')).toHaveLength(1)
  expect(within(rowOf('device B')).getByText('This device')).toBeInTheDocument()
  expect(within(rowOf('device C')).getByRole('button', { name: 'Revoke' })).toBeInTheDocument()
  expect(within(rowOf('device B')).getByRole('button', { name: 'Revoke' })).toBeInTheDocument()
  expect(within(rowOf('device A')).queryByRole('button')).toBeNull()
})

it('with no current device (static token) shows no "This device" and every active row can be revoked', async () => {
  stubApi([dev('B'), dev('C')])
  show()
  await screen.findByText('device B')
  expect(screen.queryByText('This device')).toBeNull()
  expect(screen.getAllByRole('button', { name: 'Revoke' })).toHaveLength(2)
})

it('shows a loading text while devices are pending, then the error text with no list', async () => {
  const pending = gate()
  stubApi(pending.promise)
  show()
  expect(within(devicesRegion()).getByText('Loading devices')).toBeInTheDocument()
  await openGate(() => pending.open({ error: { code: 'internal', message: 'devices exploded' } }, 500))
  expect(await within(devicesRegion()).findByRole('alert')).toHaveTextContent('devices exploded')
  expect(within(devicesRegion()).queryByText('Loading devices')).toBeNull()
  expect(within(devicesRegion()).queryByRole('list')).toBeNull()
})

it('renders a hostile device name literally and never a hash, token or code', async () => {
  const name = '<img src=x onerror=alert(1)>'
  stubApi([{ ...dev('B', { name }), token_hash: 'HASH-SECRET', pairing_code: 'CODE-SECRET' } as Dev])
  show()
  expect(await screen.findByText(name)).toBeInTheDocument()
  expect(document.querySelector('img')).toBeNull()
  expect(document.body.textContent).not.toMatch(/HASH-SECRET|CODE-SECRET/)
})

it('shows an unparseable timestamp as the raw text', async () => {
  stubApi([dev('B', { created_at: 'not-a-date' })])
  show()
  await screen.findByText('device B')
  expect(within(rowOf('device B')).getByText(/not-a-date/)).toBeInTheDocument()
})
