import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { components } from '../api/schema'
import { ago, askedAt, NOW, promptAt, repliedAt, statusAt } from '../test/events'
import { json, SIDE_PROJECT, stubSide } from '../test/fetch'
import { one, stubQueuedFetch, TOKEN } from '../test/harness'
import { setToken } from '../token/token'
import { ProjectScreen } from './ProjectScreens'

type Event = components['schemas']['Event']
type Approval = components['schemas']['Approval']
type Session = components['schemas']['Session']
type ProjectSummary = components['schemas']['ProjectSummary']

const PROJECT: ProjectSummary = { ...SIDE_PROJECT, name: 'Champions Draw' }

const approval = (sessionId: string, id: string, project: string | null = 'p1'): Approval => ({
  session_id: sessionId,
  permission_id: id,
  asked_seq: 1,
  project,
})

const member = (n: number, over: Partial<Session> = {}): Session =>
  ({ ...one({ id: `s${n}`, title: `work ${n}` }), directory: 'C:\\work\\p1', ...over }) as Session

beforeEach(() => {
  setToken(TOKEN)
  // the side reads (repo, git status) answer only while a project route is shown
  history.replaceState(null, '', '/#/projects/p1')
})
afterEach(() => {
  vi.unstubAllGlobals()
  history.replaceState(null, '', '/')
})

const show = (
  sessions: Session[],
  opts: {
    busy?: string[]
    approvals?: Approval[]
    events?: Event[]
    onChanged?: () => void
    onRemoved?: () => void
    onStarted?: (id: string) => void
  } = {},
) => {
  const status = Object.fromEntries(sessions.map((s) => [s.id, { value: opts.busy?.includes(s.id) ? 'busy' : 'idle' }]))
  return render(
    <ProjectScreen
      project={PROJECT}
      sessions={sessions}
      status={status}
      approvals={opts.approvals ?? []}
      events={opts.events ?? []}
      refetch={() => {}}
      onChanged={opts.onChanged ?? (() => {})}
      onRemoved={opts.onRemoved ?? (() => {})}
      onStarted={opts.onStarted ?? (() => {})}
      now={NOW}
    />,
  )
}

const regions = () => screen.getAllByRole('region').map((r) => r.getAttribute('aria-label'))
const cellNamed = (name: string) => screen.getByRole('region', { name })
const lanes = () => Array.from(document.querySelectorAll('button.lane')) as HTMLElement[]

// --- the header --------------------------------------------------------------------------------

it('the header: back to Projects, the name, the path, then the branch and a summary of the sessions', async () => {
  stubQueuedFetch()
  stubSide({ repo: [json(200, { git: true, branch: 'feat/i18n' })] })
  show([member(1), member(2), member(3)], { busy: ['s1'], approvals: [approval('s3', 'a'), approval('s3', 'b')] })

  expect(screen.getByRole('link', { name: 'Projects' })).toHaveAttribute('href', '#/')
  expect(screen.getByRole('heading', { level: 2, name: 'Champions Draw' })).toBeInTheDocument()
  expect(screen.getByText('C:\\work\\p1', { selector: '.project-header .row-dir' })).toBeInTheDocument()
  expect(screen.getByText('3 sessions · 1 waiting · 1 working')).toBeInTheDocument()
  expect(await screen.findByText('feat/i18n', { selector: '.project-branch span' })).toBeInTheDocument()
})

it('one session and nothing else reads in the singular', () => {
  stubQueuedFetch()
  show([member(1)])
  expect(screen.getByText('1 session · 0 waiting · 0 working')).toBeInTheDocument()
})

it('rename sends the trimmed name and reports back; the path never changes', async () => {
  const calls = stubQueuedFetch(json(200, { ...PROJECT, name: 'Draw' }))
  const onChanged = vi.fn()
  const u = userEvent.setup()
  show([], { onChanged })

  await u.click(screen.getByRole('button', { name: 'Rename' }))
  const field = screen.getByRole('textbox', { name: 'Project name' })
  expect(field).toHaveValue('Champions Draw')
  await u.clear(field)
  await u.type(field, '  Draw  ')
  await u.click(screen.getByRole('button', { name: 'Save' }))

  await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(1))
  expect(calls.map((c) => [c.method, c.url, c.body])).toEqual([['PATCH', '/api/v1/projects/p1', '{"name":"Draw"}']])
  expect(screen.queryByRole('textbox', { name: 'Project name' })).toBeNull()
})

