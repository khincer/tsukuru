import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import type { components } from '../api/schema'
import type { State } from '../state/reducer'
import { json, stubSide, stubUsage } from '../test/fetch'
import { approvalsFor, boot, fold, gate, one, openGate, snap, statusEvent, TOKEN } from '../test/harness'
import { lastSocket } from '../test/mockws'
import { App } from './App'
import { RESTARTED } from './session'
import type { GitStatus } from '../api/client'
import { commandTraces } from '../state/trace'
import { ChangesTab, CommandTrace, describeApproval, replyNote, SessionScreen } from './SessionScreen'

type Event = components['schemas']['Event']
type CommandState = components['schemas']['CommandState']
type Command = State['commands'][string]

const S1 = one()
const S2 = one({ id: 's2', project_id: 'p2', title: 'billing work' })

// The suite talks to the component in two modes. Most rows render it directly, which is the only way
// to hand it an event list the reducer would never produce (a duplicate seq, another session's
// frames). The two routing rows go through App instead, because "the history arrives from seq 0" is
// a property of the shell, not of a component.

// The envelope is what identifies the session (commands/service.go stamps it on every append), and
// the payload raw is the provider's own SSE body, verbatim.
const frame = (
  seq: number,
  type: string,
  sessionId: string,
  payload: Record<string, unknown> = {},
): Event => ({ seq, ts: '2026-01-01T19:42:00Z', type, session_id: sessionId, payload }) as Event

const prompt = (seq: number, sessionId: string, text: string) =>
  frame(seq, 'node.prompt', sessionId, { session_id: sessionId, text })

// The rows need a body the feed actually shows, so they use a provider event: payload.raw is the
// one field rendered as text, and node.prompt has no raw at all.
const note = (seq: number, sessionId: string, message: string) =>
  frame(seq, 'provider.session.error', sessionId, { session_id: sessionId, raw: { message } })

const asked = (seq: number, sessionId: string, raw: Record<string, unknown>) =>
  frame(seq, 'provider.permission.asked', sessionId, {
    session_id: sessionId,
    permission_id: 'per_1',
    raw,
  })

const transition = (seq: number, commandId: string, sessionId: string, state: CommandState, extra: object = {}) =>
  frame(seq, 'command.transitioned', sessionId, {
    command_id: commandId,
    kind: 'reply_permission',
    state,
    permission_id: 'per_1',
    ...extra,
  })

const idle = (seq: number, sessionId = 's1') =>
  frame(seq, 'provider.session.status', sessionId, {
    session_id: sessionId,
    raw: { status: { type: 'idle' } },
  })

const busy = (seq: number, sessionId = 's1') =>
  frame(seq, 'provider.session.status', sessionId, {
    session_id: sessionId,
    raw: { status: { type: 'busy' } },
  })

const statusOf = (sessionId: string, value: string): State['status'] => ({
  [sessionId]: { value, seq: 1 },
})

const view = ({
  session = S1,
  events = [],
  status = {},
  commands = {},
  approvals = [],
  refetch = () => {},
  projectName,
}: {
  session?: components['schemas']['Session']
  events?: Event[]
  status?: State['status']
  commands?: Record<string, Command>
  approvals?: components['schemas']['Approval'][]
  refetch?: () => void
  projectName?: string
}) => ({ session, events, status, commands, approvals, refetch, projectName })

const show = (over: Parameters<typeof view>[0] = {}) => render(<SessionScreen {...view(over)} />)

// The feed and the status badge can repeat a word, so the outcome banner is read through its own
// container rather than by a bare word.
const inBanner = () => within(document.querySelector('.result') as HTMLElement)

const seqs = () => [...document.querySelectorAll('[data-seq]')].map((el) => el.getAttribute('data-seq'))

// The helpers above build an Event to RENDER, and the socket only ever receives the bytes the Node
// sent: one JSON text frame per event, per openapi.yaml and stream.ts's JSON.parse. Handing an object
// to `fold` type-errors, and at runtime coerces to "[object Object]" — which onFrame silently drops,
// so the row under test would never exist. `wire` is the one place that boundary is crossed.
const wire = (...events: Event[]): string[] => events.map((e) => JSON.stringify(e))

// --- approvals, prompt, abort --------------------------------------------------------------

type Approval = components['schemas']['Approval']

const approval = (over: Partial<Approval> = {}): Approval =>
  ({ permission_id: 'per_1', session_id: 's1', asked_seq: 1, ...over }) as Approval

// The pending snapshot, named by permission id: `approvalsFor` counts from per_0, and every B4 row
// is about a specific rule, so the id is the thing under test.
const pending = (asOf: number, ...ids: string[]) =>
  json(200, { as_of_seq: asOf, approvals: ids.map((permission_id) => approval({ permission_id })) })

const err = (status: number, message: string) => json(status, { error: { code: `e_${status}`, message } })

const replyRes = (state: string, reason?: string) =>
  json(200, { command_id: 'cmd_1', state, ...(reason ? { reason } : {}) })

const click = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }))
const card = () => document.querySelector('.approval') as HTMLElement
const send = () => screen.getByRole('button', { name: 'Send' })
const abortBtn = () => screen.getByRole('button', { name: 'Abort' })
const promptBox = () => screen.getByLabelText(/prompt/i)

// --- what the operator is shown -----------------------------------------------------------

it('describes what the agent wants, why, and what it touches', () => {
  const f = describeApproval(
    approval({
      raw: {
        tool: 'bash',
        command: 'npm run db:migrate',
        reason: 'Apply the migration created in the previous step.',
        cwd: 'services/billing-api',
        files: ['db/migrations/0042_add_invoices.sql'],
      },
    }),
  )
  expect(f.action).toBe('npm run db:migrate')
  expect(f.reason).toBe('Apply the migration created in the previous step.')
  expect(f.targets).toEqual(['services/billing-api', 'db/migrations/0042_add_invoices.sql'])
  expect(f.risk).toBe('elevated')
})

it('a destructive command is high risk, and says which word said so', () => {
  const f = describeApproval(approval({ raw: { tool: 'bash', command: 'rm -rf ./data' } }))
  expect(f.risk).toBe('high')
  expect(f.markers).toEqual(['rm -rf'])
})

it('a read is routine, so a card is not all alarm', () => {
  expect(describeApproval(approval({ raw: { tool: 'read', command: 'cat README.md' } })).risk).toBe('routine')
})

const v2 = (resources: unknown, action: unknown = 'shell') =>
  approval({ raw: { action, id: 'per_1', resources, save: [], sessionID: 'ses_1', source: {} } })

it('an OpenCode 2.x shell request is judged on its resources, not on the word shell', () => {
  const f = describeApproval(v2(['rm -rf /tmp/x']))
  expect(f.action).toBe('shell')
  expect(f.targets).toEqual(['rm -rf /tmp/x'])
  expect(f.risk).toBe('high')
  expect(f.markers).toEqual(['rm -rf'])
})

it('a harmless v2 resource keeps the existing heuristics verdict', () => {
  const f = describeApproval(v2(['ls']))
  expect(f.targets).toEqual(['ls'])
  expect(f.risk).toBe('routine')
})

it('with several v2 resources the most dangerous one decides', () => {
  const f = describeApproval(v2(['ls', 'git commit -m x', 'sudo reboot']))
  expect(f.risk).toBe('high')
  expect(f.markers).toEqual(['sudo'])
  expect(f.targets).toEqual(['ls', 'git commit -m x', 'sudo reboot'])
})

it('v2 resources with no dangerous word are elevated when one edits', () => {
  expect(describeApproval(v2(['ls', 'git commit -m x'])).risk).toBe('elevated')
})

it('empty or malformed v2 resources add nothing and stay as before', () => {
  expect(describeApproval(v2([])).risk).toBe('routine')
  expect(describeApproval(v2([], null)).risk).toBe('unknown')
  // A lone string is still shown and judged: hiding it would hide the command.
  expect(describeApproval(v2('rm -rf /')).risk).toBe('high')
  expect(describeApproval(v2([1, null, '  ', 'ls'])).targets).toEqual(['ls'])
})

it('resources alone, with no action word, still get judged', () => {
  expect(describeApproval(v2(['sudo ls'], null)).risk).toBe('high')
})

// The Raw the Claude adapter sends: action = tool name, resources = what the call touches, the
// native fields alongside. The judge reads only `action` and `resources`, so no Claude code exists.
const claude = (tool: string, input: Record<string, unknown>, resources?: string[]) =>
  approval({
    raw: {
      action: tool,
      ...(resources ? { resources } : {}),
      tool_name: tool,
      input,
      tool_use_id: 'toolu_01',
      description: 'Claude says what it wants to do',
      display_name: tool,
      permission_suggestions: [],
    },
  })

