import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { components } from '../api/schema'
import { askedAt, NOW, promptAt, repliedAt, statusAt } from '../test/events'
import { one, stubQueuedFetch, TOKEN } from '../test/harness'
import { setToken } from '../token/token'
import { ProjectsHome } from './ProjectsHome'

type ProjectSummary = components['schemas']['ProjectSummary']
type Approval = components['schemas']['Approval']
type Session = components['schemas']['Session']
type Event = components['schemas']['Event']

const project = (id: string, name = id): ProjectSummary => ({
  id,
  name,
  path: `C:\\work\\${id}`,
  created_at: '2026-01-01T00:00:00Z',
  sessions: {},
  waiting: 0,
  busy: 0,
})

const approval = (sessionId: string, id: string, projectId: string | null): Approval => ({
  permission_id: id,
  session_id: sessionId,
  asked_seq: 1,
  project: projectId,
})

beforeEach(() => setToken(TOKEN))
afterEach(() => vi.unstubAllGlobals())

const show = (
  projects: ProjectSummary[],
  sessions: Session[] = [],
  opts: { busy?: string[]; approvals?: Approval[]; events?: Event[] } = {},
) => {
  const status = Object.fromEntries(
    sessions.map((s) => [s.id, { value: opts.busy?.includes(s.id) ? 'busy' : 'idle' }]),
  )
  return render(
    <ProjectsHome
      projects={projects}
      sessions={sessions}
      status={status}
      approvals={opts.approvals ?? []}
      events={opts.events ?? []}
      refetch={() => {}}
      now={NOW}
    />,
  )
}

const lanes = () => Array.from(document.querySelectorAll('a.lane')) as HTMLElement[]
const laneOf = (name: string) => lanes().find((l) => l.querySelector('.lane-title')?.textContent === name)!
const region = (name: string) => screen.getByRole('region', { name })

it('the header names the screen in the serif, sums it up in one line and offers Add project once', () => {
  show(
    [project('a'), project('b'), project('c'), project('d')],
    [one({ id: 's1', project: 'a' }), one({ id: 's2', project: 'b' }), one({ id: 's3', project: 'c' })],
    { busy: ['s2', 's3'], approvals: [approval('s1', 'x', 'a')] },
  )
  expect(screen.getByRole('heading', { level: 2, name: 'Projects' })).toHaveClass('serif')
  expect(document.querySelector('.home .project-summary')).toHaveTextContent('4 projects · ◐ 1 waiting on you · ● 2 working')
  expect(screen.getByText('◐ 1 waiting on you')).toHaveClass('count')
  const add = screen.getAllByRole('link', { name: 'Add project' })
  expect(add.map((a) => a.getAttribute('href'))).toEqual(['#/add'])
  expect(add[0]!.className).toContain('button--filled')
  expect(document.querySelector('.bento')).toBeNull()
})

it('nothing waiting and nothing working leaves both counts out of the summary', () => {
  show([project('a')])
  expect(document.querySelector('.home .project-summary')).toHaveTextContent(/^1 project$/)
})

it('one lane per project, each a link to its project, with its name and how many sessions', () => {
  show([project('prj-1', 'Champions Draw'), project('prj-2', 'Empty')], [one({ id: 's1', project: 'prj-1' })])
  const lane = laneOf('Champions Draw')
  expect(lane).toHaveAttribute('href', '#/projects/prj-1')
  expect(within(lane).getByText('1 session')).toBeInTheDocument()
  expect(within(lane).getByRole('img')).toBeInTheDocument()
  // a project no agent has worked in has no track, only the words
  const empty = laneOf('Empty')
  expect(within(empty).getByText('No agent has worked here yet.')).toBeInTheDocument()
  expect(within(empty).queryByRole('img')).toBeNull()
})

it('membership is Session.project, never the provider stamp project_id', () => {
  show([project('a')], [one({ id: 's1', project: null, project_id: 'a' }), one({ id: 's2', project: 'a', project_id: 'zzz' })])
  expect(within(laneOf('a')).getByText('1 session')).toBeInTheDocument()
})

it('a lane says what its project is doing: waiting, working, or idle since when', () => {
  show(
    [project('quiet'), project('working'), project('waiting'), project('never')],
    [
      one({ id: 's1', project: 'quiet' }),
      one({ id: 's2', project: 'working' }),
      one({ id: 's3', project: 'waiting' }),
      one({ id: 's4', project: 'never' }),
    ],
    {
      busy: ['s2'],
      approvals: [approval('s3', 'p', 'waiting')],
      events: [statusAt(1, 50, 'busy', 's1'), statusAt(2, 30, 'idle', 's1')],
    },
  )
  expect(within(laneOf('waiting')).getByText('◐ 1 waiting')).toHaveAttribute('data-live', 'true')
  expect(within(laneOf('working')).getByText('● 1 working')).toHaveAttribute('data-live', 'true')
  const since = new Date(NOW - 30 * 60_000).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
  expect(within(laneOf('quiet')).getByText(`○ idle since ${since}`)).not.toHaveAttribute('data-live')
  expect(within(laneOf('never')).getByText('○ idle')).toBeInTheDocument()
})

