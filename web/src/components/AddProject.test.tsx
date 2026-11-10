import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { json, stubSide } from '../test/fetch'
import { stubQueuedFetch, TOKEN } from '../test/harness'
import { setToken } from '../token/token'
import { AddProject, crumbs, defaultName } from './AddProject'

beforeEach(() => setToken(TOKEN))
afterEach(() => vi.unstubAllGlobals())

const created = (path: string, name: string) =>
  json(201, { id: 'prj-new', name, path, created_at: '2026-11-09T00:00:00Z' })

const roots = () =>
  json(200, {
    path: null,
    parent: null,
    entries: [
      { name: 'Usuario', path: 'C:\\Users\\Usuario', git: false, project_id: null },
      { name: 'C:\\', path: 'C:\\', git: false, project_id: null },
    ],
    truncated: false,
  })

const work = () =>
  json(200, {
    path: 'C:\\Users\\Usuario',
    parent: 'C:\\Users',
    entries: [
      { name: 'champions-draw', path: 'C:\\Users\\Usuario\\champions-draw', git: true, project_id: null },
      { name: 'tsukuru', path: 'C:\\Users\\Usuario\\tsukuru', git: true, project_id: 'prj-1' },
      { name: 'notes', path: 'C:\\Users\\Usuario\\notes', git: false, project_id: null },
    ],
    truncated: false,
  })

const error = (status: number, code: string) => json(status, { error: { code, message: `raw ${code} C:\\secret` } })

const show = (first = false, onAdded = vi.fn()) => {
  render(<AddProject first={first} onAdded={onAdded} />)
  return onAdded
}

it('the empty app opens on "Add your first project"; afterwards the same screen is "Add project"', async () => {
  stubQueuedFetch()
  const { unmount } = render(<AddProject first onAdded={() => {}} />)
  expect(screen.getByRole('heading', { level: 2, name: 'Add your first project' })).toBeInTheDocument()
  unmount()
  render(<AddProject first={false} onAdded={() => {}} />)
  expect(screen.getByRole('heading', { level: 2, name: 'Add project' })).toBeInTheDocument()
})

it('suggestions list where agents already worked, and Add registers one in one click', async () => {
  const calls = stubQueuedFetch(created('C:\\w\\tsukuru', 'Tsukuru'))
  stubSide({
    suggestions: [
      json(200, { suggestions: [{ path: 'C:\\w\\tsukuru', name: 'Tsukuru', sessions: { claude: 3, opencode: 1 }, git: true }] }),
    ],
  })
  const u = userEvent.setup()
  const onAdded = show()

  const list = screen.getByRole('region', { name: 'Suggestions' })
  const row = (await within(list).findByText('Tsukuru')).closest('li') as HTMLElement
  expect(within(row).getByText('C:\\w\\tsukuru')).toBeInTheDocument()
  expect(row.querySelector('[data-provider="claude"]')).toHaveTextContent('Claude3')
  expect(within(row).getByText('Git')).toBeInTheDocument()

  await u.click(within(row).getByRole('button', { name: 'Add Tsukuru' }))

  await waitFor(() => expect(onAdded).toHaveBeenCalledWith(expect.objectContaining({ id: 'prj-new' })))
  expect(calls.map((c) => [c.method, c.url, c.body])).toEqual([
    ['POST', '/api/v1/projects', JSON.stringify({ path: 'C:\\w\\tsukuru', name: 'Tsukuru' })],
  ])
})

it('a suggestion already added elsewhere says so instead of failing', async () => {
  stubQueuedFetch(error(409, 'project_exists'))
  stubSide({ suggestions: [json(200, { suggestions: [{ path: '/x', name: 'X', sessions: {}, git: false }] })] })
  const u = userEvent.setup()
  const onAdded = show()

  await u.click(await screen.findByRole('button', { name: 'Add X' }))
  expect(await screen.findByText('That folder is already a project.')).toBeInTheDocument()
  expect(onAdded).not.toHaveBeenCalled()
  expect(screen.queryByText(/raw/)).toBeNull()
})

it('no suggestions says so quietly', async () => {
  stubQueuedFetch()
  show()
  expect(await screen.findByText('No suggestions: no agent has worked outside your projects.')).toBeInTheDocument()
})