it('a Claude Bash rm -rf is high risk, judged on its resource', () => {
  const f = describeApproval(claude('Bash', { command: 'rm -rf build' }, ['rm -rf build']))
  expect(f.action).toBe('Bash')
  expect(f.targets).toEqual(['rm -rf build'])
  expect(f.risk).toBe('high')
  expect(f.markers).toEqual(['rm -rf'])
})

it('a Claude mcp__ tool with no resources is routine, not unknown and not an error', () => {
  const f = describeApproval(claude('mcp__x', { anything: 1 }))
  expect(f.action).toBe('mcp__x')
  expect(f.targets).toEqual([])
  expect(f.risk).toBe('routine')
})

it('a provider that described nothing is unknown, never invented', () => {
  // The fake provider sends permission.asked with no raw at all, so this is a real shape, not an edge.
  expect(describeApproval(approval())).toEqual({
    action: null,
    reason: null,
    targets: [],
    risk: 'unknown',
    markers: [],
  })
})

it('a non-terminal reply state reads as sent, however the Node spells it', () => {
  for (const state of ['REQUESTED', 'ACCEPTED', 'DISPATCHED', 'ACKNOWLEDGED', 'EXECUTING', 'SUCCEEDED']) {
    expect(replyNote(state as never)).toMatchObject({ tone: 'info' })
  }
  expect(replyNote('ACKNOWLEDGED').text).toMatch(/awaiting/i)
})

it('already_resolved is information and FAILED is a fault, with or without a reason', () => {
  expect(replyNote('REJECTED', 'already_resolved')).toMatchObject({ tone: 'info' })
  expect(replyNote('REJECTED', 'already_resolved').text).toMatch(/already resolved/i)
  expect(replyNote('FAILED', 'provider_failed')).toMatchObject({ tone: 'error' })
  expect(replyNote('FAILED', 'provider_failed').text).toMatch(/provider_failed/)
  expect(replyNote('FAILED')).toMatchObject({ tone: 'error' })
})

// --- the approval card --------------------------------------------------------------------

it('shows what will happen, the project, the risk and the full payload as text', () => {
  const raw = { tool: 'bash', command: 'rm -rf ./data', cwd: 'services/billing-api', why: 'the agent asked' }
  show({ approvals: [approval({ raw })], projectName: 'Champions Draw' })
  const c = card()

  expect(within(c).getByText('rm -rf ./data')).toBeInTheDocument()
  expect(within(c).getByText('the agent asked')).toBeInTheDocument()
  expect(within(c).getByText('Champions Draw')).toBeInTheDocument() // the affected project, by its Tsukuru name
  expect(within(c).getByText('src/web')).toBeInTheDocument() // the affected environment
  expect(within(c).getByText('high')).toBeInTheDocument()
  expect(within(c).getByText(/matched/i)).toHaveTextContent('rm -rf')
  // the payload is shown whole, never collapsed
  expect(c.querySelector('pre')?.textContent).toBe(JSON.stringify(raw, null, 2))
})

it('an approval the provider did not describe says so instead of inventing a command', () => {
  show({ approvals: [approval()] })
  const c = card()

  expect(within(c).getByText(/did not describe/i)).toBeInTheDocument()
  expect(c.querySelector('pre')).toBeNull()
  expect(within(c).getByRole('button', { name: 'Approve' })).toBeInTheDocument()
  expect(within(c).getByRole('button', { name: 'Reject' })).toBeInTheDocument()
})

it('lists only this session\'s approvals, and one card per rule', () => {
  show({ approvals: [approval(), approval({ permission_id: 'per_2' }), approval({ permission_id: 'per_9', session_id: 's2' })] })

  expect(document.querySelectorAll('.approval')).toHaveLength(2)
  expect(screen.getByText('per_1')).toBeInTheDocument()
  expect(screen.getByText('per_2')).toBeInTheDocument()
  expect(screen.queryByText('per_9')).toBeNull()
})

it('keeps a permission payload literal: the card builds no element from it', () => {
  const xss = '<img src=x onerror=alert(1)>'
  show({ approvals: [approval({ raw: { command: xss } })] })

  expect(screen.getByText(xss)).toBeInTheDocument()
  expect(document.querySelectorAll('img, script')).toHaveLength(0)
})

// --- the reply ----------------------------------------------------------------------------

it('Approve posts once, waits for the result, and the stream lands it with no reload', async () => {
  const answered = gate()
  const { calls, sockets } = boot(
    snap(0, [S1]),
    pending(1, 'per_1'),
    answered,
    pending(1, 'per_1'), // the command is queued, so the rule is still pending
    pending(3), // and gone once the transition lands
  )
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)
  await screen.findByRole('button', { name: 'Approve' })

  click('Approve')
  expect(screen.getByRole('button', { name: 'Approve' })).toBeDisabled()
  await openGate(() => answered.open({ command_id: 'cmd_1', state: 'ACKNOWLEDGED' }))

  expect(screen.getByText(/sent, awaiting/i)).toBeInTheDocument()
  expect(within(card()).getByText('per_1')).toBeInTheDocument()
  expect(calls.find((c) => c.url === '/api/v1/approvals/per_1/reply')?.body).toBe('{"reply":"once"}')

  await fold(lastSocket(sockets), ...wire(transition(2, 'cmd_1', 's1', 'SUCCEEDED'), idle(3)))

  // the rule is gone and the note with it: the banner is the outcome now
  await waitFor(() => expect(document.querySelectorAll('.approval')).toHaveLength(0))
  expect(screen.queryByText(/sent, awaiting/i)).toBeNull()
  expect(inBanner().getByText('SUCCEEDED')).toBeInTheDocument()
  expect(screen.getByText('idle')).toBeInTheDocument()
})

it('Reject posts reject, in the same shape', async () => {
  const { calls } = boot(replyRes('REJECTED'), pending(2))
  show({ approvals: [approval()] })

  click('Reject')
  await waitFor(() => expect(calls.some((c) => c.url.endsWith('/reply'))).toBe(true))
  expect(calls[0]?.body).toBe('{"reply":"reject"}')
})

it('already_resolved is information, not an error, and still refetches', async () => {
  const { calls } = boot(replyRes('REJECTED', 'already_resolved'), pending(2))
  const refetch = vi.fn()
  show({ approvals: [approval()], refetch })

  click('Approve')
  expect(await screen.findByText(/already resolved/i)).toBeInTheDocument()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(refetch).toHaveBeenCalledTimes(1)
  expect(calls.filter((c) => c.url.startsWith('/api/v1/approvals/') && !c.url.includes('state='))).toHaveLength(1)
})

it('a FAILED reply is announced, and the refetched list no longer holds the rule', async () => {
  boot(snap(0, [S1]), pending(1, 'per_1'), replyRes('FAILED', 'provider_failed'), pending(2))
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)
  await screen.findByRole('button', { name: 'Approve' })

  click('Approve')
  expect(await screen.findByRole('alert')).toHaveTextContent(/failed/i)
  // the card goes with the snapshot, and the note stays: the operator still needs to know what failed
  await waitFor(() => expect(document.querySelectorAll('.approval')).toHaveLength(0))
  expect(screen.getByRole('alert')).toHaveTextContent('per_1')
})

it('a 404 reply says not found and still refetches', async () => {
  const { calls } = boot(err(404, 'no such permission'), pending(2))
  const refetch = vi.fn()
  show({ approvals: [approval()], refetch })

  click('Approve')
  expect(await screen.findByRole('alert')).toHaveTextContent(/not found/i)
  expect(refetch).toHaveBeenCalledTimes(1)
})

it.each([400, 413, 415])('a %d reply shows the Node\'s own message, and still refetches', async (status) => {
  const refetch = vi.fn()
  boot(err(status, 'nope, not that'), pending(2))
  show({ approvals: [approval()], refetch })

  click('Approve')
  expect(await screen.findByRole('alert')).toHaveTextContent('nope, not that')
  expect(refetch).toHaveBeenCalledTimes(1)
})

it('a second click while a reply is in flight sends nothing', async () => {
  const held = gate()
  const { calls } = boot(held, pending(2))
  show({ approvals: [approval()] })

  const approve = screen.getByRole('button', { name: 'Approve' })
  fireEvent.click(approve)
  fireEvent.click(approve)
  fireEvent.click(screen.getByRole('button', { name: 'Reject' }))

  expect(calls.filter((c) => c.url.endsWith('/reply'))).toHaveLength(1)
  expect(approve).toBeDisabled()
  await openGate(() => held.open({ command_id: 'cmd_1', state: 'ACKNOWLEDGED' }))
  expect(screen.getByText(/sent, awaiting/i)).toBeInTheDocument()
})

