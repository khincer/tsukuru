import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { gate, openGate, TOKEN } from '../test/harness'
import { json } from '../test/fetch'
import { setToken } from '../token/token'
import { SettingsScreen } from './SettingsScreen'

const INFO = { node_id: 'node-abc', version: '0.4.2', started_at: '2026-01-01T00:00:00Z', provider: { name: 'fake', capabilities: { start_session: false, always_reply: false, permissions_durable: true, transcripts: true, queued_prompts: true, usage: true } } }
const CONFIG = {
  listen_addr: '127.0.0.1:7878',
  public_url: null as string | null,
  allowed_origins: [] as string[],
  static_token: false,
  web_client: 'none',
  claude_permission_mode: null as string | null,
  opencode_url: null as string | null,
}

beforeEach(() => setToken(TOKEN))
afterEach(() => {
  vi.unstubAllGlobals()
  sessionStorage.clear()
})

type Dev = { id: string; name: string; created_at: string; last_used_at: string | null; revoked_at: string | null; current: boolean; push: boolean }
const dev = (id: string, over: Partial<Dev> = {}): Dev => ({
  id,
  name: `device ${id}`,
  created_at: '2026-01-02T03:04:00Z',
  last_used_at: '2026-02-03T04:05:00Z',
  revoked_at: null,
  current: false,
  push: false,
  ...over,
})
const local = (ts: string) => new Date(ts).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// Answer by method and URL: the devices and node reads start in the same effect pass. Once a DELETE
// has happened the list read answers with `afterDelete`, like the Node would.
interface Opts {
  node?: Response | Promise<Response>
  config?: Response | Promise<Response>
  del?: (id: string) => Response | Promise<Response>
  afterDelete?: Dev[]
}
function stubApi(
  devices: Dev[] | Response | Promise<Response>,
  { node = json(200, INFO), config = json(200, CONFIG), del, afterDelete }: Opts = {},
) {
  const calls: Array<[string, string]> = []
  let deleted = false
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? 'GET'
      calls.push([method, url])
      if (url === '/api/v1/node') return node
      if (url === '/api/v1/node/config') return config
      if (url === '/api/v1/auth/devices' && method === 'GET') {
        const list = deleted && afterDelete ? afterDelete : devices
        return Array.isArray(list) ? json(200, list) : list
      }
      if (method === 'DELETE' && url.startsWith('/api/v1/auth/devices/') && del) {
        deleted = true
        return del(url.slice('/api/v1/auth/devices/'.length))
      }
      throw new Error(`unexpected ${method} ${url}`)
    }),
  )
  return calls
}

const show = (props: { onSignOut?: () => Promise<void>; signingOut?: boolean } = {}) =>
  render(<SettingsScreen onSignOut={props.onSignOut ?? (async () => {})} signingOut={props.signingOut ?? false} />)

it('shows the Settings title and the node id, version and start time as text', async () => {
  const calls = stubApi([])
  show()
  expect(screen.getByRole('heading', { level: 2, name: 'Settings' })).toBeInTheDocument()
  const card = screen.getByRole('heading', { level: 3, name: 'Node' }).parentElement as HTMLElement
  expect(await within(card).findByText('node-abc')).toBeInTheDocument()
  expect(within(card).getByText('0.4.2')).toBeInTheDocument()
  // the start time reads like the device dates, and the exact instant stays on the time element
  const started = within(card).getByText(local('2026-01-01T00:00:00Z'))
  expect(started.tagName).toBe('TIME')
  expect(started.getAttribute('datetime')).toBe('2026-01-01T00:00:00Z')
  expect(within(card).queryByText('2026-01-01T00:00:00Z')).toBeNull()
  expect(card.querySelector('dl')).not.toBeNull()
  expect(calls).toContainEqual(['GET', '/api/v1/node'])
})

const withProvider = (name: string) => ({ ...INFO, provider: { ...INFO.provider, name } })
const nodeCard = () => screen.getByRole('heading', { level: 3, name: 'Node' }).parentElement as HTMLElement

