import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import type { MessagesResponse } from '../api/client'
import { json } from '../test/fetch'
import { boot, gate, one, openGate } from '../test/harness'
import { Transcript } from './Transcript'

const S1 = one()

type Msg = MessagesResponse['messages'][number]
type Part = Msg['parts'][number]

const text = (t: string): Part => ({ type: 'text', text: t, truncated: false })
const reasoning = (t: string): Part => ({ type: 'reasoning', text: t, truncated: false })
const other: Part = { type: 'other', truncated: false }
const msg = (id: string, role: Msg['role'], time: number, ...parts: Part[]): Msg => ({ id, role, time, parts })
const reply = (...messages: Msg[]): Response => json(200, { messages, truncated: false } satisfies MessagesResponse)

const openTranscript = async () => {
  await userEvent.click(screen.getByText('Transcript'))
}
const panel = () => screen.getByText('Transcript').closest('details') as HTMLDetailsElement

// the same format the component promises: a local clock, hours and minutes
const clock = (ms: number) => new Date(ms).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })

it('transcript: a closed section makes no request', async () => {
  const { calls } = boot()
  render(<Transcript session={S1} />)
  expect(panel().open).toBe(false)
  expect(calls).toHaveLength(0)
})

it('transcript: the first open requests once with the default limit and shows a loading state', async () => {
  const held = gate()
  const { calls } = boot(held)
  render(<Transcript session={S1} />)
  await openTranscript()
  expect(screen.getByText('Reading the transcript…')).toBeTruthy()
  await openGate(() => held.open({ messages: [msg('m1', 'user', 1_700_000_000_000, text('hello'))], truncated: false }))
  await waitFor(() => expect(screen.getByText('hello')).toBeTruthy())
  // no limit in the URL: the Node's default applies, and nothing but the path names the session
  expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions/s1/messages'])
  expect(screen.queryByText('Reading the transcript…')).toBeNull()
})

it('transcript: closing and opening again does not read twice', async () => {
  const { calls } = boot(reply(msg('m1', 'user', 1, text('hello'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('hello')).toBeTruthy())
  await openTranscript() // close
  await openTranscript() // open
  expect(calls).toHaveLength(1)
  expect(screen.getByText('hello')).toBeTruthy()
})

it('transcript: each message shows its role and a local time, the text part in an open <pre>', async () => {
  const t1 = 1_700_000_000_000
  const t2 = 1_700_000_360_000
  boot(reply(msg('m1', 'user', t1, text('fix the build')), msg('m2', 'assistant', t2, text('done'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('fix the build')).toBeTruthy())

  const items = Array.from(panel().querySelectorAll('li'))
  expect(items).toHaveLength(2)
  expect(within(items[0] as HTMLElement).getByText('user')).toBeTruthy()
  expect(within(items[0] as HTMLElement).getByText(clock(t1))).toBeTruthy()
  expect(within(items[1] as HTMLElement).getByText('assistant')).toBeTruthy()
  const pre = screen.getByText('fix the build')
  expect(pre.tagName).toBe('PRE')
  // an open <pre>: its nearest disclosure is the (open) Transcript panel itself, not a closed one
  expect(pre.closest('details')).toBe(panel())
  expect(panel().open).toBe(true)
})

it('transcript: a reasoning part sits in its own closed <details> "Thinking", its text in a <pre> inside', async () => {
  boot(reply(msg('m1', 'assistant', 1, reasoning('weighing the options'), text('answer'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('answer')).toBeTruthy())

  const summary = screen.getByText('Thinking', { selector: 'summary' })
  const details = summary.closest('details') as HTMLDetailsElement
  expect(details).not.toBe(panel())
  expect(details.open).toBe(false)
  expect(details.hasAttribute('open')).toBe(false)
  const pre = within(details).getByText('weighing the options')
  expect(pre.tagName).toBe('PRE')
  // it is not also painted in an open <pre> outside that disclosure
  expect(screen.getAllByText('weighing the options')).toHaveLength(1)
  expect(screen.getByText('answer').closest('details')).toBe(panel())
})

it('transcript: opening "Thinking" shows the reasoning as literal text', async () => {
  boot(reply(msg('m1', 'assistant', 1, reasoning('line one\nline <two>'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  const summary = await screen.findByText('Thinking', { selector: 'summary' })
  await userEvent.click(summary)
  const details = summary.closest('details') as HTMLDetailsElement
  expect(details.open).toBe(true)
  expect(details.querySelector('pre')?.textContent).toBe('line one\nline <two>')
})

it('transcript: an other part renders a neutral placeholder and no payload', async () => {
  boot(reply(msg('m1', 'assistant', 1, other, text('after'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('after')).toBeTruthy())
  expect(screen.getByText('[other]')).toBeTruthy()
  expect(screen.getByText('[other]').closest('pre')).toBeNull()
})

it('transcript: markup in text and reasoning parts stays literal, no element is made from it', async () => {
  const bad = '<img src=x onerror=alert(1)>'
  boot(reply(msg('m1', 'assistant', 1, text(bad), reasoning(bad))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getAllByText(bad)).toHaveLength(2))
  expect(document.querySelector('img')).toBeNull()
  expect(panel().querySelectorAll('[onerror]')).toHaveLength(0)
})

it('transcript: a server-side [scrubbed] shows as is, and a planted secret that never left the server is absent', async () => {
  boot(reply(msg('m1', 'assistant', 1, text('token is [scrubbed] now'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('token is [scrubbed] now')).toBeTruthy())
  expect(document.body.textContent).not.toContain('hunter2-planted')
})