it('rename refuses an empty name before asking, and a refused rename says so in fixed words', async () => {
  stubQueuedFetch(json(400, { error: { code: 'bad_request', message: 'name: <raw node text>' } }))
  const u = userEvent.setup()
  show([])

  await u.click(screen.getByRole('button', { name: 'Rename' }))
  const field = screen.getByRole('textbox', { name: 'Project name' })
  await u.clear(field)
  await u.type(field, '   ')
  expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  await u.type(field, 'ok')
  await u.click(screen.getByRole('button', { name: 'Save' }))

  expect(await screen.findByRole('alert')).toHaveTextContent('That name was refused: use 1 to 80 characters.')
  expect(screen.queryByText(/raw node text/)).toBeNull()
})

it('remove asks first, says what stays, and only the confirm sends the DELETE', async () => {
  const calls = stubQueuedFetch(new Response(null, { status: 204 }))
  const onRemoved = vi.fn()
  const u = userEvent.setup()
  show([member(1)], { onRemoved })

  await u.click(screen.getByRole('button', { name: 'Remove' }))
  expect(screen.getByText(/The folder, its sessions and their history stay/)).toBeInTheDocument()
  await u.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(calls).toHaveLength(0)

  await u.click(screen.getByRole('button', { name: 'Remove' }))
  await u.click(screen.getByRole('button', { name: 'Remove project' }))

  await waitFor(() => expect(onRemoved).toHaveBeenCalledTimes(1))
  expect(calls.map((c) => [c.method, c.url])).toEqual([['DELETE', '/api/v1/projects/p1']])
})

// The repository facts live behind a header button, not in a cell at the bottom of the page.
const openRepo = async () => {
  const button = screen.getByRole('button', { name: 'Repository' })
  await userEvent.click(button)
  return { button, popup: screen.getByRole('dialog', { name: 'Repository' }) }
}

it('repository opens from a header button as a popup, and Escape closes it back to the button', async () => {
  stubQueuedFetch()
  show([])
  const button = screen.getByRole('button', { name: 'Repository' })
  expect(button).toHaveAttribute('aria-expanded', 'false')
  expect(button.closest('.project-actions')).not.toBeNull()
  expect(screen.queryByRole('dialog', { name: 'Repository' })).toBeNull()
  const { popup } = await openRepo()
  expect(button).toHaveAttribute('aria-expanded', 'true')
  expect(popup.closest('.thread')).toBeNull()
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('dialog', { name: 'Repository' })).toBeNull()
  expect(button).toHaveFocus()
})

it('the header actions are icon buttons, and New session is the one filled button with its word', () => {
  stubQueuedFetch()
  show([])
  const actions = document.querySelector('.project-actions') as HTMLElement
  const buttons = within(actions).getAllByRole('button')
  expect(buttons.map((b) => b.getAttribute('aria-label') ?? b.textContent)).toEqual(['Repository', 'Rename', 'Remove', 'New session'])
  for (const b of buttons.slice(0, 3)) {
    expect(b).toHaveAttribute('title', b.getAttribute('aria-label'))
    expect(b.textContent).toBe('')
    expect(b.className).toContain('button--icon')
  }
  const start = screen.getByRole('button', { name: 'New session' })
  expect(start).toHaveTextContent('New session')
  expect(start.className).toContain('button--filled')
})

it('repository popup closes on a click outside it', async () => {
  stubQueuedFetch()
  show([])
  await openRepo()
  await userEvent.click(screen.getByRole('heading', { level: 2 }))
  expect(screen.queryByRole('dialog', { name: 'Repository' })).toBeNull()
})

// --- the thread: lanes, chronicle, and the rail -------------------------------------------------

