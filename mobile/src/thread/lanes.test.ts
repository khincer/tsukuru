// Ported from web/src/state/lanes.test.ts.
import { ago, askedAt, NOW, promptAt, repliedAt, statusAt, stepAt } from '../../test/events'
import { duration, hourMarks, laneOf, laneSentence, merge, place, total, unionLanes, WINDOW } from './lanes'

const t = (min: number) => Date.parse(ago(min))
const opts = (over: Partial<{ busyNow: boolean; pending: Set<string> }> = {}) => ({
  now: NOW,
  busyNow: false,
  pending: new Set<string>(),
  ...over,
})

it('busy spans run from busy to idle, read the way the reducer reads a status', () => {
  const lane = laneOf(
    [statusAt(1, 90, 'busy'), statusAt(2, 70, 'idle'), statusAt(3, 50, 'busy'), statusAt(4, 45, 'idle')],
    's1',
    opts(),
  )
  expect(lane.busy).toEqual([
    { start: t(90), end: t(70) },
    { start: t(50), end: t(45) },
  ])
  expect(lane.idleSince).toBe(t(45))
  expect(lane.busySince).toBeUndefined()
})

it('a repeated busy keeps the first start, a stray idle opens nothing, and other sessions are ignored', () => {
  const lane = laneOf(
    [statusAt(1, 80, 'idle'), statusAt(2, 60, 'busy'), statusAt(3, 55, 'busy'), statusAt(4, 50, 'busy', 's2'), statusAt(5, 40, 'idle')],
    's1',
    opts(),
  )
  expect(lane.busy).toEqual([{ start: t(60), end: t(40) }])
})

it('a session still busy runs to now and says since when', () => {
  const lane = laneOf([statusAt(1, 20, 'busy')], 's1', opts({ busyNow: true }))
  expect(lane.busy).toEqual([{ start: t(20), end: NOW }])
  expect(lane.busySince).toBe(t(20))
})

it('spans are clipped to the last two hours and a span wholly before it is dropped', () => {
  const lane = laneOf(
    [statusAt(1, 200, 'busy'), statusAt(2, 180, 'idle'), statusAt(3, 150, 'busy'), statusAt(4, 100, 'idle'), promptAt(5, 130, 'old'), promptAt(6, 10, 'new')],
    's1',
    opts(),
  )
  expect(lane.busy).toEqual([{ start: NOW - WINDOW, end: t(100) }])
  expect(lane.prompts).toEqual([t(10)])
})

it('a wait runs from the ask to the reply or the terminal command, whichever is first', () => {
  const lane = laneOf(
    [
      askedAt(1, 60, 'p-a'),
      stepAt(2, 55, 'c1', 'p-a', 'REQUESTED'),
      repliedAt(3, 50, 'p-a'),
      stepAt(4, 48, 'c1', 'p-a', 'SUCCEEDED'),
      askedAt(5, 40, 'p-b'),
      stepAt(6, 30, 'c2', 'p-b', 'FAILED', { error_code: 'x', error_message: 'y' }),
      repliedAt(7, 25, 'p-b'),
    ],
    's1',
    opts(),
  )
  expect(lane.waiting).toEqual([
    { start: t(60), end: t(50) },
    { start: t(40), end: t(30) },
  ])
})

it('a wait still pending runs to now; one neither answered nor pending is not drawn', () => {
  const lane = laneOf([askedAt(1, 30, 'p-a'), askedAt(2, 20, 'p-b')], 's1', opts({ pending: new Set(['p-a']) }))
  expect(lane.waiting).toEqual([{ start: t(30), end: NOW }])
})

it('prompts are ticks at the time the operator sent them, and duplicates of a seq count once', () => {
  const p = promptAt(3, 15, 'go')
  const lane = laneOf([promptAt(1, 35, 'hi'), p, p], 's1', opts())
  expect(lane.prompts).toEqual([t(35), t(15)])
})

it('a session with nothing in the window has an empty lane', () => {
  expect(laneOf([], 's1', opts())).toEqual({ busy: [], waiting: [], prompts: [] })
})

it('merge joins overlapping and touching spans; total sums what is left', () => {
  const spans = merge([
    { start: 30, end: 40 },
    { start: 0, end: 10 },
    { start: 10, end: 15 },
    { start: 35, end: 50 },
  ])
  expect(spans).toEqual([
    { start: 0, end: 15 },
    { start: 30, end: 50 },
  ])
  expect(total(spans)).toBe(35)
})

it('a project lane is the union of its sessions: busy if any is, waits on top, every prompt', () => {
  const a = laneOf([statusAt(1, 60, 'busy'), statusAt(2, 40, 'idle'), promptAt(3, 61, 'a')], 's1', opts())
  const b = laneOf(
    [statusAt(4, 50, 'busy', 's2'), askedAt(5, 20, 'p', {}, 's2'), promptAt(6, 51, 'b', 's2')],
    's2',
    opts({ busyNow: true, pending: new Set(['p']) }),
  )
  const u = unionLanes([a, b])
  expect(u.busy).toEqual([{ start: t(60), end: NOW }])
  expect(u.waiting).toEqual([{ start: t(20), end: NOW }])
  expect(u.prompts).toEqual([t(61), t(51)])
  expect(u.busySince).toBe(t(50))
  expect(u.idleSince).toBe(t(40))
  expect(unionLanes([])).toEqual({ busy: [], waiting: [], prompts: [] })
})

it('place turns a span into percentages of the window, measured from both edges', () => {
  // a bar is anchored at its right edge, so a minimum width grows back in time, never past now
  expect(place({ start: NOW - WINDOW / 2, end: NOW - WINDOW / 4 }, NOW)).toEqual({ left: 50, right: 25, width: 25 })
  expect(place({ start: NOW - WINDOW, end: NOW }, NOW)).toEqual({ left: 0, right: 0, width: 100 })
  expect(place({ start: NOW - 20_000, end: NOW }, NOW).right).toBe(0)
})

it('hour marks are the whole local hours inside the window', () => {
  const marks = hourMarks(NOW)
  expect(marks.length).toBeGreaterThanOrEqual(2)
  for (const m of marks) {
    expect(new Date(m).getMinutes()).toBe(0)
    expect(m).toBeGreaterThan(NOW - WINDOW)
    expect(m).toBeLessThanOrEqual(NOW)
  }
})

it('durations read in minutes, then hours and minutes', () => {
  expect(duration(0)).toBe('under a minute')
  expect(duration(59_000)).toBe('under a minute')
  expect(duration(12 * 60_000 + 20_000)).toBe('12 min')
  expect(duration(60 * 60_000)).toBe('1 h')
  expect(duration(95 * 60_000)).toBe('1 h 35 min')
})

it('a lane says in one sentence what its track shows', () => {
  const lane = laneOf(
    [statusAt(1, 60, 'busy'), askedAt(2, 50, 'p'), repliedAt(3, 40, 'p'), statusAt(4, 30, 'idle'), promptAt(5, 61, 'x')],
    's1',
    opts(),
  )
  expect(laneSentence('Claude, fix login', lane)).toBe(
    'Claude, fix login: worked 30 min, waited on you 10 min, 1 prompt in the last 2 hours.',
  )
  expect(laneSentence('Codex', laneOf([], 's1', opts()))).toBe('Codex: nothing in the last 2 hours.')
  // a part that did not happen is left out, never read as "0 min"; a short one is "under a minute"
  const short = laneOf([askedAt(1, 0.3, 'q')], 's1', opts({ pending: new Set(['q']) }))
  expect(laneSentence('Codex', short)).toBe('Codex: waited on you under a minute in the last 2 hours.')
})