it('a 401 reply tears the shell down and asks for the token again', async () => {
  boot(snap(0, [S1]), pending(1, 'per_1'), err(401, 'bad token'), err(401, 'bad token'))
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)
  await screen.findByRole('button', { name: 'Approve' })

  click('Approve')

  // the exact notice, so the row pins the teardown rather than one wording of it
  expect(await screen.findByText(RESTARTED)).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
})

it('a slower snapshot behind the one on screen is ignored', async () => {
  const shown = gate()
  const slower = gate()
  const { sockets } = boot(snap(0, [S1]), shown, slower)
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)
  await screen.findByText('i18n work')

  await openGate(() => shown.open({ as_of_seq: 10, approvals: [approval()] }))
  expect(screen.getByText('per_1')).toBeInTheDocument()

  // an asked event is what asks for a new snapshot, and this answer is one the stream outran
  await fold(lastSocket(sockets), ...wire(asked(1, 's1', {})))
  await openGate(() => slower.open({ as_of_seq: 8, approvals: [approval({ permission_id: 'per_9' })] }))

  expect(screen.getByText('per_1')).toBeInTheDocument()
  expect(screen.queryByText('per_9')).toBeNull()
})

// --- the prompt box -----------------------------------------------------------------------

it('Send posts the prompt verbatim and clears the box on 202', async () => {
  const { calls } = boot(json(202, {}))
  show({})

  await userEvent.type(promptBox(), 'hi')
  fireEvent.click(send())

  await waitFor(() => expect(promptBox()).toHaveValue(''))
  expect(calls[0]).toMatchObject({
    url: '/api/v1/sessions/s1/prompt',
    method: 'POST',
    body: '{"text":"hi"}',
  })
})

it('surrounding spaces are sent as typed, and whitespace alone is never sent', async () => {
  const { calls } = boot(json(202, {}))
  show({})

  expect(send()).toBeDisabled()
  await userEvent.type(promptBox(), '   ')
  expect(send()).toBeDisabled()
  fireEvent.click(send())
  expect(calls).toHaveLength(0)

  await userEvent.type(promptBox(), 'hi')
  fireEvent.click(send())
  await waitFor(() => expect(calls).toHaveLength(1))
  expect(calls[0]?.body).toBe('{"text":"   hi"}')
})

it('a 502 shows the error and keeps the text', async () => {
  const { calls } = boot(json(502, { error: { code: 'provider_failed', message: 'opencode timed out' } }))
  show({})

  await userEvent.type(promptBox(), 'hi')
  fireEvent.click(send())

  expect(await screen.findByRole('alert')).toHaveTextContent(/provider is unavailable/i)
  expect(promptBox()).toHaveValue('hi')
  expect(send()).not.toBeDisabled()
  expect(calls[0]?.url).not.toContain(TOKEN)
})

it('Send is disabled for the length of the request, and only clears once it lands', async () => {
  const held = gate()
  boot(held)
  show({})

  await userEvent.type(promptBox(), 'hi')
  fireEvent.click(send())
  expect(send()).toBeDisabled()
  expect(promptBox()).toHaveValue('hi') // still the operator's, not sent-and-forgotten

  await openGate(() => held.open({}, 202))
  expect(promptBox()).toHaveValue('')
  expect(send()).toBeDisabled() // nothing left to send, which is a different reason to be disabled
})

it('the prompt box is a chat message box: a form whose Enter sends, its label kept as the accessible name only', async () => {
  const { calls } = boot(json(202, {}))
  show({})
  const box = screen.getByRole('textbox', { name: 'Prompt' })
  expect(box.getAttribute('placeholder')).toBe('Message the agent')
  expect(box.closest('form')?.className).toContain('controls')
  // the word is for assistive tech; the placeholder and the dock say it for the eye
  expect(screen.getByText('Prompt', { selector: 'label' }).className).toContain('visually-hidden')
  await userEvent.type(box, 'hi{Enter}')
  await waitFor(() => expect(calls).toHaveLength(1))
  expect(calls[0]?.url).toBe('/api/v1/sessions/s1/prompt')
})

it('Send and Abort are icon buttons, each named by aria-label and title, with a hidden line icon', () => {
  boot()
  show({})
  for (const [b, name] of [
    [send(), 'Send'],
    [abortBtn(), 'Abort'],
  ] as const) {
    expect(b.getAttribute('aria-label')).toBe(name)
    expect(b.getAttribute('title')).toBe(name)
    expect(b.className).toContain('button--icon')
    expect(b.querySelector('svg[aria-hidden="true"]')).not.toBeNull()
    expect(b.textContent).toBe('')
  }
  expect(send().getAttribute('type')).toBe('submit')
  expect(abortBtn().getAttribute('type')).toBe('button')
})

// --- abort --------------------------------------------------------------------------------

it('Abort posts, re-enables on 204, and the node.abort event lands in the chronicle', async () => {
  // Through App, because the last half of this scenario is about the stream, and a directly rendered
  // screen has no socket: what the operator reads afterwards comes from the log, not from the call.
  // The 4th entry is the refetch the abort itself triggers: an abort can resolve a pending permission
  // on the Node, so node.abort asks for a fresh snapshot rather than deriving one here.
  const { calls, sockets } = boot(
    snap(0, [S1]),
    pending(0),
    new Response(null, { status: 204 }),
    pending(0),
  )
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)
  await screen.findByRole('button', { name: 'Abort' })

  fireEvent.click(abortBtn())
  // waitFor on the recorded call, not on the button: Abort is enabled before the click too
  await waitFor(() => expect(calls.some((c) => c.url === '/api/v1/sessions/s1/abort')).toBe(true))
  expect(calls.find((c) => c.url === '/api/v1/sessions/s1/abort')?.method).toBe('POST')
  await waitFor(() => expect(abortBtn()).not.toBeDisabled())

  await fold(lastSocket(sockets), ...wire(frame(1, 'node.abort', 's1', { session_id: 's1' })))
  expect(document.querySelector('[data-seq="1"]')?.textContent).toContain('Aborted')
})

it('Abort is available on an idle session, and a 502 says the provider is down', async () => {
  const { calls } = boot(json(502, { error: { code: 'provider_failed', message: 'opencode unreachable' } }))
  show({ status: statusOf('s1', 'idle') })

  expect(abortBtn()).not.toBeDisabled()
  fireEvent.click(abortBtn())

  expect(await screen.findByRole('alert')).toHaveTextContent(/provider is unavailable/i)
  expect(abortBtn()).not.toBeDisabled()
  expect(calls[0]?.url).not.toContain(TOKEN)
  expect(document.body.textContent).not.toContain(TOKEN)
})

it('idempotency keys never reach the DOM, including after a 422', async () => {
  const reused = (status: number) =>
    json(status, { error: { code: 'idempotency_key_reused', message: 'idempotency key reused for a different request' } })
  const { calls } = boot(json(200, { command_id: 'cmd_1', state: 'ACKNOWLEDGED' }), reused(422), reused(422))
  const refetch = vi.fn()
  show({ approvals: [approval()], refetch })

  click('Approve')
  await waitFor(() => expect(within(card()).getByRole('button', { name: 'Approve' })).not.toBeDisabled())
  await userEvent.type(promptBox(), 'hi')
  fireEvent.click(send())
  expect(await screen.findByText(/key reused/i)).toBeInTheDocument()
  expect(send()).not.toBeDisabled() // the control re-enables after the 422
  fireEvent.click(abortBtn())
  await waitFor(() => expect(calls).toHaveLength(3))
  await waitFor(() => expect(abortBtn()).not.toBeDisabled())

  const keys = calls.map((c) => c.headers.get('Idempotency-Key') ?? '')
  expect(keys.every((k) => k !== '')).toBe(true)
  for (const k of keys) expect(document.body.textContent).not.toContain(k)
})

// --- the feed ---------------------------------------------------------------------------

it('shows only this session, in ascending seq, a repeated seq once', () => {
  show({
    events: [
      note(3, 's1', 'third'),
      note(2, 's1', 'second'),
      note(2, 's1', 'second'),
      note(1, 's2', 'other session'),
    ],
  })

  expect(seqs()).toEqual(['2', '3'])
  // two rows, and the JSON of each, exactly once
  expect(document.body.textContent?.match(/second/g)).toHaveLength(1)
  expect(document.body.textContent).toContain('third')
  expect(document.body.textContent).not.toContain('other session')
})