it('the screen reads waiting first, then the lanes, the chronicle, the working tree and the last commit', async () => {
  stubQueuedFetch()
  stubSide({ repo: [json(200, { git: true, branch: 'b', last_commit: { hash: 'c7d07b4', subject: 's', author: 'K', time: ago(30) } })] })
  show([member(1)], { approvals: [approval('s1', 'a')] })
  await screen.findByRole('region', { name: 'Last commit' })
  // DOM order is the one-column order: approvals first on a phone (design.md 20.1)
  expect(regions()).toEqual([
    'Waiting for you',
    'When your agents worked, last 2 hours',
    'Chronicle',
    'Working tree',
    'Last commit',
  ])
  expect(document.querySelector('.bento')).toBeNull()
  expect(screen.queryByRole('region', { name: 'Recent activity' })).toBeNull()
})

it('waiting for you holds the project’s approvals with Approve and Reject, and earns the accent', () => {
  stubQueuedFetch()
  show([member(1), member(2)], { approvals: [approval('s1', 'a'), approval('elsewhere', 'z', 'p2')] })
  const rail = cellNamed('Waiting for you')
  expect(within(rail).getByRole('button', { name: 'Approve' })).toBeInTheDocument()
  expect(within(rail).getByRole('button', { name: 'Reject' })).toBeInTheDocument()
  expect(within(rail).getByRole('link', { name: 'work 1' })).toHaveAttribute('href', '#/sessions/s1')
  expect(rail).toHaveAttribute('data-attention', 'true')
  expect(within(rail).queryByText('z')).toBeNull()
})

it('an approval of this project whose session is not loaded yet is counted, never hidden', () => {
  stubQueuedFetch()
  show([member(1)], { approvals: [approval('ghost', 'a')] })
  expect(within(cellNamed('Waiting for you')).getByText('1 pending for a session not loaded yet')).toBeInTheDocument()
})

it('with nothing waiting the rail says so in one quiet line: no region and no accent', () => {
  stubQueuedFetch()
  show([member(1)])
  expect(screen.getByText('Nothing is waiting.')).toBeInTheDocument()
  expect(screen.queryByRole('region', { name: 'Waiting for you' })).toBeNull()
  expect(document.querySelector('[data-attention]')).toBeNull()
})

it('one lane per session: provider, status in a glyph and a word, and the title', () => {
  stubQueuedFetch()
  show(
    [
      member(1, { provider: 'claude', directory: 'C:\\work\\p1\\web' }),
      member(2, { provider: 'opencode' }),
      member(3, { provider: 'claude', title: '' }),
    ],
    { busy: ['s2'], approvals: [approval('s1', 'a')] },
  )
  const ls = lanes()
  expect(ls).toHaveLength(3)
  expect(within(ls[0]!).getByText('Claude')).toBeInTheDocument()
  expect(within(ls[0]!).getByText('◐ Waiting')).toBeInTheDocument()
  expect(within(ls[0]!).getByText('work 1')).toBeInTheDocument()
  expect(within(ls[0]!).getByText('web', { selector: '.lane-dir' })).toBeInTheDocument()
  expect(ls[1]!.querySelector('.lane-dir')).toBeNull()
  expect(within(ls[1]!).getByText('● Working')).toBeInTheDocument()
  expect(within(ls[2]!).getByText('○ Idle')).toBeInTheDocument()
  expect(within(ls[2]!).getByText('s3')).toBeInTheDocument()
  for (const l of ls) expect(l).toHaveAttribute('aria-pressed', 'false')
})

it('a lane draws work, waits and prompts in the window, and its track is one image with a sentence', () => {
  stubQueuedFetch()
  show([member(1, { provider: 'claude', title: 'fix login' })], {
    busy: ['s1'],
    approvals: [approval('s1', 'per_w')],
    events: [promptAt(1, 60, 'go'), statusAt(2, 60, 'busy'), askedAt(3, 30, 'per_w', { action: 'Bash', resources: ['ls'] })],
  })
  const lane = lanes()[0]!
  const track = within(lane).getByRole('img')
  expect(track).toHaveAccessibleName('Claude, fix login: worked 1 h, waited on you 30 min, 1 prompt in the last 2 hours.')
  // bars are placed from the right edge (now), so their CSS minimum width never crosses the now line
  const work = lane.querySelector('.lane-work') as HTMLElement
  expect(work.style.right).toBe('0%')
  expect(work.style.width).toBe('50%')
  expect(work.style.left).toBe('')
  const wait = lane.querySelector('.lane-wait') as HTMLElement
  expect(wait.style.right).toBe('0%')
  expect(wait.style.width).toBe('25%')
  expect((lane.querySelector('.lane-tick') as HTMLElement).style.left).toBe('50%')
  expect(lane.querySelector('.lane-now')).not.toBeNull()
  expect(screen.getByText('working')).toBeInTheDocument()
  expect(screen.getByText('waiting on you')).toBeInTheDocument()
  expect(screen.getByText('your prompt')).toBeInTheDocument()
})

