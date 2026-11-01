import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { TOKEN } from '../test/harness'
import { json } from '../test/fetch'
import { setToken } from '../token/token'
import { SettingsScreen } from './SettingsScreen'

// The one-time code and the link that carries it: neither may ever reach the DOM as text or as an
// attribute value. Only the QR image (rects/path geometry) is derived from them.
const SENTINEL = 'QRS3NT1N'
const PAIR_URL = `https://box.ts.net/#code=${SENTINEL}`
const NOW = Date.parse('2026-11-01T12:00:00Z')
const INFO = { node_id: 'node-abc', version: '0.4.2', started_at: '2026-01-01T00:00:00Z', provider: { name: 'fake', capabilities: { start_session: false, always_reply: false, permissions_durable: true, transcripts: true, queued_prompts: true, usage: true } } }
const CONFIG = { listen_addr: '127.0.0.1:7878', public_url: 'https://box.ts.net', allowed_origins: [], static_token: false, web_client: 'none', claude_permission_mode: null, opencode_url: null }

const minted = (over: Record<string, unknown> = {}) => ({
  code: SENTINEL,
  expires_at: new Date(NOW + 15 * 60_000).toISOString(),
  pair_url: PAIR_URL,
  ...over,
})

type Seen = { url: string; method: string; headers: Record<string, string>; body: unknown }

function stubApi(mints: Array<() => Response | Promise<Response>>) {
  const seen: Seen[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? 'GET'
      if (url === '/api/v1/node') return json(200, INFO)
      if (url === '/api/v1/node/config') return json(200, CONFIG)
      if (url === '/api/v1/auth/devices' && method === 'GET') return json(200, [])
      if (url.startsWith('/api/v1/auth/pairing-code')) {
        seen.push({ url, method, headers: { ...(init.headers as Record<string, string>) }, body: init.body })
        const next = mints.shift()
        if (!next) throw new Error('unexpected mint')
        return next()
      }
      throw new Error(`unexpected ${method} ${url}`)
    }),
  )
  return seen
}

const show = () => render(<SettingsScreen onSignOut={async () => {}} signingOut={false} />)
const region = () => screen.getByRole('heading', { level: 3, name: 'Add a phone' }).parentElement as HTMLElement
const qr = () => screen.queryByRole('img', { name: 'Pairing QR code' })

// Every element, every attribute, and all text: the secret must be in none of them.
function assertNoSecret() {
  expect(document.body.textContent ?? '').not.toContain(SENTINEL)
  for (const el of Array.from(document.querySelectorAll('*'))) {
    for (const a of Array.from(el.attributes)) {
      expect(a.value, `${el.tagName} ${a.name}`).not.toContain(SENTINEL)
      expect(a.value, `${el.tagName} ${a.name}`).not.toContain('#code=')
    }
  }
}

beforeEach(() => {
  setToken(TOKEN)
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
  vi.setSystemTime(NOW)
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  sessionStorage.clear()
})

it('mints on demand and shows the QR code, the scan hint and the minutes left', async () => {
  stubApi([() => json(201, minted())])
  show()
  expect(qr()).toBeNull()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  const svg = await screen.findByRole('img', { name: 'Pairing QR code' })
  expect(svg.tagName.toLowerCase()).toBe('svg')
  // a 4-module quiet zone on every side: the top-left finder starts at (4,4)
  const [, , w = 0, h = 0] = (svg.getAttribute('viewBox') ?? '').split(' ').map(Number)
  expect(w).toBe(h)
  expect((w - 8 - 21) % 4).toBe(0) // a QR version is 17 + 4v modules, so the matrix is 21, 25, 29...
  const path = svg.querySelector('path')
  expect(path?.getAttribute('d')).toMatch(/^M4 4h/)
  expect(within(region()).getByText('Scan with the Tsukuru app')).toBeInTheDocument()
  expect(within(region()).getByText('Expires in 15 minutes')).toBeInTheDocument()
  assertNoSecret()
})

it('never puts the code or the pair link in the text or in any attribute, before or after Done', async () => {
  stubApi([() => json(201, minted())])
  show()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  await screen.findByRole('img', { name: 'Pairing QR code' })
  assertNoSecret()
  expect(new XMLSerializer().serializeToString(document.body)).not.toContain(SENTINEL)
  fireEvent.click(within(region()).getByRole('button', { name: 'Done' }))
  assertNoSecret()
})

it('the mint is a POST with the Authorization header and nothing in the URL or the body', async () => {
  const seen = stubApi([() => json(201, minted())])
  show()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  await screen.findByRole('img', { name: 'Pairing QR code' })
  expect(seen).toHaveLength(1)
  const [call] = seen as [Seen]
  expect(call.url).toBe('/api/v1/auth/pairing-code')
  expect(call.method).toBe('POST')
  expect(call.headers.Authorization).toBe(`Bearer ${TOKEN}`)
  expect(call.body).toBeUndefined()
})

it('without a public URL it explains TSUKURU_PUBLIC_URL and shows no QR code', async () => {
  stubApi([() => json(201, minted({ pair_url: null }))])
  show()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  expect(
    await within(region()).findByText('Set TSUKURU_PUBLIC_URL on the Node to pair a phone over Tailscale.'),
  ).toBeInTheDocument()
  expect(qr()).toBeNull()
  expect(within(region()).queryByText('Scan with the Tsukuru app')).toBeNull()
  assertNoSecret()
})

it('counts down in minutes, clears at expiry and offers a new code', async () => {
  stubApi([() => json(201, minted({ expires_at: new Date(NOW + 2 * 60_000).toISOString() })), () => json(201, minted())])
  show()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  await screen.findByRole('img', { name: 'Pairing QR code' })
  expect(within(region()).getByText('Expires in 2 minutes')).toBeInTheDocument()
  act(() => vi.advanceTimersByTime(61_000))
  expect(within(region()).getByText('Expires in 1 minute')).toBeInTheDocument()
  act(() => vi.advanceTimersByTime(60_000))
  expect(qr()).toBeNull()
  expect(within(region()).queryByText('Scan with the Tsukuru app')).toBeNull()
  expect(within(region()).getByText('That code expired.')).toBeInTheDocument()
  assertNoSecret()
  fireEvent.click(within(region()).getByRole('button', { name: 'New code' }))
  expect(await screen.findByRole('img', { name: 'Pairing QR code' })).toBeInTheDocument()
})

it('Done clears the QR code and brings back the Add a phone button', async () => {
  stubApi([() => json(201, minted())])
  show()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  await screen.findByRole('img', { name: 'Pairing QR code' })
  fireEvent.click(within(region()).getByRole('button', { name: 'Done' }))
  expect(qr()).toBeNull()
  expect(within(region()).queryByText('Scan with the Tsukuru app')).toBeNull()
  expect(within(region()).getByRole('button', { name: 'Add a phone' })).toBeInTheDocument()
})

it('leaving the screen clears it: a mint that lands after unmount draws nothing', async () => {
  let land: (r: Response) => void = () => {}
  stubApi([() => new Promise<Response>((r) => (land = r))])
  const view = show()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  view.unmount()
  await act(async () => land(json(201, minted())))
  expect(document.body.textContent).toBe('')
  show()
  expect(qr()).toBeNull()
})

it('a failed mint shows fixed error text and no QR code', async () => {
  stubApi([() => json(500, { error: { code: 'internal', message: 'internal error' } })])
  show()
  fireEvent.click(within(region()).getByRole('button', { name: 'Add a phone' }))
  expect(await within(region()).findByRole('alert')).toHaveTextContent('Could not create a pairing code.')
  expect(qr()).toBeNull()
})
