import { render, screen, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import type { components } from '../api/schema'
import { one } from '../test/harness'
import { ProjectScreen, type Project } from './ProjectScreens'

type Event = components['schemas']['Event']
type Approval = components['schemas']['Approval']

const event = (seq: number, sessionId: string): Event =>
  ({ seq, ts: '2026-01-01T19:42:00Z', type: 'provider.session.error', session_id: sessionId, payload: {} }) as unknown as Event

const approval = (sessionId: string, id: string): Approval =>
  ({ session_id: sessionId, permission_id: id }) as unknown as Approval

const project = (n: number): Project => ({
  id: 'p1',
  name: 'p1',
  sessions: Array.from({ length: n }, (_, i) => one({ id: `s${i + 1}`, title: `work ${i + 1}` })),
})

const show = (p: Project, opts: { busy?: string[]; approvals?: Approval[]; events?: Event[] } = {}) => {
  const status = Object.fromEntries(p.sessions.map((s) => [s.id, { value: opts.busy?.includes(s.id) ? 'busy' : 'idle' }]))
  return render(<ProjectScreen project={p} status={status} approvals={opts.approvals ?? []} events={opts.events ?? []} />)
}

const cells = () => Array.from(document.querySelectorAll('.bento > .cell')) as HTMLElement[]
const cellNamed = (name: string) => screen.getByRole('region', { name })

it('the header states the project in one line: agents, waiting, working', () => {
  show(project(3), { busy: ['s1', 's2'], approvals: [approval('s3', 'a'), approval('s3', 'b')] })
  expect(screen.getByText('3 agents · 1 waiting · 2 working')).toBeInTheDocument()
})

it('one agent and nothing else reads in the singular, with nothing waiting or working', () => {
  show(project(1))
  expect(screen.getByText('1 agent · 0 waiting · 0 working')).toBeInTheDocument()
})

it('cells come in the priority order, so the one-column collapse puts attention first', () => {
  show(project(2), { events: [event(1, 's1')] })
  expect(cells().map((c) => c.getAttribute('aria-label'))).toEqual(['Attention', 'Agents', 'Recent activity'])
})

it('attention names how many approvals wait and links to the inbox; it is not the approval itself', () => {
  show(project(2), { approvals: [approval('s1', 'a'), approval('s2', 'b')] })
  const cell = cellNamed('Attention')
  expect(within(cell).getByRole('link', { name: '2 approvals waiting' })).toHaveAttribute('href', '#/approvals')
  expect(within(cell).queryByRole('button')).toBeNull()
  expect(cell).toHaveAttribute('data-attention', 'true')
})

it('attention with nothing waiting says so quietly and earns no accent', () => {
  show(project(1))
  const cell = cellNamed('Attention')
  expect(within(cell).getByText('Nothing is waiting.')).toBeInTheDocument()
  expect(cell).not.toHaveAttribute('data-attention')
})

it('approvals of another project are not counted here', () => {
  show(project(1), { approvals: [approval('elsewhere', 'a')] })
  expect(within(cellNamed('Attention')).getByText('Nothing is waiting.')).toBeInTheDocument()
})

it('the agents cell lists every session as a link with its status and pending count', () => {
  show(project(2), { busy: ['s2'], approvals: [approval('s1', 'a')] })
  const cell = cellNamed('Agents')
  const links = within(cell).getAllByRole('link')
  expect(links.map((a) => a.getAttribute('href'))).toEqual(['#/sessions/s1', '#/sessions/s2'])
  expect(within(cell).getByText('1 pending')).toBeInTheDocument()
  expect(within(cell).getByText('busy')).toBeInTheDocument()
})

it('the agents cell is wide only when its content is: three sessions or more', () => {
  const { unmount } = show(project(2))
  expect(cellNamed('Agents').classList.contains('cell--wide')).toBe(false)
  unmount()
  show(project(3))
  expect(cellNamed('Agents').classList.contains('cell--wide')).toBe(true)
})

it('recent activity holds the top of the chronicle, this project only, and links to the rest', () => {
  const events = [...Array.from({ length: 8 }, (_, i) => event(i + 1, 's1')), event(9, 'other')]
  show(project(1), { events })
  const cell = cellNamed('Recent activity')
  const seqs = Array.from(cell.querySelectorAll('li.entry')).map((li) => li.getAttribute('data-seq'))
  expect(seqs).toEqual(['4', '5', '6', '7', '8'])
  expect(within(cell).getByRole('link', { name: 'All activity' })).toHaveAttribute('href', '#/activity')
})

it('a project with no events has no activity cell: an empty cell is filler', () => {
  show(project(1))
  expect(screen.queryByRole('region', { name: 'Recent activity' })).toBeNull()
})