it('the lanes sum up the wait, and say how many wait now', () => {
  stubQueuedFetch()
  const events = [askedAt(1, 50, 'x', {}, 's1'), repliedAt(2, 40, 'x', {}, 's1'), askedAt(3, 10, 'y', {}, 's2')]
  const { unmount } = show([member(1), member(2)], { approvals: [approval('s2', 'y')], events })
  const region = cellNamed('When your agents worked, last 2 hours')
  expect(within(region).getByText('They waited on you 20 min in total.')).toBeInTheDocument()
  expect(within(region).getByText('One is waiting now.')).toBeInTheDocument()
  unmount()
  show([member(1), member(2)], { approvals: [approval('s1', 'x'), approval('s2', 'y')], events: [] })
  expect(screen.getByText('2 are waiting now.')).toBeInTheDocument()
})

it('a wait asked seconds ago still shows: it ends at now and the stylesheet gives it a minimum width', () => {
  stubQueuedFetch()
  show([member(1)], { approvals: [approval('s1', 'per_new')], events: [askedAt(1, 0.2, 'per_new')] })
  const wait = lanes()[0]!.querySelector('.lane-wait') as HTMLElement
  expect(wait).not.toBeNull()
  expect(wait.style.right).toBe('0%')
  expect(parseFloat(wait.style.width)).toBeLessThan(1)
  expect(within(lanes()[0]!).getByRole('img')).toHaveAccessibleName('Fake, work 1: waited on you under a minute in the last 2 hours.')
  expect(screen.getByText('They waited on you under a minute in total.')).toBeInTheDocument()
})

it('with no wait at all the lanes say nothing waited, never "0 min"', () => {
  stubQueuedFetch()
  show([member(1)], { events: [statusAt(1, 30, 'busy'), statusAt(2, 10, 'idle')] })
  expect(screen.getByText('Nothing waited on you.')).toBeInTheDocument()
  expect(screen.queryByText(/(^|\D)0 min/)).toBeNull()
})

it('a busy session with a pending approval is waiting, not also working', () => {
  stubQueuedFetch()
  show([member(1), member(2)], { busy: ['s1', 's2'], approvals: [approval('s1', 'a')] })
  expect(screen.getByText('2 sessions · 1 waiting · 1 working')).toBeInTheDocument()
  expect(within(lanes()[0]!).getByText('◐ Waiting')).toBeInTheDocument()
  expect(within(lanes()[0]!).queryByText('● Working')).toBeNull()
})

it('a project with no sessions is quiet, in the editorial voice', () => {
  stubQueuedFetch()
  show([])
  const region = cellNamed('When your agents worked, last 2 hours')
  expect(within(region).getByText('The project is quiet.')).toHaveClass('serif')
  expect(within(region).getByText('No agent has worked in this folder yet.')).toBeInTheDocument()
  expect(lanes()).toHaveLength(0)
})

it('the chronicle tells this project’s sessions in sentences, newest first, never raw payloads', () => {
  stubQueuedFetch()
  show([member(1, { provider: 'claude' })], {
    approvals: [approval('s1', 'per_1')],
    events: [
      promptAt(1, 30, 'add a test'),
      askedAt(2, 20, 'per_1', { action: 'Bash', resources: ['npm test'] }),
      promptAt(3, 10, 'not mine', 'other'),
    ],
  })
  const chron = cellNamed('Chronicle')
  const said = Array.from(chron.querySelectorAll('.chron-row .chron-text')).map((a) => a.textContent)
  expect(said).toEqual(['Claude asked to run npm test', 'You asked “add a test”'])
  expect(within(chron).getByText('◐ Waiting')).toHaveAttribute('data-tone', 'accent')
  expect(chron.querySelector('pre')).toBeNull()
  expect(within(chron).getAllByRole('link')[0]).toHaveAttribute('href', '#/sessions/s1')
  expect(within(chron).getAllByText('Claude', { selector: '.chron-who span' })).toHaveLength(2)
})