it.each([
  ['claude', 'Claude'],
  ['opencode', 'OpenCode'],
  ['fake', 'Fake'],
])('labels the %s provider "%s" under Provider', async (name, label) => {
  stubApi([], { node: json(200, withProvider(name)) })
  show()
  const card = nodeCard()
  expect(await within(card).findByText('Provider')).toBeInTheDocument()
  expect(within(card).getByText(label)).toBeInTheDocument()
})

it('shows a provider name it has no label for as plain text, never as markup', async () => {
  stubApi([], { node: json(200, withProvider('<b>codex</b>')) })
  show()
  expect(await within(nodeCard()).findByText('<b>codex</b>')).toBeInTheDocument()
  expect(nodeCard().querySelector('b')).toBeNull()
})

it('shows a loading text while the node is pending, then the error text in an alert', async () => {
  const pending = gate()
  stubApi([], { node: pending.promise })
  show()
  expect(screen.getByText('Loading node')).toBeInTheDocument()
  await openGate(() => pending.open({ error: { code: 'internal', message: 'node exploded' } }, 500))
  expect(await screen.findByRole('alert')).toHaveTextContent('node exploded')
  expect(screen.queryByText('Loading node')).toBeNull()
})

it('a node failure does not stop the Devices region from mounting', async () => {
  stubApi([], { node: json(500, { error: { code: 'internal', message: 'node exploded' } }) })
  show()
  expect(await screen.findByRole('alert')).toHaveTextContent('node exploded')
  expect(screen.getByRole('heading', { level: 3, name: 'Devices' })).toBeInTheDocument()
})

// The term a <dt> names, read as the text of the <dd> that follows it.
const term = (card: HTMLElement, name: string) => within(card).getByText(name, { selector: 'dt' }).nextElementSibling?.textContent

it('shows the effective configuration of an OpenCode Node as text', async () => {
  const calls = stubApi([], {
    config: json(200, {
      ...CONFIG,
      public_url: 'https://box.ts.net',
      allowed_origins: ['http://app.example:5173', 'http://other.example:3000'],
      static_token: true,
      web_client: 'directory',
      opencode_url: 'http://127.0.0.1:4096',
    }),
  })
  show()
  const card = nodeCard()
  await within(card).findByText('127.0.0.1:7878')
  expect(term(card, 'Listen address')).toBe('127.0.0.1:7878')
  expect(term(card, 'Public URL')).toBe('https://box.ts.net')
  expect(term(card, 'Allowed origins')).toBe('http://app.example:5173, http://other.example:3000')
  expect(term(card, 'Static token')).toBe('Set')
  expect(term(card, 'Web client')).toBe('Directory')
  expect(term(card, 'OpenCode URL')).toBe('http://127.0.0.1:4096')
  expect(within(card).queryByText('Permission mode')).toBeNull()
  expect(calls).toContainEqual(['GET', '/api/v1/node/config'])
})

it('shows the Claude permission mode, and what is unset as "Not set" or "None"', async () => {
  stubApi([], { config: json(200, { ...CONFIG, claude_permission_mode: 'acceptEdits', web_client: 'embedded' }) })
  show()
  const card = nodeCard()
  await within(card).findByText('127.0.0.1:7878')
  expect(term(card, 'Permission mode')).toBe('acceptEdits')
  expect(term(card, 'Public URL')).toBe('Not set')
  expect(term(card, 'Allowed origins')).toBe('None')
  expect(term(card, 'Static token')).toBe('Not set')
  expect(term(card, 'Web client')).toBe('Embedded')
  expect(within(card).queryByText('OpenCode URL')).toBeNull()
})

it('renders only the allowlisted fields, as text: an extra secret key never reaches the DOM', async () => {
  const sentinel = 'S3NT1NELs3cr3t'
  stubApi([], {
    config: json(200, { ...CONFIG, public_url: '<b>x</b>', token: sentinel, opencode_password: sentinel, env: { ANTHROPIC_API_KEY: sentinel } }),
  })
  show()
  const card = nodeCard()
  expect(await within(card).findByText('<b>x</b>')).toBeInTheDocument()
  expect(card.querySelector('b')).toBeNull()
  // the serialized DOM covers text and every attribute
  expect(new XMLSerializer().serializeToString(document.body)).not.toContain(sentinel)
})

