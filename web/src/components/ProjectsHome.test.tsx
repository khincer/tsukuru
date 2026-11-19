import { render, screen, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import type { components } from '../api/schema'
import { one } from '../test/harness'
import { ProjectsHome } from './ProjectsHome'

type ProjectSummary = components['schemas']['ProjectSummary']
type Approval = components['schemas']['Approval']
type Session = components['schemas']['Session']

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

const show = (
  projects: ProjectSummary[],
  sessions: Session[] = [],
  opts: { busy?: string[]; approvals?: Approval[] } = {},
) => {
  const status = Object.fromEntries(
    sessions.map((s) => [s.id, { value: opts.busy?.includes(s.id) ? 'busy' : 'idle' }]),
  )
  return render(<ProjectsHome projects={projects} sessions={sessions} status={status} approvals={opts.approvals ?? []} />)
}

const cells = () => Array.from(document.querySelectorAll('.bento > .cell')) as HTMLElement[]
const cellOf = (name: string) => screen.getByRole('region', { name })

it('the header names the screen, sums it up in one line and offers Add project', () => {
  show(
    [project('a'), project('b'), project('c'), project('d')],
    [one({ id: 's1', project: 'a' }), one({ id: 's2', project: 'b' }), one({ id: 's3', project: 'c' })],
    { busy: ['s2', 's3'], approvals: [approval('s1', 'x', 'a')] },
  )
  expect(screen.getByRole('heading', { level: 2, name: 'Projects' })).toBeInTheDocument()
  expect(screen.getByText('4 projects · 1 waiting · 2 working')).toBeInTheDocument()
  const add = screen.getAllByRole('link', { name: 'Add project' })
  expect(add.map((a) => a.getAttribute('href'))).toEqual(['#/add', '#/add'])
})

it('one cell per project with its name, path and a link to the project', () => {
  show([project('prj-1', 'Champions Draw')])
  const cell = cellOf('Champions Draw')
  expect(within(cell).getByRole('link', { name: 'Champions Draw' })).toHaveAttribute('href', '#/projects/prj-1')
  expect(within(cell).getByText('C:\\work\\prj-1')).toBeInTheDocument()
})

it('membership is Session.project, never the provider stamp project_id', () => {
  show([project('a')], [one({ id: 's1', project: null, project_id: 'a' }), one({ id: 's2', project: 'a', project_id: 'zzz' })])
  expect(within(cellOf('a')).getByText('1 session')).toBeInTheDocument()
})

it('session counts come per provider, each with its badge', () => {
  show(
    [project('a')],
    [
      one({ id: 's1', project: 'a', provider: 'claude' }),
      one({ id: 's2', project: 'a', provider: 'claude' }),
      one({ id: 's3', project: 'a', provider: 'opencode' }),
    ],
  )
  const cell = cellOf('a')
  const claude = cell.querySelector('[data-provider="claude"]') as HTMLElement
  const opencode = cell.querySelector('[data-provider="opencode"]') as HTMLElement
  expect(claude).toHaveTextContent('Claude2')
  expect(opencode).toHaveTextContent('OpenCode1')
})

it('cell size follows attention: waiting is large with its sessions, working is wide, quiet is small', () => {
  show(
    [project('quiet'), project('working'), project('waiting')],
    [
      one({ id: 's1', project: 'quiet' }),
      one({ id: 's2', project: 'working' }),
      one({ id: 's3', project: 'waiting', title: 'asks for npm install' }),
    ],
    { busy: ['s2'], approvals: [approval('s3', 'p', 'waiting')] },
  )
  expect(cellOf('waiting').className).toContain('cell--large')
  expect(within(cellOf('waiting')).getByRole('link', { name: /asks for npm install/ })).toHaveAttribute(
    'href',
    '#/sessions/s3',
  )
  expect(cellOf('waiting')).toHaveAttribute('data-attention', 'true')
  expect(within(cellOf('waiting')).getByText('1 waiting')).toBeInTheDocument()
  expect(cellOf('working').className).toContain('cell--wide')
  expect(cellOf('working')).not.toHaveAttribute('data-attention')
  expect(within(cellOf('working')).getByText('1 working')).toBeInTheDocument()
  expect(cellOf('quiet').className).not.toMatch(/cell--(wide|large)/)
  expect(within(cellOf('quiet')).queryByRole('list')).toBeNull()
})

it('cells come waiting, then working, then quiet, keeping the Node order inside each, with Add project last', () => {
  show(
    [project('q1'), project('w1'), project('a1'), project('q2'), project('a2'), project('w2')],
    [
      one({ id: 's1', project: 'w1' }),
      one({ id: 's2', project: 'w2' }),
      one({ id: 's3', project: 'a1' }),
      one({ id: 's4', project: 'a2' }),
    ],
    { busy: ['s1', 's2'], approvals: [approval('s4', 'x', 'a2'), approval('s3', 'y', 'a1')] },
  )
  expect(cells().map((c) => c.getAttribute('aria-label'))).toEqual(['a1', 'a2', 'w1', 'w2', 'q1', 'q2', 'Add project'])
  expect(cells().at(-1)?.className).toContain('cell--add')
})

it('the large cell lists at most three sessions, the waiting ones first', () => {
  const sessions = Array.from({ length: 5 }, (_, i) => one({ id: `s${i + 1}`, project: 'a', title: `work ${i + 1}` }))
  show([project('a')], sessions, { approvals: [approval('s5', 'x', 'a')] })
  const links = within(cellOf('a')).getAllByRole('link').filter((l) => l.getAttribute('href')?.startsWith('#/sessions/'))
  expect(links).toHaveLength(3)
  expect(links[0]).toHaveAttribute('href', '#/sessions/s5')
})

it('an approval of a session not loaded yet still makes its project wait', () => {
  show([project('a')], [], { approvals: [approval('ghost', 'x', 'a')] })
  expect(cellOf('a').className).toContain('cell--large')
})

it('names and paths render as text, never as markup', () => {
  const xss = '<img src=x onerror=alert(1)>'
  show([{ ...project('a', xss), path: xss }])
  expect(screen.getAllByText(xss)).toHaveLength(2)
  expect(document.querySelector('img')).toBeNull()
})