it('the chronicle holds the latest rows only, and the rest is one click away', async () => {
  stubQueuedFetch()
  const events = Array.from({ length: 15 }, (_, i) => promptAt(i + 1, 60 - i, `p${i + 1}`))
  show([member(1)], { events })
  const chron = cellNamed('Chronicle')
  const said = () => Array.from(chron.querySelectorAll('.chron-text')).map((a) => a.textContent)
  expect(said()).toHaveLength(12)
  expect(said()).not.toContain('You asked “p3”')
  expect(said()).toContain('You asked “p4”')
  await userEvent.click(within(chron).getByRole('button', { name: 'Show 3 earlier' }))
  expect(said()).toHaveLength(15)
})

it('a lane and a chip are one filter: pressing either shows that session only, pressing again clears', async () => {
  stubQueuedFetch()
  const u = userEvent.setup()
  show([member(1, { provider: 'claude' }), member(2, { provider: 'opencode' })], {
    events: [promptAt(1, 30, 'one', 's1'), promptAt(2, 20, 'two', 's2')],
  })
  const chron = cellNamed('Chronicle')
  const rows = () => Array.from(chron.querySelectorAll('.chron-text')).map((a) => a.textContent)
  const chips = within(within(chron).getByRole('group', { name: 'Show' })).getAllByRole('button')
  expect(chips.map((c) => c.textContent)).toEqual(['All', 'Claude', 'OpenCode'])
  expect(chips[0]).toHaveAttribute('aria-pressed', 'true')

  await u.click(lanes()[1]!)
  expect(rows()).toEqual(['You asked “two”'])
  expect(lanes()[1]).toHaveAttribute('aria-pressed', 'true')
  expect(within(chron).getByRole('button', { name: 'OpenCode' })).toHaveAttribute('aria-pressed', 'true')
  expect(within(chron).getByRole('link', { name: 'Open the session' })).toHaveAttribute('href', '#/sessions/s2')

  await u.click(lanes()[1]!)
  expect(rows()).toEqual(['You asked “two”', 'You asked “one”'])

  await u.click(within(chron).getByRole('button', { name: 'Claude' }))
  expect(rows()).toEqual(['You asked “one”'])
  expect(lanes()[0]).toHaveAttribute('aria-pressed', 'true')
  await u.click(within(chron).getByRole('button', { name: 'All' }))
  expect(rows()).toHaveLength(2)
})

it('two sessions of one provider are told apart by their titles', () => {
  stubQueuedFetch()
  show([member(1, { provider: 'claude', title: 'api' }), member(2, { provider: 'claude', title: 'web' })], {
    events: [promptAt(1, 30, 'x', 's2')],
  })
  const chron = cellNamed('Chronicle')
  const chips = within(within(chron).getByRole('group', { name: 'Show' })).getAllByRole('button')
  expect(chips.map((c) => c.textContent)).toEqual(['All', 'api', 'web'])
  expect(within(chron).getByText('web', { selector: '.chron-who span' })).toBeInTheDocument()
})

it('a project with no events says nothing has happened yet', () => {
  stubQueuedFetch()
  show([member(1)])
  expect(within(cellNamed('Chronicle')).getByText('Nothing has happened yet.')).toBeInTheDocument()
})

const TREE = {
  status: ' M a.ts\nM  web/b.ts\n?? docs/c.md\n',
  files: [
    { path: 'a.ts', status: ' M' },
    { path: 'web/b.ts', status: 'M ' },
    { path: 'docs/c.md', status: '??' },
  ],
  diff_stat: '',
  diff:
    'diff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts\n@@ -1 +1,2 @@\n-x\n+y\n+z\n' +
    'diff --git a/web/b.ts b/web/b.ts\n--- a/web/b.ts\n+++ b/web/b.ts\n@@ -1,2 +1 @@\n-p\n-q\n+r\n',
  truncated: false,
  not_git_repo: false,
}

