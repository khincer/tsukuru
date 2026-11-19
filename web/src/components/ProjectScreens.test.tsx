import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { components } from '../api/schema'
import { json, SIDE_PROJECT, stubSide } from '../test/fetch'
import { one, stubQueuedFetch, TOKEN } from '../test/harness'
import { setToken } from '../token/token'
import { ProjectScreen } from './ProjectScreens'

type Event = components['schemas']['Event']
type Approval = components['schemas']['Approval']
type Session = components['schemas']['Session']
type ProjectSummary = components['schemas']['ProjectSummary']

const PROJECT: ProjectSummary = { ...SIDE_PROJECT, name: 'Champions Draw' }

const event = (seq: number, sessionId: string): Event =>
  ({ seq, ts: '2026-01-01T19:42:00Z', type: 'provider.session.error', session_id: sessionId, payload: {} }) as unknown as Event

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
    />,
  )
}

const cells = () => Array.from(document.querySelectorAll('.bento > .cell')) as HTMLElement[]
const cellNamed = (name: string) => screen.getByRole('region', { name })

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

// --- the cells ----------------------------------------------------------------------------------

it('cells come in the design.md 9 order, which is also the one-column collapse order', () => {
  stubQueuedFetch()
  show([member(1)], { events: [event(1, 's1')] })
  expect(cells().map((c) => c.getAttribute('aria-label'))).toEqual([
    'Attention',
    'Sessions',
    'Changes',
    'Recent activity',
  ])
  expect(cellNamed('Sessions').className).toContain('cell--large')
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
  expect(popup.closest('.bento')).toBeNull()
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('dialog', { name: 'Repository' })).toBeNull()
  expect(button).toHaveFocus()
})

it('the header actions are icon buttons: the name is the accessible name and shows on hover', () => {
  stubQueuedFetch()
  show([])
  const actions = document.querySelector('.project-actions') as HTMLElement
  const buttons = within(actions).getAllByRole('button')
  expect(buttons.map((b) => b.getAttribute('aria-label'))).toEqual(['Repository', 'New session', 'Rename', 'Remove'])
  for (const b of buttons) {
    expect(b).toHaveAttribute('title', b.getAttribute('aria-label'))
    expect(b.textContent).toBe('')
    expect(b.className).toContain('button--icon')
  }
})

it('repository popup closes on a click outside it', async () => {
  stubQueuedFetch()
  show([])
  await openRepo()
  await userEvent.click(screen.getByRole('heading', { level: 2 }))
  expect(screen.queryByRole('dialog', { name: 'Repository' })).toBeNull()
})

it('attention holds the project’s waiting approvals with Approve and Reject, and earns the accent', () => {
  stubQueuedFetch()
  show([member(1), member(2)], { approvals: [approval('s1', 'a'), approval('elsewhere', 'z', 'p2')] })
  const cell = cellNamed('Attention')
  expect(within(cell).getByRole('button', { name: 'Approve' })).toBeInTheDocument()
  expect(within(cell).getByRole('button', { name: 'Reject' })).toBeInTheDocument()
  expect(within(cell).getByRole('link', { name: 'work 1' })).toHaveAttribute('href', '#/sessions/s1')
  expect(cell).toHaveAttribute('data-attention', 'true')
  expect(within(cell).queryByText('z')).toBeNull()
})

it('an approval of this project whose session is not loaded yet is counted, never hidden', () => {
  stubQueuedFetch()
  show([member(1)], { approvals: [approval('ghost', 'a')] })
  expect(within(cellNamed('Attention')).getByText('1 pending for a session not loaded yet')).toBeInTheDocument()
})

it('attention with nothing waiting says so quietly and earns no accent', () => {
  stubQueuedFetch()
  show([member(1)])
  const cell = cellNamed('Attention')
  expect(within(cell).getByText('Nothing is waiting.')).toBeInTheDocument()
  expect(cell).not.toHaveAttribute('data-attention')
})

