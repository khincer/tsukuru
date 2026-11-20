// Ported from web/src/components/chronicleModel.test.ts.
import type { components } from '../api/schema'
import { abortAt, ago, askedAt, errorAt, NOW, nodeErrorAt, promptAt, repliedAt, statusAt, stepAt } from '../../test/events'
import { hourGroups, storyRows, textOf, type StoryRow } from './chronicle'

type Event = components['schemas']['Event']
type Session = components['schemas']['Session']

const one = (over: Partial<Session>): Session => ({
  id: 's1',
  project_id: 'p1',
  directory: 'src/web',
  title: 'i18n work',
  updated: 0,
  provider: 'fake',
  project: 'p1',
  status: 'idle',
  ...over,
})

const SESSIONS = [one({ id: 's1', provider: 'claude' }), one({ id: 's2', provider: 'opencode', title: 'docs' })]
const rows = (events: Event[], pending: string[] = []) => storyRows(events, { sessions: SESSIONS, pending: new Set(pending) })
const said = (r: StoryRow[]) => r.map((x) => textOf(x.parts))
const bash = (command: string) => ({ action: 'Bash', resources: [command] })

it('a prompt reads as the operator asking, in their own words, on one line', () => {
  const [r] = rows([promptAt(1, 5, 'fix the\n  login form')])
  expect(textOf(r!.parts)).toBe('You asked “fix the login form”')
  expect(r!.parts[0]).toEqual({ text: 'You', kind: 'who' })
  expect(r!.sessionId).toBe('s1')
  expect(r!.outcome).toBeUndefined()
})

it('a long prompt is cut near 140 characters with an ellipsis', () => {
  const [r] = rows([promptAt(1, 5, 'a'.repeat(300))])
  const quoted = textOf(r!.parts).slice('You asked “'.length, -1)
  expect(quoted.length).toBeLessThanOrEqual(140)
  expect(quoted.endsWith('…')).toBe(true)
})

it('an ask names the provider and the command, and waits in the accent while pending', () => {
  const [r] = rows([askedAt(1, 5, 'p1', bash('npm install'))], ['p1'])
  expect(textOf(r!.parts)).toBe('Claude asked to run npm install')
  expect(r!.parts).toContainEqual({ text: 'npm install', kind: 'code' })
  expect(r!.outcome).toEqual({ text: '◐ Waiting', tone: 'accent' })
})

it('an answered high-risk ask says which word made it high, in rust', () => {
  const [r] = rows([askedAt(1, 5, 'p1', bash('rm -rf build'))])
  expect(r!.outcome).toEqual({ text: 'High risk: rm -rf', tone: 'rust' })
})

it('a tool that is not a shell is named with what it touches; an empty ask says only that it asked', () => {
  expect(said(rows([askedAt(1, 5, 'p1', { action: 'Edit', resources: ['src/a.ts', 'src/b.ts'] })]))).toEqual([
    'Claude asked to use Edit on src/a.ts and 1 more',
  ])
  expect(said(rows([askedAt(1, 5, 'p1', { tool: 'bash', command: 'npm run db:migrate' })]))).toEqual([
    'Claude asked to run npm run db:migrate',
  ])
  expect(said(rows([askedAt(1, 5, 'p1')]))).toEqual(['Claude asked for permission'])
})

it('a command folds into one reply row, never one row per transition, and the reply event adds none', () => {
  const r = rows([
    askedAt(1, 9, 'p1', bash('npm install')),
    stepAt(2, 8, 'c1', 'p1', 'REQUESTED'),
    stepAt(3, 8, 'c1', 'p1', 'ACCEPTED'),
    repliedAt(4, 8, 'p1'),
    stepAt(5, 7, 'c1', 'p1', 'SUCCEEDED'),
  ])
  expect(said(r)).toEqual(['Claude asked to run npm install', 'You approved npm install'])
  expect(r[1]).toMatchObject({ commandId: 'c1', seq: 2, ts: ago(8), outcome: { text: '✓ Delivered' } })
})