it('the working tree reads through the session at the project folder, sums it up and lists the files', async () => {
  stubQueuedFetch()
  const side = stubSide({ git: [json(200, TREE)] })
  show([member(1, { directory: 'C:\\work\\p1\\web' }), member(2)])

  const tree = cellNamed('Working tree')
  expect(await within(tree).findByText('+3', { selector: '.add-ink' })).toBeInTheDocument()
  expect(tree.querySelector('.tree-totals')).toHaveTextContent('+3 −3')
  expect(tree.querySelector('.del-ink')).toHaveTextContent('−3')
  expect(
    within(tree).getByText('3 files · 1 staged · 2 unstaged. One tree for every session in this repository.'),
  ).toBeInTheDocument()
  const files = within(tree).getAllByRole('listitem')
  expect(files.map((f) => f.querySelector('.tree-name')?.textContent)).toEqual(['a.ts', 'b.ts', 'c.md'])
  expect(files.map((f) => f.querySelector('.tree-dir')?.textContent ?? '')).toEqual(['', 'web', 'docs'])
  expect(files.map((f) => f.querySelector('.tree-code')?.getAttribute('title'))).toEqual(['Modified', 'Modified', 'Untracked'])
  expect(files.map((f) => f.querySelector('.tree-code')?.textContent)).toEqual(['M', 'M', '?'])
  expect(files.map((f) => f.querySelector('.tree-count')?.textContent)).toEqual(['+2 −1', '+1 −2', 'new'])
  expect(within(tree).getByText('Show the diff')).toBeInTheDocument()
  expect(side.filter((c) => c.url.startsWith('/api/v1/git/status')).map((c) => c.url)).toEqual([
    '/api/v1/git/status?session_id=s2',
  ])
})

it('the working tree lists eight files, then says how many more', async () => {
  stubQueuedFetch()
  const files = Array.from({ length: 11 }, (_, i) => ({ path: `f${i}.ts`, status: ' M' }))
  stubSide({ git: [json(200, { ...TREE, files, diff: '', truncated: true })] })
  show([member(1)])
  const tree = cellNamed('Working tree')
  expect(await within(tree).findByText('and 3 more')).toBeInTheDocument()
  expect(within(tree).getAllByRole('listitem')).toHaveLength(8)
  expect(within(tree).getByText('The diff was cut: the line counts are not the whole change.')).toBeInTheDocument()
})

it('an untracked folder keeps its trailing slash as the name, and the letters follow git', async () => {
  stubQueuedFetch()
  const files = [
    { path: 'node/', status: '??' },
    { path: 'web/dist/', status: '??' },
    { path: 'a.ts', status: 'UU' },
    { path: 'b.ts', status: 'AA' },
    { path: 'c.ts', status: 'DD' },
    { path: 'd.ts', status: 'DU' },
    { path: 'e.ts', status: 'A ' },
  ]
  stubSide({ git: [json(200, { ...TREE, files, diff: '' })] })
  show([member(1)])
  const tree = cellNamed('Working tree')
  await within(tree).findByText('node/')
  const rows = within(tree).getAllByRole('listitem')
  expect(rows.map((f) => f.querySelector('.tree-name')?.textContent)).toEqual(['node/', 'dist/', 'a.ts', 'b.ts', 'c.ts', 'd.ts', 'e.ts'])
  expect(rows.map((f) => f.querySelector('.tree-dir')?.textContent ?? '')).toEqual(['', 'web', '', '', '', '', ''])
  expect(rows.map((f) => f.querySelector('.tree-code')?.textContent)).toEqual(['?', '?', 'U', 'U', 'U', 'U', 'A'])
  expect(rows.map((f) => f.querySelector('.tree-code')?.getAttribute('title'))).toEqual([
    'Untracked',
    'Untracked',
    'Conflict',
    'Conflict',
    'Conflict',
    'Conflict',
    'Added',
  ])
})

it('the working tree says when the folder is not a repository, and waits for a session otherwise', async () => {
  stubQueuedFetch()
  const { unmount } = show([member(1)])
  expect(await within(cellNamed('Working tree')).findByText('Not a Git repository')).toBeInTheDocument()
  unmount()
  show([])
  expect(within(cellNamed('Working tree')).getByText('Changes show once an agent works here.')).toBeInTheDocument()
})