it('the browser starts at this computer, opens a folder, and shows breadcrumbs, Git and added', async () => {
  stubQueuedFetch()
  const side = stubSide({ dirs: [roots(), work(), roots()] })
  const u = userEvent.setup()
  show()

  const browse = screen.getByRole('region', { name: 'Browse' })
  await u.click(await within(browse).findByRole('button', { name: 'Usuario' }))

  const trail = await within(browse).findByRole('navigation', { name: 'Folder path' })
  expect(within(trail).getAllByRole('button').map((b) => b.textContent)).toEqual(['This computer', 'C:\\', 'Users'])
  expect(within(trail).getByText('Usuario')).toHaveAttribute('aria-current', 'location')
  const draw = within(browse).getByRole('button', { name: 'champions-draw' }).closest('li') as HTMLElement
  expect(within(draw).getByText('Git')).toBeInTheDocument()
  const added = within(browse).getByRole('button', { name: 'tsukuru' }).closest('li') as HTMLElement
  expect(within(added).getByRole('link', { name: 'added' })).toHaveAttribute('href', '#/projects/prj-1')
  const notes = within(browse).getByRole('button', { name: 'notes' }).closest('li') as HTMLElement
  expect(within(notes).queryByText('Git')).toBeNull()

  await u.click(within(trail).getByRole('button', { name: 'This computer' }))
  await within(browse).findByRole('button', { name: 'C:\\' })
  expect(side.map((c) => c.url)).toEqual([
    '/api/v1/projects/suggestions',
    '/api/v1/fs/dirs',
    '/api/v1/fs/dirs?path=C%3A%5CUsers%5CUsuario',
    '/api/v1/fs/dirs',
  ])
})

it('a cut listing says so', async () => {
  stubQueuedFetch()
  stubSide({ dirs: [json(200, { path: null, parent: null, entries: [], truncated: true })] })
  show()
  expect(await screen.findByText('Showing the first 500 folders.')).toBeInTheDocument()
})

it('a folder that is gone and a busy disk each get fixed words and a way on', async () => {
  stubQueuedFetch()
  stubSide({ dirs: [roots(), error(404, 'unknown_folder'), roots(), error(503, 'folder_busy'), work()] })
  const u = userEvent.setup()
  show()
  const browse = screen.getByRole('region', { name: 'Browse' })

  await u.click(await within(browse).findByRole('button', { name: 'Usuario' }))
  expect(await within(browse).findByText('That folder is no longer there.')).toBeInTheDocument()
  await u.click(within(browse).getByRole('button', { name: 'Back to this computer' }))

  await u.click(await within(browse).findByRole('button', { name: 'Usuario' }))
  expect(await within(browse).findByText('The disk is busy. Try again in a moment.')).toBeInTheDocument()
  await u.click(within(browse).getByRole('button', { name: 'Try again' }))
  expect(await within(browse).findByRole('button', { name: 'champions-draw' })).toBeInTheDocument()
  expect(screen.queryByText(/raw (unknown_folder|folder_busy)|secret/)).toBeNull()
})

it('choosing a folder shows an editable name and the fixed path before Add project', async () => {
  const calls = stubQueuedFetch(error(409, 'project_exists'), created('C:\\Users\\Usuario', 'Home'))
  stubSide({ dirs: [roots(), work()] })
  const u = userEvent.setup()
  const onAdded = show()
  const browse = screen.getByRole('region', { name: 'Browse' })

  await u.click(await within(browse).findByRole('button', { name: 'Usuario' }))
  await u.click(await within(browse).findByRole('button', { name: 'Use this folder' }))

  const form = screen.getByRole('form', { name: 'New project' })
  const name = within(form).getByRole('textbox', { name: 'Name' })
  expect(name).toHaveValue('Usuario')
  expect(within(form).getByText('C:\\Users\\Usuario')).toBeInTheDocument()
  expect(within(form).queryByRole('textbox', { name: /folder|path/i })).toBeNull()

  await u.click(within(form).getByRole('button', { name: 'Add project' }))
  expect(await within(form).findByRole('alert')).toHaveTextContent('That folder is already a project.')

  await u.clear(name)
  await u.type(name, '  Home ')
  await u.click(within(form).getByRole('button', { name: 'Add project' }))
  await waitFor(() => expect(onAdded).toHaveBeenCalledTimes(1))
  expect(calls.map((c) => c.body)).toEqual([
    JSON.stringify({ path: 'C:\\Users\\Usuario', name: 'Usuario' }),
    JSON.stringify({ path: 'C:\\Users\\Usuario', name: 'Home' }),
  ])
})

it('folder names and paths render as text, never as markup', async () => {
  stubQueuedFetch()
  const xss = '<img src=x onerror=alert(1)>'
  stubSide({ dirs: [json(200, { path: null, parent: null, entries: [{ name: xss, path: `/${xss}`, git: false, project_id: null }], truncated: false })] })
  show()
  expect(await screen.findByRole('button', { name: xss })).toBeInTheDocument()
  expect(document.querySelector('img')).toBeNull()
})

it('breadcrumbs follow Windows and POSIX paths; the default name follows the folder', () => {
  expect(crumbs('C:\\Users\\me')).toEqual([
    { label: 'C:\\', path: 'C:\\' },
    { label: 'Users', path: 'C:\\Users' },
    { label: 'me', path: 'C:\\Users\\me' },
  ])
  expect(crumbs('C:\\')).toEqual([{ label: 'C:\\', path: 'C:\\' }])
  expect(crumbs('/home/me')).toEqual([
    { label: '/', path: '/' },
    { label: 'home', path: '/home' },
    { label: 'me', path: '/home/me' },
  ])
  expect(defaultName('C:\\w\\champions-draw')).toBe('Champions Draw')
  expect(defaultName('/srv/my_app')).toBe('My App')
  expect(defaultName('C:\\')).toBe('C:')
})