it('shows the raw permission payload in full, as text', () => {
  const raw = {
    tool: 'bash',
    command: 'npm run db:migrate',
    args: { argv: ['npm', 'test'], ok: true, quoted: 'say "hi"' },
    note: 'first\nsecond',
  }
  show({ events: [asked(1, 's1', raw)] })

  // exactly design.md's shape: nothing trimmed, nothing summarised
  expect(document.querySelector('pre')?.textContent).toBe(JSON.stringify(raw, null, 2))
})

it('keeps XSS-ish payload text literal and builds no element from it', () => {
  const xss = '<img src=x onerror=alert(1)><script>x()</script>'
  show({ events: [asked(1, 's1', { tool: 'bash', command: xss })] })

  expect(document.body.textContent).toContain(xss)
  expect(document.querySelectorAll('img, script')).toHaveLength(0)
})

it('stamps each entry with a clock time and a word', () => {
  show({ events: [prompt(1, 's1', 'hi')] })

  expect(document.querySelector('time')?.textContent).toMatch(/^\d{1,2}:\d{2}/)
  expect(document.querySelector('.entry-label')?.textContent).toBe('Prompt sent')
})

it('an empty feed says so instead of rendering an empty list', () => {
  show({ events: [] })

  expect(screen.getByText(/nothing has happened yet/i)).toBeInTheDocument()
  expect(seqs()).toEqual([])
})

// --- the result banner ------------------------------------------------------------------

it('with no command yet, the banner shows only the session status', () => {
  // The status arrives the way the shell delivers it: the reducer has already merged the snapshot
  // and the events, so the banner reads state.status and nothing re-derives it here.
  show({ events: [busy(1)], status: statusOf('s1', 'busy') })

  expect(screen.getByText('busy')).toBeInTheDocument()
  for (const word of ['SUCCEEDED', 'FAILED', 'CANCELLED', 'REJECTED', 'Running']) {
    expect(screen.queryByText(word)).toBeNull()
  }
})

it('SUCCEEDED reads as the outcome beside the session status', () => {
  show({
    events: [idle(3), transition(2, 'cmd_1', 's1', 'SUCCEEDED')],
    status: statusOf('s1', 'idle'),
    commands: { cmd_1: { state: 'SUCCEEDED', seq: 2 } },
  })

  expect(inBanner().getByText('SUCCEEDED')).toBeInTheDocument()
  expect(screen.getByText('idle')).toBeInTheDocument()
  expect(inBanner().getByText('✓')).toBeInTheDocument()
  expect(screen.queryByText('Running')).toBeNull()
  expect(inBanner().queryByText('◐')).toBeNull()
})

it('an abort that lands CANCELLED reads as cancelled, never as succeeded', () => {
  show({
    events: [idle(3), transition(2, 'cmd_1', 's1', 'CANCELLED')],
    status: statusOf('s1', 'idle'),
    commands: { cmd_1: { state: 'CANCELLED', seq: 2 } },
  })

  expect(inBanner().getByText('CANCELLED')).toBeInTheDocument()
  expect(inBanner().queryByText('SUCCEEDED')).toBeNull()
  expect(inBanner().getByText('◐')).toBeInTheDocument()
})

it('a command still running says so in a word instead of echoing the protocol state', () => {
  show({
    events: [transition(2, 'cmd_1', 's1', 'EXECUTING')],
    status: statusOf('s1', 'busy'),
    commands: { cmd_1: { state: 'EXECUTING', seq: 2 } },
  })

  expect(screen.getByText('Running')).toBeInTheDocument()
  expect(inBanner().queryByText('EXECUTING')).toBeNull()
  expect(inBanner().getByText('◐')).toBeInTheDocument()
})

it('REJECTED already_resolved is information, not an error', () => {
  show({
    events: [transition(2, 'cmd_1', 's1', 'REJECTED')],
    status: statusOf('s1', 'busy'),
    commands: { cmd_1: { state: 'REJECTED', reason: 'already_resolved', seq: 2 } },
  })

  expect(inBanner().getByText('REJECTED')).toBeInTheDocument()
  expect(screen.getByText(/already resolved/i)).toBeInTheDocument()
  expect(screen.queryByText('already_resolved')).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
})

it('a FAILED outcome is the one that announces itself, with the reason verbatim', () => {
  show({
    events: [transition(2, 'cmd_1', 's1', 'FAILED')],
    status: statusOf('s1', 'busy'),
    commands: { cmd_1: { state: 'FAILED', reason: 'provider_failed', seq: 2 } },
  })

  expect(screen.getByRole('alert')).toBeInTheDocument()
  expect(inBanner().getByText('FAILED')).toBeInTheDocument()
  expect(inBanner().getByText('×')).toBeInTheDocument()
  expect(screen.getByText('provider_failed')).toBeInTheDocument()
})

it('reports this session\'s command and never another session\'s', () => {
  // The other session's command is the LAST one in the log, so a banner that forgot to scope the
  // lookup would report FAILED. The reducer keeps every command in one map; only the events say
  // whose a command is.
  show({
    events: [transition(2, 'cmd_1', 's1', 'SUCCEEDED'), transition(3, 'cmd_other', 's2', 'FAILED')],
    status: statusOf('s1', 'idle'),
    commands: {
      cmd_1: { state: 'SUCCEEDED', seq: 2 },
      cmd_other: { state: 'FAILED', seq: 3 },
    },
  })

  expect(inBanner().getByText('SUCCEEDED')).toBeInTheDocument()
  expect(inBanner().queryByText('FAILED')).toBeNull()
})

it('a session with no status seen shows unknown, with no glyph', () => {
  show({ events: [prompt(1, 's1', 'hi')] })

  expect(screen.getByText('unknown')).toBeInTheDocument()
  expect(document.querySelector('.badge .glyph')?.textContent).toBe('')
})

// --- the route --------------------------------------------------------------------------

it('the session route builds the feed and the banner from the folded history', async () => {
  boot(snap(0, [S1, S2]), approvalsFor(0, 's1', 0))
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)

  expect(await screen.findByText('i18n work')).toBeInTheDocument()
  expect(screen.getByText('src/web')).toBeInTheDocument()
  expect(screen.getByText(/nothing has happened yet/i)).toBeInTheDocument()
  expect(screen.queryByRole('alert')).toBeNull()
})

it('the history lands from seq 0 and the banner and the feed follow it live', async () => {
  const { calls, sockets } = boot(
    snap(0, [S1, S2]),
    approvalsFor(0, 's1', 0),
    approvalsFor(3, 's1', 0),
    approvalsFor(3, 's1', 0),
  )
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)
  await screen.findByText('i18n work')
  expect(sockets[0]?.url).toContain('from_seq=0')

  await fold(
    lastSocket(sockets),
    JSON.stringify({
      seq: 1,
      ts: '2026-01-01T19:42:00Z',
      type: 'provider.permission.asked',
      session_id: 's1',
      payload: { session_id: 's1', permission_id: 'per_1', raw: { tool: 'bash' } },
    }),
    JSON.stringify({
      seq: 2,
      ts: '2026-01-01T19:43:00Z',
      type: 'command.transitioned',
      session_id: 's1',
      payload: { command_id: 'cmd_1', kind: 'reply_permission', state: 'SUCCEEDED', permission_id: 'per_1' },
    }),
    statusEvent(3, 'idle'),
  )

  await waitFor(() => expect(inBanner().getByText('SUCCEEDED')).toBeInTheDocument())
  expect(screen.getByText('idle')).toBeInTheDocument()
  expect(document.querySelector('pre')?.textContent).toContain('bash')
  // the approvals snapshot is still the Node's to refresh, so nothing was re-derived here
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
    '/api/v1/approvals?state=pending',
    '/api/v1/approvals?state=pending',
  ])
})