it('the last commit sits under the tree with its age, how far behind, its hash and subject', async () => {
  stubQueuedFetch()
  stubSide({
    repo: [json(200, { git: true, behind: 2, last_commit: { hash: 'c7d07b4', subject: 'docs: <b>x</b>', author: 'K', time: new Date(Date.now() - 3 * 3600_000).toISOString() } })],
  })
  show([])
  const block = await screen.findByRole('region', { name: 'Last commit' })
  expect(within(block).getByText('Last commit · 3h ago · 2 behind')).toBeInTheDocument()
  expect(within(block).getByText('c7d07b4')).toBeInTheDocument()
  expect(within(block).getByText('docs: <b>x</b>')).toBeInTheDocument()
  expect(document.querySelector('b')).toBeNull()
})

it('no last commit, no block', async () => {
  stubQueuedFetch()
  stubSide({ repo: [json(200, { git: true, branch: 'main' })] })
  show([])
  await screen.findByText('main', { selector: '.project-branch span' })
  expect(screen.queryByRole('region', { name: 'Last commit' })).toBeNull()
})

it('the header puts the branch and how far ahead of its base beside the name', async () => {
  stubQueuedFetch()
  stubSide({ repo: [json(200, { git: true, branch: 'feat/projects', base: 'origin/main', ahead: 4 })] })
  show([])
  expect(await screen.findByText('4 ahead of origin/main')).toBeInTheDocument()
  expect(screen.getByRole('heading', { level: 2, name: 'Champions Draw' })).toHaveClass('serif')
})

it('repository shows every field the Node read, as text', async () => {
  stubQueuedFetch()
  stubSide({
    repo: [
      json(200, {
        git: true,
        origin: 'github.com/khincer/<b>tsukuru</b>',
        branch: 'feat/projects',
        base: 'origin/main',
        ahead: 2,
        behind: 1,
        identity: { name: 'Kirk', email: 'k@example.com' },
        github_user: 'octocat',
        stashes: 3,
        tags: 'v0.4.2',
        last_commit: { hash: 'c7d07b4', subject: 'docs(plan): record', author: 'Kirk', time: new Date().toISOString() },
      }),
    ],
  })
  show([])
  const { popup: cell } = await openRepo()
  expect(await within(cell).findByText('github.com/khincer/<b>tsukuru</b>')).toBeInTheDocument()
  expect(document.querySelector('b')).toBeNull()
  expect(within(cell).getByText('feat/projects from origin/main')).toBeInTheDocument()
  expect(within(cell).getByText('2 ahead · 1 behind')).toBeInTheDocument()
  expect(within(cell).getByText('Kirk <k@example.com>')).toBeInTheDocument()
  expect(within(cell).getByText('octocat')).toBeInTheDocument()
  expect(within(cell).getByText('3')).toBeInTheDocument()
  expect(within(cell).getByText('v0.4.2')).toBeInTheDocument()
  expect(within(cell).getByText('c7d07b4 docs(plan): record')).toBeInTheDocument()
})

it('repository says "Not a Git repository" when the Node answers git:false', async () => {
  stubQueuedFetch()
  show([])
  const { popup } = await openRepo()
  expect(await within(popup).findByText('Not a Git repository')).toBeInTheDocument()
})

it('New session opens the sheet under the header; Cancel closes it and gives focus back', async () => {
  stubQueuedFetch()
  const u = userEvent.setup()
  show([member(1)])

  const open = screen.getByRole('button', { name: 'New session' })
  await u.click(open)
  expect(screen.getByRole('dialog', { name: 'New session' })).toBeInTheDocument()
  expect(open).toHaveAttribute('aria-expanded', 'true')
  await u.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(open).toHaveFocus()
})

it('a started session is handed up with its id', async () => {
  stubQueuedFetch(json(202, { session_id: 'ses_9' }))
  const onStarted = vi.fn()
  const u = userEvent.setup()
  show([], { onStarted })

  await u.click(screen.getByRole('button', { name: 'New session' }))
  await screen.findByRole('radio', { name: /Fake/ })
  await u.type(screen.getByRole('textbox', { name: 'First prompt' }), 'go')
  await u.click(screen.getByRole('button', { name: 'Start' }))

  await waitFor(() => expect(onStarted).toHaveBeenCalledWith('ses_9'))
})