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

it('lists Projects, Approvals, Activity then Settings as anchors and no placeholder item', () => {
  render(<Nav route={{ name: 'projects' }} pending={0} />)
  const all = links()
  expect(all.map((a) => [a.tagName, a.textContent, a.getAttribute('href')])).toEqual([
    ['A', 'Projects', '#/'],
    ['A', 'Approvals', '#/approvals'],
    ['A', 'Activity', '#/activity'],
    ['A', 'Settings', '#/settings'],
  ])
  for (const absent of ['Agents', 'Usage']) {
    expect(screen.queryByText(absent)).toBeNull()
  }
})

it('receives focus in DOM order with Tab', async () => {
  const u = userEvent.setup()
  render(<Nav route={{ name: 'projects' }} pending={0} />)
  await u.tab()
  expect(screen.getByRole('link', { name: 'Projects' })).toHaveFocus()
  await u.tab()
  expect(screen.getByRole('link', { name: 'Approvals' })).toHaveFocus()
  await u.tab()
  expect(screen.getByRole('link', { name: 'Activity' })).toHaveFocus()
  await u.tab()
  expect(screen.getByRole('link', { name: 'Settings' })).toHaveFocus()
})

it('marks only the current item with aria-current=page', () => {
  expect(current({ name: 'approvals' })).toEqual([['Approvals', 'page']])
  cleanup()
  expect(current({ name: 'activity' })).toEqual([['Activity', 'page']])
  cleanup()
  expect(current({ name: 'settings' })).toEqual([['Settings', 'page']])
})

it('marks Projects for the projects, project and session routes', () => {
  for (const route of [
    { name: 'projects' },
    { name: 'project', id: 'p1' },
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
