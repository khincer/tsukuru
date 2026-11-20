// Ported from web/src/state/trace.test.ts.
import type { components } from '../api/schema'
import { commandTraces } from './trace'

type Event = components['schemas']['Event']
type CommandState = components['schemas']['CommandState']

const at = (seq: number) => `2026-01-01T10:00:${String(seq).padStart(2, '0')}Z`

const tr = (
  seq: number,
  commandId: string,
  state: CommandState,
  extra: Record<string, unknown> = {},
  session = 's1',
): Event =>
  ({
    seq,
    ts: at(seq),
    type: 'command.transitioned',
    session_id: session,
    project_id: 'p1',
    payload: { command_id: commandId, kind: 'reply_permission', state, permission_id: 'per_1', ...extra },
  }) as Event

const one = (events: Event[]) => {
  const [t] = commandTraces(events)
  if (!t) throw new Error('no trace')
  return t
}

const other = (seq: number): Event =>
  ({ seq, ts: at(seq), type: 'node.prompt', session_id: 's1', payload: { text: 'hi' } }) as Event

it('groups by command id, orders traces by first seq and states by seq, ignoring other events', () => {
  const got = commandTraces([
    tr(5, 'cmd-b', 'REQUESTED'),
    tr(2, 'cmd-a', 'REQUESTED'),
    other(4),
    tr(3, 'cmd-a', 'ACCEPTED'),
    tr(6, 'cmd-b', 'ACCEPTED'),
  ])
  expect(got.map((t) => t.commandId)).toEqual(['cmd-a', 'cmd-b'])
  expect(got[0]?.states).toEqual(['REQUESTED', 'ACCEPTED'])
  expect(got[1]?.states).toEqual(['REQUESTED', 'ACCEPTED'])
  expect(got[0]?.state).toBe('ACCEPTED')
  expect(got[0]?.createdAt).toBe(at(2))
  expect(got[0]?.updatedAt).toBe(at(3))
})

it('keeps each seq once when rows arrive out of order or duplicated', () => {
  const got = commandTraces([
    tr(4, 'cmd-a', 'ACKNOWLEDGED'),
    tr(2, 'cmd-a', 'REQUESTED'),
    tr(4, 'cmd-a', 'ACKNOWLEDGED'),
    tr(3, 'cmd-a', 'ACCEPTED'),
  ])
  expect(got).toHaveLength(1)
  expect(got[0]?.states).toEqual(['REQUESTED', 'ACCEPTED', 'ACKNOWLEDGED'])
})

it.each(['SUCCEEDED', 'FAILED', 'CANCELLED', 'REJECTED'] as const)('%s is terminal and completes at the last row', (end) => {
  const t = one([tr(1, 'c', 'REQUESTED'), tr(2, 'c', end)])
  expect(t.state).toBe(end)
  expect(t.completedAt).toBe(at(2))
})

it.each(['REQUESTED', 'ACCEPTED', 'DISPATCHED', 'ACKNOWLEDGED', 'EXECUTING'] as const)(
  '%s is in flight and has no completion time',
  (end) => {
    const t = one([tr(1, 'c', 'REQUESTED'), tr(2, 'c', end)])
    expect(t.state).toBe(end)
    expect(t.completedAt).toBeUndefined()
  },
)

it('carries error only when FAILED', () => {
  const failed = one([
    tr(1, 'c', 'REQUESTED'),
    tr(2, 'c', 'FAILED', { error_code: 'provider_error', error_message: 'boom' }),
  ])
  expect(failed.error).toEqual({ code: 'provider_error', message: 'boom' })
  const ok = one([tr(1, 'c', 'FAILED', { error_code: 'x', error_message: 'y' }), tr(2, 'c', 'SUCCEEDED')])
  expect(ok.error).toBeUndefined()
})

it('takes reply, reason and permission from the last row, and keeps a CANCELLED reason', () => {
  const t = one([
    tr(1, 'c', 'REQUESTED', { reply: 'once', permission_id: 'per_old' }),
    tr(2, 'c', 'CANCELLED', { reply: 'reject', reason: 'aborted', permission_id: 'per_9' }),
  ])
  expect(t.reply).toBe('reject')
  expect(t.reason).toBe('aborted')
  expect(t.permissionId).toBe('per_9')
  expect(t.sessionId).toBe('s1')
  expect(t.projectId).toBe('p1')
})

it('defaults projectId to empty when the envelope has none', () => {
  const e = tr(1, 'c', 'REQUESTED')
  delete (e as { project_id?: string }).project_id
  expect(one([e]).projectId).toBe('')
})

it('keeps only the given sessions, and everything when none is given', () => {
  const events = [tr(1, 'a', 'REQUESTED', {}, 's1'), tr(2, 'b', 'REQUESTED', {}, 's2')]
  expect(commandTraces(events, new Set(['s2'])).map((t) => t.commandId)).toEqual(['b'])
  expect(commandTraces(events).map((t) => t.commandId)).toEqual(['a', 'b'])
})