it('the sessions cell lists every provider’s sessions with subfolder, provider, status and age', () => {
  stubQueuedFetch()
  const now = Date.now()
  show(
    [
      member(1, { provider: 'claude', directory: 'C:\\work\\p1\\web', updated: now - 5 * 60_000 }),
      member(2, { provider: 'opencode', updated: now - 2 * 3600_000 }),
    ],
    { busy: ['s2'], approvals: [approval('s1', 'a')] },
  )
  const cell = cellNamed('Sessions')
  const rows = within(cell).getAllByRole('listitem')
  expect(within(rows[0]!).getByRole('link', { name: /work 1/ })).toHaveAttribute('href', '#/sessions/s1')
  expect(within(rows[0]!).getByText('web')).toBeInTheDocument()
  expect(within(rows[0]!).getByText('Claude')).toBeInTheDocument()
  expect(within(rows[0]!).getByText('5m ago')).toBeInTheDocument()
  expect(within(rows[0]!).getByText('1 pending')).toBeInTheDocument()
  expect(within(rows[1]!).getByText('OpenCode')).toBeInTheDocument()
  expect(within(rows[1]!).getByText('busy')).toBeInTheDocument()
  expect(within(rows[1]!).getByText('2h ago')).toBeInTheDocument()
})

it('a project with no sessions is quiet, and its sessions cell is not the large one', () => {
  stubQueuedFetch()
  show([])
  expect(within(cellNamed('Sessions')).getByText('The project is quiet.')).toBeInTheDocument()
  expect(cellNamed('Sessions').className).not.toContain('cell--large')
})

it('changes reads the work tree of the session at the project folder and sums it up', async () => {
  stubQueuedFetch()
  const side = stubSide({
    git: [
      json(200, {
        status: ' M a.ts\nM  b.ts\n?? c.ts\n',
        files: [
          { path: 'a.ts', status: ' M' },
          { path: 'b.ts', status: 'M ' },
          { path: 'c.ts', status: '??' },
        ],
        diff_stat: '',
        diff: 'diff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts\n@@ -1 +1,2 @@\n-x\n+y\n+z\n',
        truncated: false,
        not_git_repo: false,
      }),
    ],
  })
  show([member(1, { directory: 'C:\\work\\p1\\web' }), member(2)])

  const cell = cellNamed('Changes')
  expect(await within(cell).findByText('3 files changed')).toBeInTheDocument()
  expect(within(cell).getByText('+2 −1')).toBeInTheDocument()
  expect(within(cell).getByText('1 staged · 2 unstaged')).toBeInTheDocument()
  expect(within(cell).getByText('Show the diff')).toBeInTheDocument()
  expect(side.filter((c) => c.url.startsWith('/api/v1/git/status')).map((c) => c.url)).toEqual([
    '/api/v1/git/status?session_id=s2',
  ])
})

it('changes says when the folder is not a repository, and waits for a session otherwise', async () => {
  stubQueuedFetch()
  const { unmount } = show([member(1)])
  expect(await within(cellNamed('Changes')).findByText('Not a Git repository')).toBeInTheDocument()
  unmount()
  show([])
  expect(within(cellNamed('Changes')).getByText('Changes show once an agent works here.')).toBeInTheDocument()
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

it('recent activity holds the top of this project’s chronicle only', () => {
  stubQueuedFetch()
  const events = [...Array.from({ length: 8 }, (_, i) => event(i + 1, 's1')), event(9, 'other')]
  show([member(1)], { events })
  const cell = cellNamed('Recent activity')
  const seqs = Array.from(cell.querySelectorAll('li.entry')).map((li) => li.getAttribute('data-seq'))
  expect(seqs).toEqual(['4', '5', '6', '7', '8'])
})

it('a project with no events has no activity cell: an empty cell is filler', () => {
  stubQueuedFetch()
  show([member(1)])
  expect(screen.queryByRole('region', { name: 'Recent activity' })).toBeNull()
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