it('a config failure shows its error text and keeps the node identity', async () => {
  stubApi([], { config: json(500, { error: { code: 'internal', message: 'config exploded' } }) })
  show()
  expect(await within(nodeCard()).findByRole('alert')).toHaveTextContent('config exploded')
  expect(within(nodeCard()).getByText('node-abc')).toBeInTheDocument()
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

const deletes = (calls: Array<[string, string]>) => calls.filter(([m]) => m === 'DELETE')
const btn = (row: HTMLElement, name: string) => within(row).getByRole('button', { name })
const revokedB = '2026-03-04T05:06:00Z'

it('Revoke sends nothing and reveals Confirm and Cancel for that row only, with Cancel focused', async () => {
  const calls = stubApi([dev('B'), dev('C')])
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  expect(btn(rowOf('device B'), 'Confirm')).toBeInTheDocument()
  expect(btn(rowOf('device B'), 'Cancel')).toHaveFocus()
  expect(within(rowOf('device B')).queryByRole('button', { name: 'Revoke' })).toBeNull()
  expect(within(rowOf('device C')).queryByRole('button', { name: 'Confirm' })).toBeNull()
  expect(btn(rowOf('device C'), 'Revoke')).toBeInTheDocument()
  expect(deletes(calls)).toEqual([])
})

it('only one confirm is open at a time: opening another row closes the first', async () => {
  stubApi([dev('B'), dev('C')])
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  await u.click(btn(rowOf('device C'), 'Revoke'))
  expect(screen.getAllByRole('button', { name: 'Confirm' })).toHaveLength(1)
  expect(btn(rowOf('device C'), 'Confirm')).toBeInTheDocument()
  expect(btn(rowOf('device B'), 'Revoke')).toBeInTheDocument()
})

it('Cancel restores Revoke with focus on it and sends nothing', async () => {
  const calls = stubApi([dev('B')])
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  await u.click(btn(rowOf('device B'), 'Cancel'))
  expect(btn(rowOf('device B'), 'Revoke')).toHaveFocus()
  expect(screen.queryByRole('button', { name: 'Confirm' })).toBeNull()
  expect(deletes(calls)).toEqual([])
})

it('Escape cancels the confirm and returns focus to that row Revoke', async () => {
  const calls = stubApi([dev('B'), dev('C')])
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device C'), 'Revoke'))
  expect(btn(rowOf('device C'), 'Cancel')).toHaveFocus()
  await u.keyboard('{Escape}')
  expect(btn(rowOf('device C'), 'Revoke')).toHaveFocus()
  expect(screen.queryByRole('button', { name: 'Confirm' })).toBeNull()
  expect(deletes(calls)).toEqual([])
})

it('Confirm sends one DELETE then refetches: the device is muted, last, and "Revoked." is announced', async () => {
  const calls = stubApi([dev('B'), dev('C')], {
    del: () => new Response(null, { status: 204 }),
    afterDelete: [dev('B', { revoked_at: revokedB }), dev('C')],
  })
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  await u.click(btn(rowOf('device B'), 'Confirm'))
  expect(await screen.findByText(`Revoked ${local(revokedB)}`)).toBeInTheDocument()
  expect(screen.getByRole('status')).toHaveTextContent('Revoked.')
  expect(calls.filter(([, url]) => !url.startsWith('/api/v1/node')).slice(1)).toEqual([
    ['DELETE', '/api/v1/auth/devices/B'],
    ['GET', '/api/v1/auth/devices'],
  ])
  const names = within(devicesRegion())
    .getAllByRole('listitem')
    .map((li) => within(li).getByText(/^device /).textContent)
  expect(names).toEqual(['device C', 'device B'])
  expect(within(rowOf('device B')).queryByRole('button')).toBeNull()
})

it('disables every action while the revoke is in flight', async () => {
  let release!: () => void
  const pending = new Promise<Response>((r) => {
    release = () => r(new Response(null, { status: 204 }))
  })
  stubApi([dev('B'), dev('C')], {
    del: () => pending,
    afterDelete: [dev('B', { revoked_at: revokedB }), dev('C')],
  })
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  await u.click(btn(rowOf('device B'), 'Confirm'))
  expect(btn(rowOf('device B'), 'Confirm')).toBeDisabled()
  expect(btn(rowOf('device B'), 'Cancel')).toBeDisabled()
  expect(btn(rowOf('device C'), 'Revoke')).toBeDisabled()
  await openGate(release)
  expect(await screen.findByRole('status')).toHaveTextContent('Revoked.')
  expect(btn(rowOf('device C'), 'Revoke')).toBeEnabled()
})

it('a failed revoke shows the error text and the row stays active', async () => {
  stubApi([dev('B')], { del: () => json(500, { error: { code: 'internal', message: 'revoke exploded' } }) })
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  await u.click(btn(rowOf('device B'), 'Confirm'))
  expect(await within(devicesRegion()).findByRole('alert')).toHaveTextContent('revoke exploded')
  expect(btn(rowOf('device B'), 'Revoke')).toBeEnabled()
  expect(screen.queryByText(/^Revoked /)).toBeNull()
  expect(screen.queryByRole('status')).toBeNull()
})

it('a failed refetch after a revoke keeps the old list and shows the error text', async () => {
  let deleted = false
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? 'GET'
      if (url === '/api/v1/node') return json(200, INFO)
      if (url === '/api/v1/node/config') return json(200, CONFIG)
      if (url === '/api/v1/auth/devices' && method === 'GET')
        return deleted
          ? json(500, { error: { code: 'internal', message: 'list exploded' } })
          : json(200, [dev('B'), dev('C')])
      if (method === 'DELETE' && url === '/api/v1/auth/devices/B') {
        deleted = true
        return new Response(null, { status: 204 })
      }
      throw new Error(`unexpected ${method} ${url}`)
    }),
  )
  const u = userEvent.setup()
  show()
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  await u.click(btn(rowOf('device B'), 'Confirm'))
  expect(await within(devicesRegion()).findByRole('alert')).toHaveTextContent('list exploded')
  expect(within(devicesRegion()).getByText('device B')).toBeInTheDocument()
  expect(within(devicesRegion()).getByText('device C')).toBeInTheDocument()
})

