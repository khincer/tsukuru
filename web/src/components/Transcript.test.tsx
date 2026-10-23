import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import type { MessagesResponse } from '../api/client'
import { json } from '../test/fetch'
import { boot, gate, one, openGate, TOKEN } from '../test/harness'
import { Transcript } from './Transcript'

const S1 = one()
const S2 = one({ id: 's2' })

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

const NOTICE = 'Secrets in tool input and output may not be fully redacted.'
const CUT = 'Older messages or long parts were cut — this is not the whole transcript.'
const refresh = () => userEvent.click(screen.getByRole('button', { name: /refresh/i }))
const page = (truncated: boolean, ...messages: Msg[]): Response => json(200, { messages, truncated } satisfies MessagesResponse)
const unavailable = () => json(502, { error: { code: 'provider_error', message: 'provider call failed' } })

it('transcript: an open section says secrets in tool input and output may not be fully redacted, as plain info', async () => {
  boot(reply(msg('m1', 'user', 1, text('hello'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('hello')).toBeTruthy())
  const note = screen.getByText(NOTICE)
  expect(note.textContent).toContain('tool input and output')
  // information, not a demand: no alert role, and not the accent class that asks the operator to act
  expect(note.className).toBe('meta')
  expect(note.closest('[role="alert"]')).toBeNull()
  expect(panel().querySelector('.notice')).toBeNull()
})

it('transcript: the cut notice shows when the response was truncated', async () => {
  boot(page(true, msg('m1', 'user', 1, text('newest'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  const note = await screen.findByText(CUT)
  expect(note.className).toBe('meta')
  expect(note.closest('[role="alert"]')).toBeNull()
})

it('transcript: no cut notice when the response was whole', async () => {
  boot(page(false, msg('m1', 'user', 1, text('everything'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('everything')).toBeTruthy())
  expect(screen.queryByText(CUT)).toBeNull()
})

it('transcript: Refresh reads again and the new answer replaces the old one', async () => {
  const { calls } = boot(reply(msg('m1', 'user', 1, text('first'))), reply(msg('m2', 'user', 2, text('second'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('first')).toBeTruthy())
  await refresh()
  await waitFor(() => expect(screen.getByText('second')).toBeTruthy())
  expect(screen.queryByText('first')).toBeNull()
  expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions/s1/messages', '/api/v1/sessions/s1/messages'])
})

it('transcript: a slow first answer never overwrites the newer one Refresh asked for', async () => {
  const a = gate()
  const b = gate()
  const { calls } = boot(a, b)
  render(<Transcript session={S1} />)
  await openTranscript()
  await refresh()
  expect(calls).toHaveLength(2)
  await openGate(() => b.open({ messages: [msg('mb', 'assistant', 2, text('from B'))], truncated: false }))
  await waitFor(() => expect(screen.getByText('from B')).toBeTruthy())
  await openGate(() => a.open({ messages: [msg('ma', 'assistant', 1, text('from A'))], truncated: false }))
  expect(screen.getByText('from B')).toBeTruthy()
  expect(screen.queryByText('from A')).toBeNull()
})

it('transcript: an answer for the previous session is discarded when the session changes while it is pending', async () => {
  const old = gate()
  const next = gate()
  const { calls } = boot(old, next)
  const { rerender } = render(<Transcript session={S1} />)
  await openTranscript()
  rerender(<Transcript session={S2} />)
  await waitFor(() => expect(calls).toHaveLength(2))
  expect(calls[1]?.url).toBe('/api/v1/sessions/s2/messages')
  await openGate(() => old.open({ messages: [msg('m1', 'user', 1, text('s1 talk'))], truncated: false }))
  expect(screen.queryByText('s1 talk')).toBeNull()
  await openGate(() => next.open({ messages: [msg('m2', 'user', 2, text('s2 talk'))], truncated: false }))
  await waitFor(() => expect(screen.getByText('s2 talk')).toBeTruthy())
  expect(screen.queryByText('s1 talk')).toBeNull()
})

it('transcript: a failure of the previous session is not painted under the new one', async () => {
  const old = gate()
  const next = gate()
  boot(old, next)
  const { rerender } = render(<Transcript session={S1} />)
  await openTranscript()
  rerender(<Transcript session={S2} />)
  await openGate(() => old.open({ error: { code: 'provider_error', message: 'provider call failed' } }, 502))
  expect(screen.queryByText(/The agent provider is unavailable/)).toBeNull()
  await openGate(() => next.open({ messages: [msg('m2', 'user', 2, text('s2 talk'))], truncated: false }))
  await waitFor(() => expect(screen.getByText('s2 talk')).toBeTruthy())
})

it('transcript: a session change also drops the previous session problem', async () => {
  const next = gate()
  boot(unavailable(), next)
  const { rerender } = render(<Transcript session={S1} />)
  await openTranscript()
  await screen.findByText(/The agent provider is unavailable/)
  rerender(<Transcript session={S2} />)
  await waitFor(() => expect(screen.queryByText(/The agent provider is unavailable/)).toBeNull())
  expect(screen.getByText('Reading the transcript…')).toBeTruthy()
})

it('transcript: a session change drops the old messages while the new ones load', async () => {
  const next = gate()
  boot(reply(msg('m1', 'user', 1, text('belongs to s1'))), next)
  const { rerender } = render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('belongs to s1')).toBeTruthy())
  rerender(<Transcript session={S2} />)
  await waitFor(() => expect(screen.queryByText('belongs to s1')).toBeNull())
  expect(screen.getByText('Reading the transcript…')).toBeTruthy()
  await openGate(() => next.open({ messages: [msg('m2', 'user', 2, text('belongs to s2'))], truncated: false }))
  await waitFor(() => expect(screen.getByText('belongs to s2')).toBeTruthy())
})

it('transcript: a failed read says so in fixed words, with no token, no URL and no console output', async () => {
  const spies = (['log', 'info', 'warn', 'error', 'debug'] as const).map((k) => vi.spyOn(console, k).mockImplementation(() => {}))
  boot(unavailable())
  render(<Transcript session={S1} />)
  await openTranscript()
  const problem = await screen.findByText(/The agent provider is unavailable/)
  expect(problem.className).toBe('problem')
  expect(problem.textContent).toContain('provider call failed')
  expect(document.body.textContent).not.toContain(TOKEN)
  expect(document.body.textContent).not.toContain('/api/v1')
  for (const s of spies) expect(s).not.toHaveBeenCalled()
  vi.restoreAllMocks()
})

it('transcript: a network failure reads "Cannot reach the Node." and the loading line is gone', async () => {
  boot(new Error('connect ECONNREFUSED 127.0.0.1:1234?token=leak'))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('Cannot reach the Node.')).toBeTruthy())
  // loading is derived from "no answer and no failure", so it cannot outlive the failure
  expect(screen.queryByText('Reading the transcript…')).toBeNull()
  expect(document.body.textContent).not.toContain('ECONNREFUSED')
  expect(document.body.textContent).not.toContain('leak')
})

it('transcript: a failing read stays refreshable and the next success clears the problem', async () => {
  boot(unavailable(), reply(msg('m1', 'user', 1, text('back'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await screen.findByText(/The agent provider is unavailable/)
  await refresh()
  await waitFor(() => expect(screen.getByText('back')).toBeTruthy())
  expect(screen.queryByText(/The agent provider is unavailable/)).toBeNull()
})

it('transcript: a failed refresh keeps the last good transcript beside the problem', async () => {
  boot(reply(msg('m1', 'user', 1, text('kept'))), unavailable())
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('kept')).toBeTruthy())
  await refresh()
  await screen.findByText(/The agent provider is unavailable/)
  expect(screen.getByText('kept')).toBeTruthy()
})

it('transcript: closing while the first read is pending and opening again reads once more, not never', async () => {
  const first = gate()
  const { calls } = boot(first, reply(msg('m1', 'user', 1, text('second try'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await openTranscript() // close
  await openTranscript() // open
  await waitFor(() => expect(screen.getByText('second try')).toBeTruthy())
  expect(calls).toHaveLength(2)
  await openGate(() => first.open({ messages: [msg('m0', 'user', 0, text('abandoned'))], truncated: false }))
  expect(screen.queryByText('abandoned')).toBeNull()
})

const tool = (name: string, status: string, input: string, output: string, truncated = false): Part => ({
  type: 'tool',
  tool: { name, status, input, output },
  truncated,
})

it('transcript: a tool part shows a "name — status" line', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('bash', 'completed', '{"cmd":"ls"}', 'a.txt'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  const line = await screen.findByText('bash — completed')
  // the line is information, not a disclosure and not code
  expect(line.className).toBe('meta')
  expect(line.closest('pre')).toBeNull()
  expect(line.closest('summary')).toBeNull()
})

it('transcript: tool input and output live in a closed nested <details> "Input and output", each in a <pre>', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('bash', 'completed', '{"cmd":"ls"}', 'a.txt'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  const summary = await screen.findByText('Input and output', { selector: 'summary' })
  const details = summary.closest('details') as HTMLDetailsElement
  expect(details).not.toBe(panel())
  expect(details.open).toBe(false)
  expect(details.hasAttribute('open')).toBe(false)
  const pres = Array.from(details.querySelectorAll('pre'))
  expect(pres.map((p) => p.textContent)).toEqual(['{"cmd":"ls"}', 'a.txt'])
  // nothing of it outside the closed disclosure
  expect(screen.getAllByText('a.txt')).toHaveLength(1)
})

it('transcript: opening "Input and output" shows both as literal text', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('edit', 'error', 'in <a>\nline 2', 'out <b>'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  const summary = await screen.findByText('Input and output', { selector: 'summary' })
  await userEvent.click(summary)
  const details = summary.closest('details') as HTMLDetailsElement
  expect(details.open).toBe(true)
  expect(Array.from(details.querySelectorAll('pre')).map((p) => p.textContent)).toEqual(['in <a>\nline 2', 'out <b>'])
})

it('transcript: a tool part with empty input and output still draws its line, not an empty box', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('todo', 'running', '', ''))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await screen.findByText('todo — running')
  expect(panel().querySelectorAll('pre')).toHaveLength(0)
  expect(screen.queryByText('Input and output')).toBeNull()
})

it('transcript: a tool part without its payload reads as [other], never as a crash', async () => {
  boot(reply(msg('m1', 'assistant', 1, { type: 'tool', truncated: false }, text('after'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('after')).toBeTruthy())
  expect(screen.getByText('[other]')).toBeTruthy()
})

it('transcript: a cut text part shows "(cut)" and a whole one does not', async () => {
  boot(reply(msg('m1', 'assistant', 1, { ...text('long'), truncated: true }, text('short'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('short')).toBeTruthy())
  expect(screen.getAllByText('(cut)')).toHaveLength(1)
  const mark = screen.getByText('(cut)')
  expect(mark.className).toBe('meta')
  // the marker sits next to the part it belongs to, in the same message
  expect(mark.previousElementSibling?.textContent).toBe('long')
})

it('transcript: a cut reasoning part shows "(cut)" inside its Thinking disclosure', async () => {
  boot(reply(msg('m1', 'assistant', 1, { ...reasoning('musing'), truncated: true })))
  render(<Transcript session={S1} />)
  await openTranscript()
  const summary = await screen.findByText('Thinking', { selector: 'summary' })
  expect(within(summary.closest('details') as HTMLElement).getByText('(cut)')).toBeTruthy()
})

it('transcript: a cut tool part shows "(cut)" inside its Input and output disclosure', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('bash', 'completed', 'in', 'out', true), tool('ls', 'completed', 'i2', 'o2'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await screen.findByText('ls — completed')
  expect(screen.getAllByText('(cut)')).toHaveLength(1)
  const first = screen.getAllByText('Input and output', { selector: 'summary' })[0] as HTMLElement
  expect(within(first.closest('details') as HTMLElement).getByText('(cut)')).toBeTruthy()
})

it('transcript: markup in tool name, input and output stays literal, no element is made from it', async () => {
  const bad = '<img src=x onerror=alert(1)>'
  boot(reply(msg('m1', 'assistant', 1, tool(bad, 'completed', bad, bad))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getAllByText(bad, { exact: false }).length).toBeGreaterThan(0))
  expect(document.querySelector('img')).toBeNull()
  expect(panel().querySelectorAll('[onerror]')).toHaveLength(0)
  expect(screen.getAllByText(bad)).toHaveLength(2) // input and output, each in its own <pre>
})

it('transcript: a server-side [scrubbed] tool input shows as is, and a planted secret is absent', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('curl', 'completed', '{"password":"[scrubbed]"}', 'ok'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await screen.findByText('curl — completed')
  expect(screen.getByText('{"password":"[scrubbed]"}').tagName).toBe('PRE')
  expect(document.body.textContent).not.toContain('hunter2-planted')
})

it('transcript: two messages with the same provider id are both drawn, with no key warning', async () => {
  const spy = vi.spyOn(console, 'error').mockImplementation(() => {})
  boot(reply(msg('dup', 'user', 1, text('one')), msg('dup', 'assistant', 2, text('two'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await waitFor(() => expect(screen.getByText('two')).toBeTruthy())
  expect(screen.getByText('one')).toBeTruthy()
  expect(spy).not.toHaveBeenCalled()
  vi.restoreAllMocks()
})

it('transcript: a tool part with only an output draws one <pre>, not an empty one for the input', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('ls', 'completed', '', 'only out'))))
  render(<Transcript session={S1} />)
  await openTranscript()
  const summary = await screen.findByText('Input and output', { selector: 'summary' })
  const pres = Array.from((summary.closest('details') as HTMLElement).querySelectorAll('pre'))
  expect(pres.map((p) => p.textContent)).toEqual(['only out'])
})

it('transcript: a cut tool part with nothing left to show still says it was cut', async () => {
  boot(reply(msg('m1', 'assistant', 1, tool('ls', 'completed', '', '', true))))
  render(<Transcript session={S1} />)
  await openTranscript()
  await screen.findByText('ls — completed')
  expect(screen.getByText('(cut)')).toBeTruthy()
})