it('lanes come waiting, then working, then the rest by latest activity', () => {
  show(
    [project('q1'), project('w1'), project('a1'), project('q2'), project('a2'), project('w2')],
    [
      one({ id: 's1', project: 'w1' }),
      one({ id: 's2', project: 'w2' }),
      one({ id: 's3', project: 'a1' }),
      one({ id: 's4', project: 'a2' }),
      one({ id: 's5', project: 'q1' }),
      one({ id: 's6', project: 'q2' }),
    ],
    {
      busy: ['s1', 's2'],
      approvals: [approval('s4', 'x', 'a2'), approval('s3', 'y', 'a1')],
      events: [promptAt(1, 90, 'old', 's5'), promptAt(2, 10, 'new', 's6')],
    },
  )
  expect(lanes().map((l) => l.querySelector('.lane-title')?.textContent)).toEqual(['a1', 'a2', 'w1', 'w2', 'q2', 'q1'])
})

it('an approval of a session not loaded yet still makes its project wait', () => {
  show([project('b'), project('a')], [], { approvals: [approval('ghost', 'x', 'a')] })
  expect(lanes()[0]!.querySelector('.lane-title')).toHaveTextContent('a')
  expect(within(laneOf('a')).getByText('◐ 1 waiting')).toBeInTheDocument()
})

it('a project’s track is the union of its sessions, and the lanes sum up the wait across projects', () => {
  show(
    [project('a', 'Alpha'), project('b', 'Beta')],
    [one({ id: 's1', project: 'a', provider: 'claude' }), one({ id: 's2', project: 'a' }), one({ id: 's3', project: 'b' })],
    {
      busy: ['s2'],
      approvals: [approval('s2', 'w', 'a')],
      events: [
        statusAt(1, 60, 'busy', 's1'),
        statusAt(2, 30, 'idle', 's1'),
        statusAt(3, 45, 'busy', 's2'),
        askedAt(4, 15, 'w', {}, 's2'),
        askedAt(5, 50, 'v', {}, 's3'),
        repliedAt(6, 40, 'v', {}, 's3'),
      ],
    },
  )
  const alpha = laneOf('Alpha')
  const work = alpha.querySelectorAll('.lane-work')
  expect(work).toHaveLength(1)
  expect((work[0] as HTMLElement).style.right).toBe('0%')
  expect((work[0] as HTMLElement).style.width).toBe('50%')
  expect(within(alpha).getByRole('img')).toHaveAccessibleName('Alpha: worked 1 h, waited on you 15 min in the last 2 hours.')
  const summary = region('Across your projects, last 2 hours')
  expect(within(summary).getByText('Agents waited on you 25 min in 2 projects.')).toBeInTheDocument()
  expect(within(summary).getByText('One is waiting now, in Alpha.')).toHaveClass('lanes-now')
})

it('with no wait anywhere the home says nothing waited, and a short wait counts only its own project', () => {
  const { unmount } = show([project('a'), project('b')], [one({ id: 's1', project: 'a' })], {
    events: [statusAt(1, 30, 'busy', 's1'), statusAt(2, 10, 'idle', 's1')],
  })
  expect(within(region('Across your projects, last 2 hours')).getByText('Nothing waited on you.')).toBeInTheDocument()
  expect(screen.queryByText(/(^|\D)0 (min|projects)/)).toBeNull()
  unmount()
  show([project('a', 'Alpha'), project('b')], [one({ id: 's1', project: 'a' }), one({ id: 's2', project: 'b' })], {
    approvals: [approval('s1', 'w', 'a')],
    events: [askedAt(1, 0.2, 'w', {}, 's1')],
  })
  expect(screen.getByText('Agents waited on you under a minute in 1 project.')).toBeInTheDocument()
})

it('a busy session with a pending approval is waiting, not working', () => {
  show(
    [project('a', 'Alpha')],
    [one({ id: 's1', project: 'a', title: 'asks' }), one({ id: 's2', project: 'a', title: 'runs' })],
    { busy: ['s1', 's2'], approvals: [approval('s1', 'w', 'a')], events: [statusAt(1, 0.2, 'busy', 's2')] },
  )
  expect(document.querySelector('.home .project-summary')).toHaveTextContent('1 project · ◐ 1 waiting on you · ● 1 working')
  const lane = laneOf('Alpha')
  expect(within(lane).getByText('◐ 1 waiting')).toBeInTheDocument()
  expect(within(lane).getByText('● 1 working')).toBeInTheDocument()
  const rows = within(region('Working now')).getAllByRole('link')
  expect(rows.map((r) => r.getAttribute('href'))).toEqual(['#/sessions/s2'])
  expect(within(rows[0]!).getByText('● under a minute')).toBeInTheDocument()
})

