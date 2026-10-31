import { act, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import type { components } from '../api/schema'
import { json, stubUsage } from '../test/fetch'
import { boot, gate, openGate } from '../test/harness'
import { SessionUsage } from './SessionUsage'

type Usage = components['schemas']['Usage']

afterEach(() => {
  vi.restoreAllMocks()
})

const reported = (over: Partial<Usage> = {}) =>
  json(200, { supported: true, usage: { source: 'session_total', partial: false, ...over } })

const line = (): HTMLElement | null => document.querySelector('.usage')

// Everything the line says, or null when nothing is drawn.
const said = (): string | null => line()?.textContent ?? null

const settle = async () => {
  await act(async () => {})
}

const mount = (props: { sessionId?: string; state?: string } = {}) =>
  render(<SessionUsage sessionId={props.sessionId ?? 's1'} state={props.state} />)

// --- what the line says ------------------------------------------------------------------------

it('shows split tokens and the provider-reported cost, with grouped numbers', async () => {
  boot()
  stubUsage(reported({ input_tokens: 12345, output_tokens: 3210, cache_read_tokens: 30000, cache_write_tokens: 10000, cost_usd: 0.42 }))
  mount()
  await waitFor(() =>
    expect(screen.getByText('12,345 in · 3,210 out · 40,000 cache · $0.42 provider-reported')).toBeInTheDocument(),
  )
})

it('omits absent segments and never invents a 0 placeholder', async () => {
  boot()
  stubUsage(reported({ output_tokens: 7 }))
  mount()
  await waitFor(() => expect(said()).toBe('7 out'))
})

it('shows a reported zero as 0, in every segment', async () => {
  boot()
  stubUsage(reported({ input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cost_usd: 0 }))
  mount()
  await waitFor(() => expect(said()).toBe('0 in · 0 out · 0 cache · $0.00 provider-reported'))
})

it('the cache segment is the sum of whichever of read and write is present', async () => {
  boot()
  stubUsage(reported({ cache_read_tokens: 1500 }), reported({ cache_write_tokens: 2500 }), reported({ cache_read_tokens: 1, cache_write_tokens: 2 }))
  const view = mount()
  await waitFor(() => expect(said()).toBe('1,500 cache'))
  view.rerender(<SessionUsage sessionId="s1" state="busy" />)
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  await waitFor(() => expect(said()).toBe('2,500 cache'))
  view.rerender(<SessionUsage sessionId="s1" state="busy" />)
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  await waitFor(() => expect(said()).toBe('3 cache'))
})

it('marks a partial cost right after it', async () => {
  boot()
  stubUsage(reported({ input_tokens: 10, cost_usd: 0.42, partial: true }))
  mount()
  await waitFor(() => expect(said()).toBe('10 in · $0.42 (partial) provider-reported'))
})

it('a cost below a cent is not rounded to a lie', async () => {
  boot()
  stubUsage(reported({ cost_usd: 0.0042 }))
  mount()
  await waitFor(() => expect(said()).toBe('$0.0042 provider-reported'))
})

it('the title says provider-reported and not a bill, with cache read, write and reasoning apart', async () => {
  boot()
  stubUsage(
    reported({
      input_tokens: 1,
      cache_read_tokens: 30000,
      cache_write_tokens: 10000,
      reasoning_tokens: 4321,
      cost_usd: 0.42,
    }),
  )
  mount()
  await waitFor(() => expect(line()).not.toBeNull())
  const title = line()?.getAttribute('title') ?? ''
  expect(title).toContain('provider-reported')
  expect(title).toContain('not a bill')
  expect(title).toContain('Cache read 30,000')
  expect(title).toContain('cache write 10,000')
  expect(title).toContain('reasoning 4,321')
  expect(title).not.toContain('lower bound')
})

it('the title leaves out what the provider did not report, and a partial cost says it is a lower bound', async () => {
  boot()
  stubUsage(reported({ cache_read_tokens: 5, cost_usd: 1, partial: true }))
  mount()
  await waitFor(() => expect(line()).not.toBeNull())
  const title = line()?.getAttribute('title') ?? ''
  expect(title).toContain('Cache read 5')
  expect(title).not.toContain('write')
  expect(title).not.toContain('easoning')
  expect(title).toContain('Some model costs were unknown; the cost is a lower bound.')
})

it('every value is one text node: no markup of its own', async () => {
  boot()
  stubUsage(reported({ input_tokens: 1, cost_usd: 1 }))
  mount()
  await waitFor(() => expect(line()).not.toBeNull())
  expect(line()?.children).toHaveLength(0)
  expect(line()?.childNodes).toHaveLength(1)
  expect(line()?.firstChild?.nodeType).toBe(Node.TEXT_NODE)
  expect(line()?.tagName).toBe('P')
})

// --- when nothing is drawn ---------------------------------------------------------------------

it('supported:false draws nothing and later idles make no further read on that mount', async () => {
  boot()
  const calls = stubUsage(json(200, { supported: false }), reported({ input_tokens: 9 }))
  const view = mount({ state: 'busy' })
  await waitFor(() => expect(calls).toHaveLength(1))
  await settle()
  expect(line()).toBeNull()
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  view.rerender(<SessionUsage sessionId="s1" state="busy" />)
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  await settle()
  expect(calls).toHaveLength(1)
  expect(line()).toBeNull()
})

it('a usage-less answer draws nothing', async () => {
  boot()
  const calls = stubUsage(json(200, { supported: true }))
  mount()
  await waitFor(() => expect(calls).toHaveLength(1))
  await settle()
  expect(line()).toBeNull()
})

it('an answer that reports no figure at all draws nothing', async () => {
  boot()
  const calls = stubUsage(reported())
  mount()
  await waitFor(() => expect(calls).toHaveLength(1))
  await settle()
  expect(line()).toBeNull()
})

it.each([
  ['404', json(404, { error: { code: 'not_found', message: 'no such session SECRET_TEXT' } })],
  ['502', json(502, { error: { code: 'provider_error', message: 'provider SECRET_TEXT failed' } })],
  ['network', new Error('boom SECRET_TEXT')],
])('a %s failure draws nothing, no error text and no console output', async (_name, failure) => {
  boot()
  const spies = (['log', 'info', 'warn', 'error', 'debug'] as const).map((m) => vi.spyOn(console, m).mockImplementation(() => {}))
  const calls = stubUsage(failure)
  mount()
  await waitFor(() => expect(calls).toHaveLength(1))
  await settle()
  expect(line()).toBeNull()
  expect(document.body.textContent).not.toContain('SECRET_TEXT')
  expect(document.querySelector('[role="alert"]')).toBeNull()
  for (const spy of spies) expect(spy).not.toHaveBeenCalled()
})

// --- when it reads -----------------------------------------------------------------------------

it('reads once on open, none while running, and one more on running to idle', async () => {
  boot()
  const calls = stubUsage(reported({ input_tokens: 1 }), reported({ input_tokens: 2 }))
  const view = mount({ state: 'idle' })
  await waitFor(() => expect(said()).toBe('1 in'))
  expect(calls).toHaveLength(1)
  view.rerender(<SessionUsage sessionId="s1" state="busy" />)
  await settle()
  expect(calls).toHaveLength(1)
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  await waitFor(() => expect(said()).toBe('2 in'))
  expect(calls).toHaveLength(2)
  expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions/s1/usage', '/api/v1/sessions/s1/usage'])
})

it('a status that first appears as idle is not a finished run', async () => {
  boot()
  const calls = stubUsage(reported({ input_tokens: 1 }), reported({ input_tokens: 2 }))
  const view = mount({ state: undefined })
  await waitFor(() => expect(calls).toHaveLength(1))
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  await settle()
  expect(calls).toHaveLength(1)
})

it('an older answer is ignored once a newer read has been asked for', async () => {
  boot()
  const first = gate()
  const second = gate()
  const calls = stubUsage(first, second)
  const view = mount({ state: 'busy' })
  await waitFor(() => expect(calls).toHaveLength(1))
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  await waitFor(() => expect(calls).toHaveLength(2))
  await openGate(() => second.open({ supported: true, usage: { source: 'session_total', partial: false, input_tokens: 2 } }))
  await waitFor(() => expect(said()).toBe('2 in'))
  await openGate(() => first.open({ supported: true, usage: { source: 'session_total', partial: false, input_tokens: 1 } }))
  expect(said()).toBe('2 in')
})

it('a session change discards the old answer and shows nothing until the new one arrives', async () => {
  boot()
  const old = gate()
  const next = gate()
  const calls = stubUsage(reported({ input_tokens: 1 }), old, next)
  const view = mount({ sessionId: 's1', state: 'idle' })
  await waitFor(() => expect(said()).toBe('1 in'))
  view.rerender(<SessionUsage sessionId="s2" state="idle" />)
  await waitFor(() => expect(calls).toHaveLength(2))
  expect(line()).toBeNull()
  expect(calls[1]?.url).toBe('/api/v1/sessions/s2/usage')
  view.rerender(<SessionUsage sessionId="s3" state="idle" />)
  await waitFor(() => expect(calls).toHaveLength(3))
  await openGate(() => old.open({ supported: true, usage: { source: 'session_total', partial: false, input_tokens: 99 } }))
  expect(line()).toBeNull()
  await openGate(() => next.open({ supported: true, usage: { source: 'session_total', partial: false, input_tokens: 3 } }))
  await waitFor(() => expect(said()).toBe('3 in'))
})

it('a failed refetch hides the line instead of keeping the last good value', async () => {
  boot()
  const calls = stubUsage(reported({ input_tokens: 1 }), json(502, { error: { code: 'provider_error', message: 'x' } }))
  const view = mount({ state: 'busy' })
  await waitFor(() => expect(said()).toBe('1 in'))
  view.rerender(<SessionUsage sessionId="s1" state="idle" />)
  await waitFor(() => expect(calls).toHaveLength(2))
  await waitFor(() => expect(line()).toBeNull())
})

it('the token is only in the Authorization header', async () => {
  boot()
  const calls = stubUsage(reported({ input_tokens: 1 }))
  mount()
  await waitFor(() => expect(calls).toHaveLength(1))
  expect(calls[0]?.headers.get('Authorization')).toMatch(/^Bearer /)
  expect(calls[0]?.url).not.toMatch(/aud1t-t0ken_value/)
  expect(calls[0]?.method).toBe('GET')
})