it('a synthetic replied removes the card in place: the stream folds it with no reset', async () => {
  // The Node expires an approval the provider no longer holds with a provider.permission.replied
  // row (raw synthetic/expired). It is an ordinary event at lastSeq + 1: the snapshot is refetched
  // and the card goes, and nothing re-opens the socket or drops the rows already shown.
  const { calls, sockets } = boot(snap(0, [S1]), pending(0), pending(1, 'per_1'), pending(2))
  history.replaceState(null, '', '/#/sessions/s1')
  render(<App />)
  await screen.findByText('i18n work')

  await fold(lastSocket(sockets), ...wire(asked(1, 's1', { action: 'Bash', resources: ['ls'] })))
  await waitFor(() => expect(document.querySelectorAll('.approval')).toHaveLength(1))

  await fold(
    lastSocket(sockets),
    ...wire(
      frame(2, 'provider.permission.replied', 's1', {
        session_id: 's1',
        permission_id: 'per_1',
        raw: { synthetic: true, reason: 'expired' },
      }),
    ),
  )

  await waitFor(() => expect(document.querySelectorAll('.approval')).toHaveLength(0))
  expect(seqs()).toEqual(['1', '2']) // the asked row is still in the feed: nothing was cleared
  expect(sockets).toHaveLength(1) // the same stream, no reconnect
  expect(calls.map((c) => c.url)).toEqual([
    '/api/v1/sessions',
    '/api/v1/approvals?state=pending',
    '/api/v1/approvals?state=pending',
    '/api/v1/approvals?state=pending',
  ])
})

// --- the changes panel ------------------------------------------------------------------------
// A work tree is three git processes and at most 50 KB of text, so the panel loads when it is opened
// rather than on every render of the screen: the operator asked for a diff, not for three shells.

const tree = (over: Partial<GitStatus> = {}): GitStatus => ({
  status: '',
  files: [],
  diff_stat: '',
  diff: '',
  truncated: false,
  not_git_repo: false,
  ...over,
})

const openChanges = async () => {
  await userEvent.click(screen.getByText('Changes'))
}

it('changes: a dirty tree lists every file with its status, then shows each changed file as a section', async () => {
  const { calls } = boot(
    json(200, tree({
      status: ' M src/main.go\n?? notes.txt\n',
      files: [{ path: 'src/main.go', status: ' M' }, { path: 'notes.txt', status: '??' }],
      diff_stat: ' src/main.go | 2 +-',
      diff: 'diff --git a/src/main.go b/src/main.go\n--- a/src/main.go\n+++ b/src/main.go\n@@ -1 +1 @@\n-old\n+new\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()

  await waitFor(() => expect(calls.map((c) => c.url)).toEqual(['/api/v1/git/status?session_id=s1']))
  const panel = screen.getByText('Changes').closest('details') as HTMLElement
  // the list and the section summary both name the path
  expect(within(panel).getAllByText('src/main.go')).toHaveLength(2)
  expect(within(panel).getByText('notes.txt')).toBeTruthy()
  expect(within(panel).getByText('2 files changed')).toBeTruthy()
  // the stat block is gone: per-file counts replace it
  expect(within(panel).queryByText(/\| 2 \+-/)).toBeNull()
  expect(panel.querySelector('del')?.textContent).toBe('-old')
  expect(panel.querySelector('ins')?.textContent).toBe('+new')
  expect(within(panel).getByText('+1 -1')).toBeTruthy()
  // a listed file with no diff section says why it has none
  expect(within(panel).getByText('untracked, no diff')).toBeTruthy()
})

const section = (panel: HTMLElement, i: number): HTMLDetailsElement =>
  panel.querySelectorAll<HTMLDetailsElement>('details details')[i] as HTMLDetailsElement

it('changes: one open section per file in diff order, a rename read as old -> new', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'a.ts', status: 'M' }, { path: 'n.ts', status: 'R' }],
      diff:
        'diff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts\n@@ -1 +1,2 @@\n x\n+y\n' +
        'diff --git a/o.ts b/n.ts\nsimilarity index 80%\nrename from o.ts\nrename to n.ts\n--- a/o.ts\n+++ b/n.ts\n@@ -1 +1 @@\n-p\n+q\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  const panel = screen.getByText('Changes').closest('details') as HTMLElement
  await waitFor(() => expect(panel.querySelectorAll('details details')).toHaveLength(2))

  const [first, second] = [section(panel, 0), section(panel, 1)]
  expect(first.open && second.open).toBe(true)
  expect(first.querySelector('summary')?.textContent).toBe('Ma.ts+1 -0')
  expect(second.querySelector('summary')?.textContent).toBe('Ro.ts -> n.ts+1 -1')
})

it('changes: every line keeps its prefix, added in ins, removed in del, context plain, no stat text', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'c.ts', status: 'M' }],
      diff_stat: ' c.ts | 2 +-',
      diff: 'diff --git a/c.ts b/c.ts\n--- a/c.ts\n+++ b/c.ts\n@@ -1,3 +1,3 @@ fn\n+a\n-b\n c\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText('@@ -1,3 +1,3 @@ fn')).toBeTruthy())
  const pre = screen.getByText('@@ -1,3 +1,3 @@ fn').parentElement as HTMLElement
  expect([...pre.children].map((c) => `${c.tagName}:${c.textContent}`)).toEqual([
    'SPAN:@@ -1,3 +1,3 @@ fn',
    'INS:+a',
    'DEL:-b',
    'SPAN: c',
  ])
  expect(screen.queryByText(/c\.ts \| 2/)).toBeNull()
})

it('changes: the no-newline marker and a trailing CR are both shown', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'e.txt', status: 'M' }],
      diff: 'diff --git a/e.txt b/e.txt\n--- a/e.txt\n+++ b/e.txt\n@@ -1 +1 @@\n-x\n\\ No newline at end of file\n+a\r\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText('\\ No newline at end of file')).toBeTruthy())
  const ins = document.querySelector('ins') as HTMLElement
  expect(ins.textContent).toBe('+a\r␍')
  expect(document.querySelector('del')?.textContent).toBe('-x')
})

it('changes: a conflict entry shows its lines as text, never ins or del, with +0 -0', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'c.ts', status: 'UU' }],
      diff: 'diff --cc c.ts\nindex 1..2\n--- a/c.ts\n+++ b/c.ts\n@@@ -1,2 -1,2 +1,6 @@@\n++<<<<<<< ours\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  const panel = screen.getByText('Changes').closest('details') as HTMLElement
  await waitFor(() => expect(within(panel).getByText('++<<<<<<< ours')).toBeTruthy())
  expect(panel.querySelector('ins')).toBeNull()
  expect(panel.querySelector('del')).toBeNull()
  expect(within(panel).getByText('+0 -0')).toBeTruthy()
})

it('changes: a clean tree says so instead of showing an empty list', async () => {
  boot(json(200, tree()))
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText(/No changes/i)).toBeTruthy())
})

it('changes: a directory that is not a work tree says that, not "no changes"', async () => {
  // a stray file in the payload on purpose: the empty state has to come from not_git_repo, not from an
  // accidentally empty list, so the guard is the thing under test here
  boot(json(200, tree({ not_git_repo: true, files: [{ path: 'src/main.go', status: ' M' }] })))
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText(/not a git repository/i)).toBeTruthy())
  expect(screen.queryByText(/No changes/i)).toBeNull()
  expect(screen.queryByText('src/main.go')).toBeNull()
})

it('changes: a truncated diff says it is not the whole diff', async () => {
  boot(json(200, tree({ files: [{ path: 'big.txt', status: ' M' }], diff: 'a', truncated: true })))
  render(<ChangesTab session={S1} />)
  await openChanges()
  // the notice and the "cut here" mark are two different sentences, so each is asserted by its own text
  await waitFor(() => expect(screen.getByText('The diff was cut — this is not the whole change.')).toBeTruthy())
  expect(screen.getByText('The diff was cut here.')).toBeTruthy()
  // the file list is complete even when the diff is not, and a cut diff may have lost this file's section
  expect(screen.getByText('big.txt')).toBeTruthy()
  expect(screen.getByText('not in the shown diff')).toBeTruthy()
  expect(screen.queryByText(/no diff/)).toBeNull()
})

it('changes: a cut diff marks only its last file, and a listed file with no section is "not in the shown diff"', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'a.ts', status: 'M' }, { path: 'big.txt', status: 'M' }, { path: 'gone.txt', status: 'M' }],
      diff:
        'diff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts\n@@ -1 +1 @@\n-x\n+y\n' +
        'diff --git a/big.txt b/big.txt\n--- a/big.txt\n+++ b/big.txt\n@@ -1,9 +1,9 @@\n-a\n',
      truncated: true,
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  const panel = screen.getByText('Changes').closest('details') as HTMLElement
  await waitFor(() => expect(panel.querySelectorAll('details details')).toHaveLength(2))

  expect(within(panel).getAllByText('The diff was cut here.')).toHaveLength(1)
  expect(within(section(panel, 1)).getByText('The diff was cut here.')).toBeTruthy()
  expect(within(section(panel, 0)).queryByText('The diff was cut here.')).toBeNull()
  // gone.txt is the only listed file without a section; a.ts and big.txt have theirs
  expect(within(panel).getAllByText('not in the shown diff')).toHaveLength(1)
  expect(within(panel).queryByText(/no diff/)).toBeNull()
})