it('revoking the current device goes through onSignOut once and sends no DELETE itself', async () => {
  const onSignOut = vi.fn(async () => {})
  const calls = stubApi([dev('B', { current: true }), dev('C')])
  const u = userEvent.setup()
  show({ onSignOut })
  await screen.findByText('device B')
  await u.click(btn(rowOf('device B'), 'Revoke'))
  expect(onSignOut).not.toHaveBeenCalled()
  await u.click(btn(rowOf('device B'), 'Confirm'))
  expect(onSignOut).toHaveBeenCalledTimes(1)
  expect(deletes(calls)).toEqual([])
})

it('revoking another device never calls onSignOut', async () => {
  const onSignOut = vi.fn(async () => {})
  stubApi([dev('B', { current: true }), dev('C')], {
    del: () => new Response(null, { status: 204 }),
    afterDelete: [dev('B', { current: true }), dev('C', { revoked_at: revokedB })],
  })
  const u = userEvent.setup()
  show({ onSignOut })
  await screen.findByText('device C')
  await u.click(btn(rowOf('device C'), 'Revoke'))
  await u.click(btn(rowOf('device C'), 'Confirm'))
  expect(await screen.findByRole('status')).toHaveTextContent('Revoked.')
  expect(onSignOut).not.toHaveBeenCalled()
})

it('disables every Revoke while a sign-out is in flight', async () => {
  stubApi([dev('B', { current: true }), dev('C')])
  show({ signingOut: true })
  await screen.findByText('device B')
  const buttons = screen.getAllByRole('button', { name: 'Revoke' })
  expect(buttons).toHaveLength(2)
  for (const b of buttons) expect(b).toBeDisabled()
})

it('shows an unparseable timestamp as the raw text', async () => {
  stubApi([dev('B', { created_at: 'not-a-date' })])
  show()
  await screen.findByText('device B')
  expect(within(rowOf('device B')).getByText(/not-a-date/)).toBeInTheDocument()
})
