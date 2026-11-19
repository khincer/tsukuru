import { fireEvent, render, screen, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { components } from '../api/schema'
import { SIDE_PROJECT, type Call } from '../test/fetch'
import { boot, gate, one, openGate } from '../test/harness'
import { ApprovalsScreen } from './ApprovalsScreen'

type Approval = components['schemas']['Approval']
type Event = components['schemas']['Event']

const S1 = one()
const S2 = one({ id: 's2', title: 'billing work' })

const approval = (permission_id: string, session_id: string, raw?: Record<string, unknown>, project: string | null = 'p1'): Approval =>
  ({ permission_id, session_id, asked_seq: 1, project, ...(raw ? { raw } : {}) }) as Approval

const P1 = { ...SIDE_PROJECT, name: 'Champions Draw' }
const P2 = { ...SIDE_PROJECT, id: 'p2', name: 'Billing', path: 'C:\\work\\p2' }

const show = (approvals: Approval[], refetch: () => void = () => {}, sessions = [S1, S2]) =>
  render(<ApprovalsScreen projects={[P1, P2]} sessions={sessions} approvals={approvals} events={[]} refetch={refetch} />)

const replies = (calls: Call[]) => calls.filter((c) => c.url.endsWith('/reply'))

it('groups the pending approvals of two held sessions under a link each, below an h2', () => {
  show([approval('per_1', 's1'), approval('per_2', 's2'), approval('per_3', 's2')])

  expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('Approvals')
  expect(screen.getByRole('link', { name: 'i18n work' })).toHaveAttribute('href', '#/sessions/s1')
  expect(screen.getByRole('link', { name: 'billing work' })).toHaveAttribute('href', '#/sessions/s2')

  const groups = Array.from(document.querySelectorAll('.approvals')) as HTMLElement[]
  expect(groups).toHaveLength(2)
  expect(within(groups[0] as HTMLElement).getAllByText(/^per_/).map((n) => n.textContent)).toEqual(['per_1'])
  expect(within(groups[1] as HTMLElement).getAllByText(/^per_/).map((n) => n.textContent)).toEqual(['per_2', 'per_3'])
  expect(screen.getAllByRole('button', { name: 'Approve' })).toHaveLength(3)
})

it('Approve posts one reply, disables while in flight, ignores a second click and refetches', async () => {
  const held = gate()
  const { calls } = boot(held)
  const refetch = vi.fn()
  show([approval('per_1', 's1')], refetch)

  const approve = screen.getByRole('button', { name: 'Approve' })
  fireEvent.click(approve)
  fireEvent.click(approve)

  expect(replies(calls)).toHaveLength(1)
  expect(replies(calls)[0]?.url).toBe('/api/v1/approvals/per_1/reply')
  expect(replies(calls)[0]?.body).toBe('{"reply":"once"}')
  expect(approve).toBeDisabled()
  expect(refetch).not.toHaveBeenCalled()

  await openGate(() => held.open({ command_id: 'cmd_1', state: 'ACKNOWLEDGED' }))
  expect(screen.getByText(/sent, awaiting/i)).toBeInTheDocument()
  expect(refetch).toHaveBeenCalledTimes(1)
})

it('drops the whole group, title included, once the answered command has ended', async () => {
  const held = gate()
  boot(held)
  const { rerender } = show([approval('per_1', 's1')], () => {}, [S1])
  fireEvent.click(screen.getByRole('button', { name: 'Approve' }))
  await openGate(() => held.open({ command_id: 'cmd_1', state: 'ACKNOWLEDGED' }))

  // the refetch removed the approval and the log shows the command it started has ended
  const ended = {
    seq: 2,
    type: 'command.transitioned',
    payload: { permission_id: 'per_1', state: 'SUCCEEDED' },
  } as unknown as Event
  rerender(<ApprovalsScreen projects={[P1, P2]} sessions={[S1]} approvals={[]} events={[ended]} refetch={() => {}} />)

  expect(screen.queryByRole('link', { name: 'i18n work' })).toBeNull()
  expect(document.querySelectorAll('.approvals')).toHaveLength(0)
  expect(screen.getByText(/no pending approvals/i)).toBeInTheDocument()
})

it('the lock is per session group: each of two groups can send its own reply', async () => {
  const first = gate()
  const second = gate()
  const { calls } = boot(first, second)
  show([approval('per_1', 's1'), approval('per_2', 's2')])

  const [a, b] = screen.getAllByRole('button', { name: 'Approve' }) as HTMLElement[]
  fireEvent.click(a as HTMLElement)
  expect(b).not.toBeDisabled()
  fireEvent.click(b as HTMLElement)

  expect(replies(calls).map((c) => c.url)).toEqual([
    '/api/v1/approvals/per_1/reply',
    '/api/v1/approvals/per_2/reply',
  ])
  await openGate(() => {
    first.open({ command_id: 'c1', state: 'ACKNOWLEDGED' })
    second.open({ command_id: 'c2', state: 'ACKNOWLEDGED' })
  })
})

it('shows one line for approvals of a session not loaded yet, with no reply buttons', () => {
  show([approval('per_8', 's9'), approval('per_9', 's9')])

  expect(screen.getByText('2 pending for a session not loaded yet')).toBeInTheDocument()
  expect(screen.queryByRole('button')).toBeNull()
  expect(screen.queryByText('per_8')).toBeNull()
  expect(screen.queryByText(/no pending approvals/i)).toBeNull()
})

it('keeps held cards and counts only the orphans in the line', () => {
  show([approval('per_1', 's1'), approval('per_9', 's9')])

  expect(screen.getByText('1 pending for a session not loaded yet')).toBeInTheDocument()
  expect(screen.getAllByRole('button', { name: 'Approve' })).toHaveLength(1)
})

it('shows an empty state with nothing pending, then a payload as literal text', () => {
  const { rerender } = show([])
  expect(screen.getByText(/no pending approvals/i)).toBeInTheDocument()
  expect(screen.queryByRole('button')).toBeNull()

  const xss = '<script>x()</script>'
  rerender(
    <ApprovalsScreen
      projects={[P1, P2]}
      sessions={[S1]}
      approvals={[approval('per_1', 's1', { command: xss })]}
      events={[]}
      refetch={() => {}}
    />,
  )
  expect(screen.getAllByText(xss).length).toBeGreaterThan(0)
  expect(document.querySelectorAll('script')).toHaveLength(0)
  expect(screen.queryByText(/no pending approvals/i)).toBeNull()
})

// --- grouped by project -------------------------------------------------------------------------

const groupHeads = () => screen.getAllByRole('heading', { level: 3, name: (_, el) => el.classList.contains('inbox-project') }).map((h) => h.textContent)

it('groups the inbox by project in the Node’s order, each heading linking to its project', () => {
  const S3 = one({ id: 's3', title: 'invoices', project: 'p2' })
  show([approval('per_3', 's3', undefined, 'p2'), approval('per_1', 's1')], () => {}, [S1, S2, S3])

  expect(groupHeads()).toEqual(['Champions Draw', 'Billing'])
  expect(screen.getByRole('link', { name: 'Champions Draw' })).toHaveAttribute('href', '#/projects/p1')
  const billing = screen.getByRole('region', { name: 'Billing' })
  expect(within(billing).getByText('per_3')).toBeInTheDocument()
  expect(within(billing).queryByText('per_1')).toBeNull()
})

it('an approval in no project, or in a project the client does not hold, is under Other folders, never hidden', () => {
  const loose = one({ id: 's4', title: 'scratch', project: null })
  show(
    [approval('per_4', 's4', undefined, null), approval('per_5', 's9', undefined, 'gone'), approval('per_1', 's1')],
    () => {},
    [S1, loose],
  )

  expect(groupHeads()).toEqual(['Champions Draw', 'Other folders'])
  const other = screen.getByRole('region', { name: 'Other folders' })
  expect(within(other).getByText('per_4')).toBeInTheDocument()
  expect(within(other).getByText('1 pending for a session not loaded yet')).toBeInTheDocument()
})

it('a project with nothing pending gets no group', () => {
  show([approval('per_1', 's1')])
  expect(screen.queryByRole('region', { name: 'Billing' })).toBeNull()
})

it('the card names the Tsukuru project, not the provider stamp', () => {
  show([approval('per_1', 's1'), approval('per_4', 's4', undefined, null)], () => {}, [S1, one({ id: 's4', project: null, project_id: 'C--stamp' })])
  const facts = Array.from(document.querySelectorAll('.fact')).filter((f) => f.querySelector('dt')?.textContent === 'Project')
  expect(facts.map((f) => f.querySelector('dd')?.textContent)).toEqual(['Champions Draw', 'Not in a project'])
  expect(screen.queryByText('C--stamp')).toBeNull()
})
it('an approval whose own project differs from its session’s still gets its card, in its own group', () => {
  show([approval('per_7', 's1', undefined, null)])
  const other = screen.getByRole('region', { name: 'Other folders' })
  expect(within(other).getByText('per_7')).toBeInTheDocument()
  expect(within(other).getByRole('button', { name: 'Approve' })).toBeInTheDocument()
})