it('changes: an untracked file and a listed file missing from the diff each say why they have no section', async () => {
  // the Node diffs against HEAD, so staged edits have sections; only untracked files never do
  boot(json(200, tree({ files: [{ path: 'x.ts', status: 'M ' }, { path: 'n.ts', status: '??' }], diff: '' })))
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText('untracked, no diff')).toBeTruthy())
  expect(screen.getByText('no diff')).toBeTruthy()
  expect(screen.queryByText(/unstaged/)).toBeNull()
  expect(screen.queryByText('not in the shown diff')).toBeNull()
  expect(document.querySelector('details details')).toBeNull()
})

it('changes: binary, mode-only and pure-rename entries say what happened instead of showing lines', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'i.png', status: 'M' }, { path: 's.sh', status: 'M' }, { path: 'n.ts', status: 'R' }],
      diff:
        'diff --git a/i.png b/i.png\nindex 1..2 100644\nBinary files a/i.png and b/i.png differ\n' +
        'diff --git a/s.sh b/s.sh\nold mode 100644\nnew mode 100755\n' +
        'diff --git a/o.ts b/n.ts\nsimilarity index 100%\nrename from o.ts\nrename to n.ts\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  const panel = screen.getByText('Changes').closest('details') as HTMLElement
  await waitFor(() => expect(panel.querySelectorAll('details details')).toHaveLength(3))

  const [bin, mode, ren] = [section(panel, 0), section(panel, 1), section(panel, 2)]
  expect(within(bin).getByText('Binary file, no text diff')).toBeTruthy()
  expect(within(mode).getByText('Mode change 100644 -> 100755')).toBeTruthy()
  expect(within(ren).getByText('Renamed, no content change')).toBeTruthy()
  expect(ren.querySelector('summary')?.textContent).toBe('Ro.ts -> n.ts+0 -0')
  for (const s of [bin, mode, ren]) expect(s.querySelector('pre, ins, del')).toBeNull()
})

it('changes: Refresh re-reads the tree for the same session', async () => {
  const { calls } = boot(
    json(200, tree({ files: [{ path: 'one.txt', status: ' M' }] })),
    json(200, tree({ files: [{ path: 'two.txt', status: '??' }] })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText('one.txt')).toBeTruthy())

  await userEvent.click(screen.getByRole('button', { name: /refresh/i }))
  await waitFor(() => expect(screen.getByText('two.txt')).toBeTruthy())
  expect(screen.queryByText('one.txt')).toBeNull()
  expect(calls.map((c) => c.url)).toEqual(['/api/v1/git/status?session_id=s1', '/api/v1/git/status?session_id=s1'])
})

it('changes: a failing read says why and stays refreshable', async () => {
  const { calls } = boot(
    json(503, { error: { code: 'git_unavailable', message: 'git is not on PATH' } }),
    json(200, tree({ files: [{ path: 'late.txt', status: ' M' }] })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('git is not on PATH'))

  await userEvent.click(screen.getByRole('button', { name: /refresh/i }))
  await waitFor(() => expect(screen.getByText('late.txt')).toBeTruthy())
  expect(screen.queryByRole('alert')).toBeNull()
  expect(calls).toHaveLength(2)
})

it('changes: a failed refresh keeps the last good tree until a success', async () => {
  const { calls } = boot(
    json(200, tree({ files: [{ path: 'kept.txt', status: ' M' }] })),
    json(502, { error: { code: 'provider_error', message: 'provider call failed' } }),
    json(200, tree({ files: [{ path: 'fresh.txt', status: '??' }] })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText('kept.txt')).toBeTruthy())

  await userEvent.click(screen.getByRole('button', { name: /refresh/i }))
  await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('provider call failed'))
  // the answer the operator was reading a moment ago is still the answer: a failed read is a new
  // sentence, not a blank screen
  expect(screen.getByText('kept.txt')).toBeTruthy()

  await userEvent.click(screen.getByRole('button', { name: /refresh/i }))
  await waitFor(() => expect(screen.getByText('fresh.txt')).toBeTruthy())
  expect(screen.queryByText('kept.txt')).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(calls).toHaveLength(3)
})

it('changes: the diff is text, never markup', async () => {
  boot(json(200, tree({
    // a work tree can hold a file whose name is markup, and this is the one place the repository
    // gets to name itself, so paths get the same treatment as the diff
    files: [{ path: '<img src=x onerror="globalThis.__pwnedPath=1">.txt', status: ' M' }],
    diff: '<img src=x onerror="globalThis.__pwned=1">\n<script>globalThis.__pwned=2</script>\n',
  })))
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText(/__pwned=1/)).toBeTruthy())
  expect(screen.getByText(/__pwnedPath=1/)).toBeTruthy()
  expect(document.querySelector('img')).toBeNull()
  expect(document.querySelector('script')).toBeNull()
  expect((globalThis as Record<string, unknown>).__pwned).toBeUndefined()
  expect((globalThis as Record<string, unknown>).__pwnedPath).toBeUndefined()
})

it('changes: markup inside a hunk, and in a path, stays text', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'h.html', status: 'M' }],
      diff:
        'diff --git a/h.html b/h.html\n--- a/h.html\n+++ b/h.html\n@@ -1 +1 @@\n-<b>\n' +
        '+<img src=x onerror="globalThis.__pwnedHunk=1"><script>globalThis.__pwnedHunk=2</script>\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(document.querySelector('ins')).toBeTruthy())
  expect(document.querySelector('ins')?.textContent).toBe(
    '+<img src=x onerror="globalThis.__pwnedHunk=1"><script>globalThis.__pwnedHunk=2</script>',
  )
  expect(document.querySelector('del')?.textContent).toBe('-<b>')
  expect(document.querySelector('img, script, b')).toBeNull()
  expect((globalThis as Record<string, unknown>).__pwnedHunk).toBeUndefined()
})

