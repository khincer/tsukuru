import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { json, stubSide } from '../test/fetch'
import { gate, openGate, stubQueuedFetch, TOKEN } from '../test/harness'
import { setToken } from '../token/token'
import { NewSessionSheet, START_ERRORS } from './NewSession'

const PROVIDERS = () => json(200, {
  providers: [
    { name: 'claude', status: 'available', version: '2.1.320' },
    { name: 'opencode', status: 'unavailable', reason: 'not reachable' },
  ],
})

beforeEach(() => setToken(TOKEN))
afterEach(() => vi.unstubAllGlobals())

const show = (over: { onCancel?: () => void; onStarted?: (id: string) => void | Promise<void> } = {}) =>
  render(<NewSessionSheet projectId="p1" onCancel={over.onCancel ?? (() => {})} onStarted={over.onStarted ?? (() => {})} />)

it('is a labelled dialog that lists the providers, the unavailable ones greyed out with their reason', async () => {
  stubQueuedFetch()
  stubSide({ providers: [PROVIDERS()] })
  show()

  const sheet = screen.getByRole('dialog', { name: 'New session' })
  const claude = await within(sheet).findByRole('radio', { name: /Claude/ })
  const opencode = within(sheet).getByRole('radio', { name: /OpenCode/ })
  expect(claude).toBeEnabled()
  expect(claude).toBeChecked()
  expect(opencode).toBeDisabled()
  expect(within(sheet).getByText('not reachable')).toBeInTheDocument()
})

it('Start waits for a prompt that is more than whitespace', async () => {
  stubQueuedFetch()
  stubSide({ providers: [PROVIDERS()] })
  const u = userEvent.setup()
  show()

  await screen.findByRole('radio', { name: /Claude/ })
  const start = screen.getByRole('button', { name: 'Start' })
  expect(start).toBeDisabled()
  await u.type(screen.getByRole('textbox', { name: 'First prompt' }), '   ')
  expect(start).toBeDisabled()
  await u.type(screen.getByRole('textbox', { name: 'First prompt' }), 'fix the build')
  expect(start).toBeEnabled()
})

it('Start sends one request with an Idempotency-Key, stays disabled in flight, then opens the session', async () => {
  const reply = gate()
  const calls = stubQueuedFetch(reply)
  stubSide({ providers: [PROVIDERS()] })
  const onStarted = vi.fn()
  const u = userEvent.setup()
  show({ onStarted })

  await screen.findByRole('radio', { name: /Claude/ })
  await u.type(screen.getByRole('textbox', { name: 'First prompt' }), 'fix the build')
  await u.click(screen.getByRole('button', { name: 'Start' }))
  expect(screen.getByRole('button', { name: 'Starting…' })).toBeDisabled()
  await u.click(screen.getByRole('button', { name: 'Starting…' }))

  await openGate(() => reply.open({ session_id: 'ses_9' }, 202))
  await waitFor(() => expect(onStarted).toHaveBeenCalledWith('ses_9'))
  expect(calls).toHaveLength(1)
  expect([calls[0]?.method, calls[0]?.url]).toEqual(['POST', '/api/v1/projects/p1/sessions'])
  expect(JSON.parse(calls[0]?.body ?? '')).toEqual({ provider: 'claude', prompt: 'fix the build' })
  expect(calls[0]?.headers.get('Idempotency-Key')).toBeTruthy()
})

it.each(Object.entries(START_ERRORS))('a %s refusal shows fixed text, never the Node message', async (code, text) => {
  const status = { provider_unavailable: 409, unknown_project: 404, bad_request: 400, idempotency_key_reused: 422, provider_error: 502 }[code]
  stubQueuedFetch(json(status ?? 400, { error: { code, message: 'SECRET node detail' } }))
  stubSide({ providers: [PROVIDERS()] })
  const u = userEvent.setup()
  show()

  await screen.findByRole('radio', { name: /Claude/ })
  await u.type(screen.getByRole('textbox', { name: 'First prompt' }), 'go')
  await u.click(screen.getByRole('button', { name: 'Start' }))

  expect(await screen.findByRole('alert')).toHaveTextContent(text)
  expect(screen.queryByText(/SECRET/)).toBeNull()
  // the prompt survives a refusal, so the operator can try again without retyping it
  expect(screen.getByRole('textbox', { name: 'First prompt' })).toHaveValue('go')
  expect(screen.getByRole('button', { name: 'Start' })).toBeEnabled()
})

it('Cancel and Escape both close the sheet without a request', async () => {
  const calls = stubQueuedFetch()
  stubSide({ providers: [PROVIDERS()] })
  const onCancel = vi.fn()
  const u = userEvent.setup()
  show({ onCancel })

  await screen.findByRole('radio', { name: /Claude/ })
  await u.click(screen.getByRole('button', { name: 'Cancel' }))
  await u.keyboard('{Escape}')
  expect(onCancel).toHaveBeenCalledTimes(2)
  expect(calls).toHaveLength(0)
})

it('with no provider available, Start stays disabled and the sheet says why', async () => {
  stubQueuedFetch()
  stubSide({ providers: [json(200, { providers: [{ name: 'claude', status: 'unavailable', reason: 'unsupported version' }] })] })
  const u = userEvent.setup()
  show()

  expect(await screen.findByText('No provider can start a session right now.')).toBeInTheDocument()
  await u.type(screen.getByRole('textbox', { name: 'First prompt' }), 'go')
  expect(screen.getByRole('button', { name: 'Start' })).toBeDisabled()
})