it('the reply row reads the operator’s answer and the command’s end', () => {
  const asked = askedAt(1, 9, 'p1', bash('npm test'))
  expect(said(rows([asked, stepAt(2, 8, 'c1', 'p1', 'SUCCEEDED', { reply: 'reject' })]))).toEqual([
    'Claude asked to run npm test',
    'You rejected npm test',
  ])
  const failed = rows([asked, stepAt(2, 8, 'c1', 'p1', 'FAILED', { error_code: 'gone', error_message: 'provider gone' })])
  expect(failed[1]!.outcome).toEqual({ text: '× Not delivered: provider gone', tone: 'rust' })
  const resolved = rows([asked, stepAt(2, 8, 'c1', 'p1', 'REJECTED', { reason: 'already_resolved' })])
  expect(resolved[1]!.outcome).toEqual({ text: '◐ Stopped: Already resolved — the answer was already in.' })
  expect(rows([asked, stepAt(2, 8, 'c1', 'p1', 'CANCELLED')])[1]!.outcome).toEqual({ text: '◐ Stopped' })
  expect(rows([asked, stepAt(2, 8, 'c1', 'p1', 'EXECUTING')])[1]!.outcome).toEqual({ text: '◐ Delivering' })
  // the ask was never loaded: the reply still reads, about "the request"
  expect(said(rows([stepAt(2, 8, 'c1', 'p9', 'SUCCEEDED')]))).toEqual(['You approved the request'])
})

it('a reply with no command of ours reads the provider’s answer when it gives one', () => {
  const asked = askedAt(1, 9, 'p1', bash('ls'))
  expect(said(rows([asked, repliedAt(2, 8, 'p1', { reply: 'reject' })]))[1]).toBe('You rejected ls')
  expect(said(rows([asked, repliedAt(2, 8, 'p1', { response: 'once' })]))[1]).toBe('You approved ls')
  expect(said(rows([asked, repliedAt(2, 8, 'p1')]))[1]).toBe('Claude got an answer to ls')
})

it('busy to idle says how long the run took; the start of a run is not a row', () => {
  const r = rows([statusAt(1, 20, 'busy'), statusAt(2, 8, 'idle'), statusAt(3, 6, 'idle'), statusAt(4, 5, 'busy'), statusAt(5, 4.8, 'idle')])
  expect(said(r)).toEqual(['Claude went idle after 12 min', 'Claude went idle after under a minute'])
  expect(r[0]!.outcome).toEqual({ text: '○ Idle' })
})

it('errors and a stop read in plain words, with the message when there is a string to show', () => {
  const r = rows([
    errorAt(1, 5, { error: { name: 'APIError', data: { message: 'rate limited' } } }),
    errorAt(2, 5, { error: { name: 'x', data: { code: 7 } } }),
    nodeErrorAt(3, 4, 'prompt', 'provider refused'),
    nodeErrorAt(4, 4, 'abort', 'gone'),
    abortAt(5, 3),
  ])
  expect(said(r)).toEqual([
    'Claude reported an error',
    'Claude reported an error',
    'Node could not send your prompt',
    'Node could not stop the session',
    'You stopped the session',
  ])
  expect(r.map((x) => x.outcome)).toEqual([
    { text: '× rate limited', tone: 'rust' },
    { text: '× Error', tone: 'rust' },
    { text: '× provider refused', tone: 'rust' },
    { text: '× gone', tone: 'rust' },
    undefined,
  ])
})

it('only the given sessions are told, each row once, in seq order', () => {
  const p = promptAt(2, 5, 'b', 's2')
  const r = rows([p, promptAt(1, 6, 'a'), p, promptAt(3, 4, 'c', 'elsewhere')])
  expect(said(r)).toEqual(['You asked “a”', 'You asked “b”'])
  expect(r.map((x) => x.sessionId)).toEqual(['s1', 's2'])
})

it('rows group by hour, newest first, the current hour running to now', () => {
  const at = (seq: number, min: number) => rows([promptAt(seq, min, 'x')])[0]!
  const r = [at(1, 100), at(2, 70), at(3, 50), at(4, 10)]
  const groups = hourGroups(r, NOW)
  const clock = (ms: number) => new Date(ms).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
  const hour = (ms: number) => {
    const d = new Date(ms)
    d.setMinutes(0, 0, 0)
    return d.getTime()
  }
  expect(groups[0]!.label).toBe(`${clock(hour(NOW))} – now`)
  expect(groups[0]!.rows.map((x) => x.seq)).toEqual(
    r.filter((x) => hour(Date.parse(x.ts)) === hour(NOW)).map((x) => x.seq).reverse(),
  )
  const second = groups[1]!
  const start = hour(Date.parse(second.rows[0]!.ts))
  expect(second.label).toBe(`${clock(start)} – ${clock(start + 3600_000)}`)
  expect(groups.flatMap((g) => g.rows.map((x) => x.seq))).toEqual([4, 3, 2, 1])
})