it('changes: a failed refresh keeps the file sections, and the next success replaces them', async () => {
  boot(
    json(200, tree({
      files: [{ path: 'a.ts', status: 'M' }],
      diff: 'diff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts\n@@ -1 +1 @@\n-one\n+two\n',
    })),
    json(502, { error: { code: 'provider_error', message: 'provider call failed' } }),
    json(200, tree({
      files: [{ path: 'b.ts', status: 'M' }],
      diff: 'diff --git a/b.ts b/b.ts\n--- a/b.ts\n+++ b/b.ts\n@@ -1 +1 @@\n-three\n+four\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(document.querySelector('ins')?.textContent).toBe('+two'))

  await userEvent.click(screen.getByRole('button', { name: /refresh/i }))
  await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('provider call failed'))
  expect(document.querySelector('ins')?.textContent).toBe('+two')
  expect(document.querySelector<HTMLDetailsElement>('details details')?.open).toBe(true)

  await userEvent.click(screen.getByRole('button', { name: /refresh/i }))
  await waitFor(() => expect(document.querySelector('ins')?.textContent).toBe('+four'))
  expect(document.querySelector('del')?.textContent).toBe('-three')
  expect(screen.queryByText('-one')).toBeNull()
  expect(document.querySelectorAll('details details')).toHaveLength(1)
})

it('changes: a quoted porcelain path joins its diff section, and the section takes that row\'s code', async () => {
  // porcelain quotes a path with a space or a non-ASCII byte; the diff header does not (the space) or
  // quotes it differently, so the join is on the unquoted path
  boot(
    json(200, tree({
      files: [{ path: '"a b.txt"', status: 'M' }, { path: '"caf\\303\\251.txt"', status: 'A' }],
      diff:
        'diff --git a/a b.txt b/a b.txt\n--- a/a b.txt\t\n+++ b/a b.txt\t\n@@ -1 +1 @@\n-x\n+y\n' +
        'diff --git "a/caf\\303\\251.txt" "b/caf\\303\\251.txt"\n--- "a/caf\\303\\251.txt"\n+++ "b/caf\\303\\251.txt"\n@@ -1 +1 @@\n-p\n+q\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  const panel = screen.getByText('Changes').closest('details') as HTMLElement
  await waitFor(() => expect(panel.querySelectorAll('details details')).toHaveLength(2))

  expect(within(panel).queryByText(/no diff|not in the shown diff/)).toBeNull()
  expect(section(panel, 0).querySelector('summary')?.textContent).toBe('Ma b.txt+1 -1')
  expect(section(panel, 1).querySelector('summary')?.textContent).toBe('Acafé.txt+1 -1')
  // the file list names a path the way its section does, not in git's quoting
  const listed = Array.from(panel.querySelectorAll('.changes-files .changes-path')).map((n) => n.textContent)
  expect(listed).toEqual(['a b.txt', 'café.txt'])
})

it('changes: a directory that is not a work tree shows no sections even when a diff came with it', async () => {
  boot(
    json(200, tree({
      not_git_repo: true,
      diff: 'diff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts\n@@ -1 +1 @@\n-x\n+y\n',
    })),
  )
  render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText(/not a git repository/i)).toBeTruthy())
  expect(document.querySelector('details details, ins, del')).toBeNull()
})

it('changes: switching sessions re-reads the new tree', async () => {
  const first = boot(json(200, tree({ files: [{ path: 's1.txt', status: ' M' }] })))
  const { rerender } = render(<ChangesTab session={S1} />)
  await openChanges()
  await waitFor(() => expect(screen.getByText('s1.txt')).toBeTruthy())

  // a new queue, because the second read must not answer with the first session's tree
  vi.unstubAllGlobals()
  const next = boot(json(200, tree({ files: [{ path: 's2.txt', status: ' M' }] })))
  rerender(<ChangesTab session={S2} />)
  await waitFor(() => expect(screen.getByText('s2.txt')).toBeTruthy())
  expect(screen.queryByText('s1.txt')).toBeNull()
  expect(first.calls).toHaveLength(1)
  expect(next.calls.map((c) => c.url)).toEqual(['/api/v1/git/status?session_id=s2'])
})

// --- the command trace ------------------------------------------------------------------------

const T1 = '2026-01-01T10:01:00Z'
const T2 = '2026-01-01T10:07:00Z'
const hhmm = (ts: string) => new Date(ts).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
const stamped = (e: Event, ts: string): Event => ({ ...e, ts }) as Event

const traced = (...events: Event[]) => render(<CommandTrace rows={commandTraces(events)} />)

it('trace: a succeeded command shows Approve, the full path, the badge and both times', () => {
  traced(
    stamped(transition(1, 'cmd-a', 's1', 'REQUESTED', { reply: 'once' }), T1),
    stamped(transition(2, 'cmd-a', 's1', 'ACKNOWLEDGED', { reply: 'once' }), T1),
    stamped(transition(3, 'cmd-a', 's1', 'SUCCEEDED', { reply: 'once' }), T2),
  )
  const row = screen.getByRole('listitem')
  expect(within(row).getByText('Approve')).toBeTruthy()
  expect(row.textContent).toContain('REQUESTED → ACKNOWLEDGED → SUCCEEDED')
  expect(row.querySelector('.badge')?.getAttribute('data-state')).toBe('SUCCEEDED')
  const times = [...row.querySelectorAll('time')]
  expect(times.map((t) => t.getAttribute('datetime'))).toEqual([T1, T2])
  expect(times.map((t) => t.textContent)).toEqual([hhmm(T1), hhmm(T2)])
})

it('trace: only the latest 200 commands render until the earlier ones are asked for', async () => {
  traced(...Array.from({ length: 205 }, (_, i) => transition(i + 1, `cmd-${i + 1}`, 's1', 'REQUESTED', { reply: 'once' })))
  const ids = () => screen.getAllByRole('listitem').map((li) => li.getAttribute('data-command'))
  expect(ids()).toHaveLength(200)
  expect(ids()[0]).toBe('cmd-6')
  expect(screen.getByText('Showing the latest 200 of 205.')).toBeTruthy()
  await userEvent.click(screen.getByRole('button', { name: 'Show 5 earlier' }))
  expect(ids()).toHaveLength(205)
  expect(ids()[0]).toBe('cmd-1')
})

it('trace: a reject reply reads Reject, not the raw word', () => {
  traced(
    transition(1, 'cmd-a', 's1', 'REQUESTED', { reply: 'reject' }),
    transition(2, 'cmd-a', 's1', 'REJECTED', { reply: 'reject' }),
  )
  const row = screen.getByRole('listitem')
  expect(within(row).getByText('Reject')).toBeTruthy()
  expect(row.textContent).not.toContain('reject')
})

it('trace: a failed command shows code and message on that row only, with a completion time', () => {
  traced(
    stamped(transition(1, 'cmd-a', 's1', 'REQUESTED', { reply: 'once' }), T1),
    stamped(
      transition(2, 'cmd-a', 's1', 'FAILED', {
        reply: 'once',
        error_code: 'provider_error',
        error_message: 'the provider fell over',
      }),
      T2,
    ),
    transition(3, 'cmd-b', 's1', 'SUCCEEDED', { reply: 'once' }),
  )
  const [failed, fine] = screen.getAllByRole('listitem')
  expect(failed?.textContent).toContain('provider_error: the provider fell over')
  expect(failed?.querySelector('.badge')?.getAttribute('data-state')).toBe('FAILED')
  expect(failed?.querySelectorAll('time')).toHaveLength(2)
  expect(fine?.textContent).not.toContain('provider_error')
})

it('trace: a reason is mapped to its text; an in-flight row has one time and no error', () => {
  traced(
    transition(1, 'cmd-a', 's1', 'REJECTED', { reason: 'already_resolved', reply: 'once' }),
    stamped(transition(2, 'cmd-b', 's1', 'ACKNOWLEDGED', { reply: 'once' }), T1),
  )
  const [done, flying] = screen.getAllByRole('listitem')
  expect(done?.textContent).toContain('Already resolved — the answer was already in.')
  expect(done?.querySelector('.badge')?.getAttribute('data-state')).toBe('REJECTED')
  expect(done?.querySelectorAll('time')).toHaveLength(2)
  expect(flying?.querySelector('.badge')?.getAttribute('data-state')).toBe('ACKNOWLEDGED')
  expect([...(flying?.querySelectorAll('time') ?? [])].map((t) => t.getAttribute('datetime'))).toEqual([T1])
  expect(flying?.querySelector('.trace-error')).toBeNull()
})

it('trace: an unmapped reason is shown as the Node wrote it', () => {
  traced(transition(1, 'cmd-a', 's1', 'CANCELLED', { reason: 'operator_abort' }))
  expect(screen.getByText('operator_abort')).toBeTruthy()
})

it('trace: an empty list says so and renders no item', () => {
  render(<CommandTrace rows={commandTraces([note(1, 's1', 'not a command')])} />)
  expect(screen.getByText('No commands yet.')).toBeTruthy()
  expect(screen.queryAllByRole('listitem')).toHaveLength(0)
})

it('trace: two commands are one list of two items, no grid roles, glyphs hidden from assistive tech', () => {
  const { container } = traced(
    transition(1, 'cmd-a', 's1', 'REQUESTED'),
    transition(2, 'cmd-b', 's1', 'SUCCEEDED'),
  )
  expect(screen.getAllByRole('list')).toHaveLength(1)
  expect(screen.getAllByRole('listitem')).toHaveLength(2)
  for (const role of ['table', 'grid', 'gridcell', 'row']) expect(screen.queryAllByRole(role)).toHaveLength(0)
  const glyphs = [...container.querySelectorAll('.glyph')]
  expect(glyphs.length).toBeGreaterThan(0)
  for (const g of glyphs) expect(g.getAttribute('aria-hidden')).toBe('true')
})

it('trace: payload strings are text, never markup', () => {
  const hostile = '<img src=x onerror=alert(1)><script>x()</script>'
  traced(transition(1, 'cmd-a', 's1', 'FAILED', { error_code: 'e', error_message: hostile }))
  expect(screen.getByText(`e: ${hostile}`)).toBeTruthy()
  expect(document.querySelector('img')).toBeNull()
  expect(document.querySelector('script')).toBeNull()
})

// --- the Commands disclosure on the session screen --------------------------------------------

const twoCommands = [
  transition(1, 'cmd-a', 's1', 'REQUESTED', { reply: 'once' }),
  transition(2, 'cmd-a', 's1', 'SUCCEEDED', { reply: 'once' }),
  transition(3, 'cmd-b', 's1', 'REQUESTED', { reply: 'reject' }),
  transition(4, 'cmd-c', 's2', 'REQUESTED', { reply: 'once' }),
]
it('the session screen has no Commands section: the commands still show in the feed, and a pending approval stays visible', () => {
  show({ events: twoCommands, approvals: [approval()] })
  expect(screen.queryByText('Commands')).toBeNull()
  expect(screen.queryByRole('heading', { name: 'Commands', hidden: true })).toBeNull()
  expect(document.querySelector('.trace')).toBeNull()
  expect(document.querySelector('[data-command]')).toBeNull()
  // the chronicle keeps this session's command rows, and only this session's
  expect(seqs()).toEqual(['1', '2', '3'])
  expect(screen.getByRole('button', { name: 'Approve' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Reject' })).toBeTruthy()
})

it('the screen keeps exactly one h2, so the route focus rule lands on the title', () => {
  show({ events: twoCommands })
  expect(document.querySelectorAll('h2')).toHaveLength(1)
})

const talk = (t: string) =>
  json(200, { messages: [{ id: 'm1', role: 'user', time: 1, parts: [{ type: 'text', text: t, truncated: false }] }], truncated: false })

it('the screen reads header, banner, approvals, feed, Transcript, then the docked prompt box', () => {
  boot()
  show({ events: [note(1, 's1', 'hello')], approvals: [approval()] })
  const order = [
    document.querySelector('.project-head'),
    document.querySelector('.result'),
    document.querySelector('.approvals'),
    document.querySelector('.feed'),
    document.querySelector('.transcript'),
    document.querySelector('form.controls'),
  ] as Element[]
  for (const el of order) expect(el).not.toBeNull()
  expect([...(document.querySelector('.session') as Element).children]).toEqual(order)
})

// --- the Changes sidebar ----------------------------------------------------------------------
// The work tree is not part of the conversation: it opens beside it, on the right, from a header
// button, and reads git only once it is open.

const changesToggle = () => screen.getByRole('button', { name: 'Changes' })
const sidebar = () => screen.queryByRole('complementary', { name: 'Changes' })

it('changes sidebar: closed by default, toggled from the header, and nothing is read while closed', () => {
  const { calls } = boot()
  show()
  expect(screen.queryByText('Changes', { selector: 'summary' })).toBeNull()
  expect(sidebar()).toBeNull()
  const toggle = changesToggle()
  expect(toggle.closest('.session-head')).not.toBeNull()
  expect(toggle).toHaveAttribute('aria-expanded', 'false')
  expect(toggle).toHaveAttribute('title', 'Changes')
  expect(calls.filter((c) => c.url.includes('/git/status'))).toHaveLength(0)
})

it('changes sidebar: opening it shows the work tree on the right of the chat and reads git once', async () => {
  const { calls } = boot(
    json(200, tree({ status: ' M src/main.go\n', files: [{ path: 'src/main.go', status: ' M' }], diff: '' })),
  )
  show()
  await userEvent.click(changesToggle())
  expect(changesToggle()).toHaveAttribute('aria-expanded', 'true')
  const panel = sidebar() as HTMLElement
  expect(panel).not.toBeNull()
  expect(panel.closest('.session')).toBeNull() // beside the chat column, not inside it
  expect(panel.closest('.session-layout')).not.toBeNull()
  expect(await within(panel).findByText('src/main.go')).toBeInTheDocument()
  expect(calls.filter((c) => c.url.includes('/git/status'))).toHaveLength(1)
})

it('changes sidebar: its close button folds it away and gives focus back to the header button', async () => {
  boot(json(200, tree()))
  show()
  await userEvent.click(changesToggle())
  await userEvent.click(within(sidebar() as HTMLElement).getByRole('button', { name: 'Close changes' }))
  expect(sidebar()).toBeNull()
  expect(changesToggle()).toHaveAttribute('aria-expanded', 'false')
  expect(changesToggle()).toHaveFocus()
})

it('mounting the screen reads the transcript once, shown as a chat with no disclosure to open', async () => {
  boot()
  const calls = stubSide({ messages: [talk('hi there')] })
  show()
  await waitFor(() => expect(screen.getByText('hi there')).toBeTruthy())
  expect(screen.queryByText('Transcript', { selector: 'summary' })).toBeNull()
  expect(screen.getByText('hi there').closest('details')).toBeNull()
  expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions/s1/messages'])
})

it('a busy to idle status reads the transcript again, so the new reply appears without a refresh', async () => {
  boot()
  const calls = stubSide({ messages: [talk('before'), talk('after the run')] })
  const { rerender } = show({ status: statusOf('s1', 'busy') })
  await waitFor(() => expect(screen.getByText('before')).toBeTruthy())
  rerender(<SessionScreen {...view({ status: statusOf('s1', 'busy') })} />)
  expect(calls).toHaveLength(1)
  rerender(<SessionScreen {...view({ status: statusOf('s1', 'idle') })} />)
  await waitFor(() => expect(screen.getByText('after the run')).toBeTruthy())
  expect(calls).toHaveLength(2)
})

it('switching session remounts the Transcript, so the previous session talk is gone in the same commit', async () => {
  boot()
  const calls = stubSide({ messages: [talk('belongs to s1'), gate()] })
  const { rerender } = show()
  const before = document.querySelector('.transcript') as HTMLElement
  await waitFor(() => expect(screen.getByText('belongs to s1')).toBeTruthy())

  rerender(<SessionScreen {...view({ session: S2 })} />)

  // a reset that runs in an effect lets one frame show s1 words under s2; a new mount cannot
  const after = document.querySelector('.transcript') as HTMLElement
  expect(after).not.toBe(before)
  expect(before.isConnected).toBe(false)
  expect(screen.queryByText('belongs to s1')).toBeNull()
  await waitFor(() => expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions/s1/messages', '/api/v1/sessions/s2/messages']))
})

// --- the usage line in the header ------------------------------------------------------------

// The header stays pinned while the chat scrolls, so the way back is always one click away.
it('the session header is pinned and starts with the way back to its project', () => {
  boot()
  show({ session: { ...S1, project: 'prj-1' } })
  const head = document.querySelector('.session-head') as HTMLElement
  expect(head).not.toBeNull()
  const back = within(head).getByRole('link', { name: 'Back to project' })
  expect(back).toHaveAttribute('href', '#/projects/prj-1')
  // first in the header: the first focusable thing in it, ahead of the title and the Changes button
  expect(head.querySelector('a, button')).toBe(back)
})

it('a session in no project still has a way back, to Projects', () => {
  boot()
  show({ session: { ...S1, project: null } })
  const head = document.querySelector('.session-head') as HTMLElement
  expect(within(head).getByRole('link', { name: 'Back to projects' })).toHaveAttribute('href', '#/')
})

it('the header shows the provider-reported usage under the title and directory, inside .project-head', async () => {
  boot()
  stubUsage(json(200, { supported: true, usage: { source: 'session_total', partial: false, input_tokens: 12345, cost_usd: 0.42 } }))
  show({ status: statusOf('s1', 'idle') })
  const usage = await waitFor(() => {
    const el = document.querySelector('.project-head .usage')
    if (!el) throw new Error('no usage line yet')
    return el
  })
  expect(usage.textContent).toBe('12,345 in · $0.42 provider-reported')
  // it belongs to the title block, below the directory
  expect(usage.previousElementSibling).toBe(document.querySelector('.row-dir'))
})

it('a running to idle status refreshes the header usage, and a running session does not', async () => {
  boot()
  const calls = stubUsage(
    json(200, { supported: true, usage: { source: 'session_total', partial: false, input_tokens: 1 } }),
    json(200, { supported: true, usage: { source: 'session_total', partial: false, input_tokens: 2 } }),
  )
  const { rerender } = show({ status: statusOf('s1', 'busy') })
  await waitFor(() => expect(document.querySelector('.usage')?.textContent).toBe('1 in'))
  rerender(<SessionScreen {...view({ status: statusOf('s1', 'busy') })} />)
  expect(calls).toHaveLength(1)
  rerender(<SessionScreen {...view({ status: statusOf('s1', 'idle') })} />)
  await waitFor(() => expect(document.querySelector('.usage')?.textContent).toBe('2 in'))
  expect(calls).toHaveLength(2)
})

it('switching session shows nothing of the old session usage', async () => {
  boot()
  const calls = stubUsage(
    json(200, { supported: true, usage: { source: 'session_total', partial: false, input_tokens: 1 } }),
    json(200, { supported: false }),
  )
  const { rerender } = show({ status: statusOf('s1', 'idle') })
  await waitFor(() => expect(document.querySelector('.usage')?.textContent).toBe('1 in'))
  rerender(<SessionScreen {...view({ session: S2, status: statusOf('s2', 'idle') })} />)
  expect(document.querySelector('.usage')).toBeNull()
  await waitFor(() => expect(calls.map((c) => c.url)).toEqual(['/api/v1/sessions/s1/usage', '/api/v1/sessions/s2/usage']))
})
