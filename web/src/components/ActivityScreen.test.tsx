import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import type { components } from '../api/schema'
import { one } from '../test/harness'
import { ActivityScreen } from './ActivityScreen'

type Event = components['schemas']['Event']

const S1 = one()
const S2 = one({ id: 's2', title: 'billing work' })

const event = (seq: number, sessionId?: string, raw?: unknown): Event =>
  ({
    seq,
    ts: '2026-01-01T19:42:00Z',
    type: 'provider.session.error',
    ...(sessionId ? { session_id: sessionId } : {}),
    payload: raw === undefined ? {} : { raw },
  }) as unknown as Event

const show = (events: Event[], sessions = [S1, S2]) =>
  render(<ActivityScreen sessions={sessions} events={events} />)

const rows = () => Array.from(document.querySelectorAll('li.entry')) as HTMLElement[]

it('lists every event once, oldest first, each linked to its own session, below an h2', () => {
  show([event(3, 's2'), event(1, 's1'), event(2, 's1'), event(2, 's1')])

  expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('Activity')
  expect(rows().map((r) => r.getAttribute('data-seq'))).toEqual(['1', '2', '3'])
  expect(rows().map((r) => within(r).getByRole('link').getAttribute('href'))).toEqual([
    '#/sessions/s1',
    '#/sessions/s1',
    '#/sessions/s2',
  ])
  expect(within(rows()[2] as HTMLElement).getByRole('link')).toHaveTextContent('billing work')
})

it('labels an event with no session, or a session not held, as plain text with no anchor', () => {
  show([event(1), event(2, 's9'), event(3, 's1')])

  const [node, unheld, held] = rows() as [HTMLElement, HTMLElement, HTMLElement]
  expect(within(node).queryByRole('link')).toBeNull()
  expect(within(node).getByText('Node')).toBeInTheDocument()
  expect(within(unheld).queryByRole('link')).toBeNull()
  expect(within(unheld).getByText('Node')).toBeInTheDocument()
  expect(within(held).getByRole('link')).toHaveAttribute('href', '#/sessions/s1')
})

it('shows an empty state with no events', () => {
  show([])
  expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('Activity')
  expect(screen.getByText('Nothing has happened yet.')).toBeInTheDocument()
  expect(rows()).toHaveLength(0)
})

it('renders agent text literally and uses no table, grid or gridcell markup', () => {
  show([event(1, 's1', { message: '<img src=x onerror=alert(1)>' })])

  expect(screen.getByText(/<img src=x onerror=alert\(1\)>/)).toBeInTheDocument()
  expect(document.querySelector('img')).toBeNull()
  for (const role of ['table', 'grid', 'gridcell']) expect(screen.queryByRole(role)).toBeNull()
})

it('shows only the latest 200 events, oldest first, and reveals the earlier ones on request', async () => {
  const many = Array.from({ length: 250 }, (_, i) => event(i + 1, 's1'))
  show(many)

  expect(rows()).toHaveLength(200)
  expect(rows()[0]?.getAttribute('data-seq')).toBe('51')
  expect(rows().at(-1)?.getAttribute('data-seq')).toBe('250')
  expect(screen.getByText('Showing the latest 200 of 250.')).toBeInTheDocument()

  await userEvent.click(screen.getByRole('button', { name: 'Show 50 earlier' }))
  expect(rows()).toHaveLength(250)
  expect(rows()[0]?.getAttribute('data-seq')).toBe('1')
  expect(screen.queryByText(/Showing the latest/)).toBeNull()
})

it('a log of 200 events or fewer shows everything and offers nothing', () => {
  show(Array.from({ length: 200 }, (_, i) => event(i + 1, 's1')))
  expect(rows()).toHaveLength(200)
  expect(screen.queryByRole('button', { name: /earlier/ })).toBeNull()
})
