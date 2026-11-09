import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import type { Route } from '../route'
import { Nav } from './Nav'

const links = () => within(screen.getByRole('navigation', { name: 'Primary' })).getAllByRole('link')

const current = (route: Route) => {
  render(<Nav route={route} pending={0} />)
  return links()
    .filter((a) => a.getAttribute('aria-current') !== null)
    .map((a) => [a.textContent, a.getAttribute('aria-current')])
}

it('lists Projects, Approvals then Settings as anchors: Activity is gone', () => {
  render(<Nav route={{ name: 'projects' }} pending={0} />)
  const all = links()
  expect(all.map((a) => [a.tagName, a.textContent, a.getAttribute('href')])).toEqual([
    ['A', 'Projects', '#/'],
    ['A', 'Approvals', '#/approvals'],
    ['A', 'Settings', '#/settings'],
  ])
  for (const absent of ['Agents', 'Usage', 'Activity']) {
    expect(screen.queryByText(absent)).toBeNull()
  }
})

it('every item carries a hidden line icon, so the accessible name is the word alone', () => {
  render(<Nav route={{ name: 'projects' }} pending={2} />)
  for (const a of links()) {
    const svg = a.querySelector('svg')
    expect(svg).not.toBeNull()
    expect(svg).toHaveAttribute('aria-hidden', 'true')
  }
  expect(screen.getByRole('link', { name: 'Approvals (2)' })).toBeInTheDocument()
})

it('receives focus in DOM order with Tab', async () => {
  const u = userEvent.setup()
  render(<Nav route={{ name: 'projects' }} pending={0} />)
  await u.tab()
  expect(screen.getByRole('link', { name: 'Projects' })).toHaveFocus()
  await u.tab()
  expect(screen.getByRole('link', { name: 'Approvals' })).toHaveFocus()
  await u.tab()
  expect(screen.getByRole('link', { name: 'Settings' })).toHaveFocus()
})

it('marks only the current item with aria-current=page', () => {
  expect(current({ name: 'approvals' })).toEqual([['Approvals', 'page']])
  cleanup()
  expect(current({ name: 'settings' })).toEqual([['Settings', 'page']])
})

it('marks Projects for the projects, project, add and session routes', () => {
  for (const route of [
    { name: 'projects' },
    { name: 'project', id: 'p1' },
    { name: 'add' },
    { name: 'session', id: 's1' },
  ] satisfies Route[]) {
    expect(current(route)).toEqual([['Projects', 'page']])
    cleanup()
  }
})

it('marks nothing on a not-found route', () => {
  expect(current({ name: 'notfound' })).toEqual([])
})

it('shows the pending count as literal text in the accessible name', () => {
  const { rerender } = render(<Nav route={{ name: 'projects' }} pending={2} />)
  expect(screen.getByRole('link', { name: 'Approvals (2)' })).toHaveAttribute('href', '#/approvals')
  rerender(<Nav route={{ name: 'projects' }} pending={1} />)
  expect(screen.getByRole('link', { name: 'Approvals (1)' })).toBeInTheDocument()
  rerender(<Nav route={{ name: 'projects' }} pending={0} />)
  expect(screen.getByRole('link', { name: 'Approvals' })).toBeInTheDocument()
  expect(screen.queryByText(/\(0\)/)).toBeNull()
})