it('the chronicle tells every registered project’s sessions, with the project as a link, and filters by project', async () => {
  const u = userEvent.setup()
  show(
    [project('a', 'Alpha'), project('b', 'Beta'), project('c', 'Quiet')],
    [one({ id: 's1', project: 'a', provider: 'claude' }), one({ id: 's2', project: 'b', provider: 'opencode' }), one({ id: 's9', project: null })],
    { events: [promptAt(1, 30, 'one', 's1'), promptAt(2, 20, 'two', 's2'), promptAt(3, 10, 'stray', 's9')] },
  )
  const chron = region('Chronicle')
  const said = () => Array.from(chron.querySelectorAll('.chron-text')).map((a) => a.textContent)
  expect(said()).toEqual(['You asked “two”', 'You asked “one”'])
  const first = chron.querySelector('.chron-row') as HTMLElement
  expect(within(first).getByRole('link', { name: 'Beta' })).toHaveAttribute('href', '#/projects/b')
  expect(within(first).getByText('OpenCode')).toBeInTheDocument()
  expect(within(first).getByRole('link', { name: /two/ })).toHaveAttribute('href', '#/sessions/s2')

  const chips = within(within(chron).getByRole('group', { name: 'Show' })).getAllByRole('button')
  expect(chips.map((c) => c.textContent)).toEqual(['All', 'Alpha', 'Beta'])
  await u.click(within(chron).getByRole('button', { name: 'Alpha' }))
  expect(said()).toEqual(['You asked “one”'])
  await u.click(within(chron).getByRole('button', { name: 'Alpha' }))
  expect(said()).toHaveLength(2)
})

it('waiting for you shows at most two approvals across projects, each with its project, then the inbox', () => {
  stubQueuedFetch()
  show(
    [project('a', 'Alpha'), project('b', 'Beta')],
    [one({ id: 's1', project: 'a', title: 'api' }), one({ id: 's2', project: 'b', title: 'web' })],
    { approvals: [approval('s1', 'x', 'a'), approval('s2', 'y', 'b'), approval('s2', 'z', 'b'), approval('s9', 'o', null)] },
  )
  const rail = region('Waiting for you')
  expect(rail).toHaveAttribute('data-attention', 'true')
  expect(within(rail).getAllByRole('button', { name: 'Approve' })).toHaveLength(2)
  expect(within(rail).getAllByRole('button', { name: 'Reject' })).toHaveLength(2)
  expect(within(rail).getByText('x')).toBeInTheDocument()
  expect(within(rail).getByText('y')).toBeInTheDocument()
  expect(within(rail).queryByText('z')).toBeNull()
  expect(within(rail).getByRole('link', { name: 'Alpha' })).toHaveAttribute('href', '#/projects/a')
  expect(within(rail).getByRole('link', { name: 'api' })).toHaveAttribute('href', '#/sessions/s1')
  expect(within(rail).getByText('1 more waiting.')).toBeInTheDocument()
  expect(within(rail).getByRole('link', { name: 'Approvals inbox' })).toHaveAttribute('href', '#/approvals')
})

it('with nothing waiting the rail says so quietly, with no accent', () => {
  show([project('a')], [one({ id: 's1', project: 'a' })])
  expect(screen.getByText('Nothing is waiting.')).toBeInTheDocument()
  expect(screen.queryByRole('region', { name: 'Waiting for you' })).toBeNull()
  expect(document.querySelector('[data-attention]')).toBeNull()
})

it('working now lists every busy session across projects with how long it has run, each a link', () => {
  show(
    [project('a', 'Alpha'), project('b', 'Beta')],
    [
      one({ id: 's1', project: 'a', provider: 'claude', title: 'fix login' }),
      one({ id: 's2', project: 'b', title: 'docs' }),
      one({ id: 's3', project: 'b', title: 'idle one' }),
    ],
    { busy: ['s1', 's2'], events: [statusAt(1, 12, 'busy', 's1')] },
  )
  const now = region('Working now')
  const rows = within(now).getAllByRole('link')
  expect(rows.map((r) => r.getAttribute('href'))).toEqual(['#/sessions/s1', '#/sessions/s2'])
  expect(within(rows[0]!).getByText('Alpha · Claude')).toBeInTheDocument()
  expect(within(rows[0]!).getByText('● 12 min')).toBeInTheDocument()
  expect(within(rows[0]!).getByText('fix login')).toBeInTheDocument()
  expect(within(rows[1]!).getByText('● Working')).toBeInTheDocument()
})

it('nothing busy, no working now region', () => {
  show([project('a')], [one({ id: 's1', project: 'a' })])
  expect(screen.queryByRole('region', { name: 'Working now' })).toBeNull()
})

it('names render as text, never as markup', () => {
  const xss = '<img src=x onerror=alert(1)>'
  show([{ ...project('a', xss), path: xss }], [one({ id: 's1', project: 'a', title: xss })], {
    events: [promptAt(1, 5, xss, 's1')],
  })
  expect(screen.getAllByText(xss).length).toBeGreaterThanOrEqual(2)
  expect(document.querySelector('img')).toBeNull()
})
