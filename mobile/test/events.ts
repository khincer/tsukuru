// Ported from web/src/test/events.ts.
import type { components } from '../src/api/schema'

type Event = components['schemas']['Event']
type CommandState = components['schemas']['CommandState']

// Event rows for the lanes and the chronicle, placed in time by minutes before a fixed now. The
// clock is the test's, so every window and every label is the same on every run.
export const NOW = Date.parse('2026-11-19T19:40:00Z')
export const ago = (min: number): string => new Date(NOW - min * 60_000).toISOString()

const row = (seq: number, min: number, type: string, session: string, payload: Record<string, unknown>): Event =>
  ({ seq, ts: ago(min), type, session_id: session, payload: { session_id: session, ...payload } }) as unknown as Event

export const statusAt = (seq: number, min: number, type: 'busy' | 'idle', session = 's1') =>
  row(seq, min, 'provider.session.status', session, { raw: { status: { type } } })

export const promptAt = (seq: number, min: number, text: string, session = 's1') =>
  row(seq, min, 'node.prompt', session, { text })

export const askedAt = (seq: number, min: number, permissionId: string, raw: Record<string, unknown> = {}, session = 's1') =>
  row(seq, min, 'provider.permission.asked', session, { permission_id: permissionId, raw })

export const repliedAt = (seq: number, min: number, permissionId: string, raw: Record<string, unknown> = {}, session = 's1') =>
  row(seq, min, 'provider.permission.replied', session, { permission_id: permissionId, raw })

export const stepAt = (
  seq: number,
  min: number,
  commandId: string,
  permissionId: string,
  state: CommandState,
  extra: Record<string, unknown> = {},
  session = 's1',
): Event =>
  ({
    seq,
    ts: ago(min),
    type: 'command.transitioned',
    session_id: session,
    payload: { command_id: commandId, kind: 'reply_permission', state, permission_id: permissionId, reply: 'once', ...extra },
  }) as unknown as Event

export const errorAt = (seq: number, min: number, raw: Record<string, unknown>, session = 's1') =>
  row(seq, min, 'provider.session.error', session, { raw })

export const nodeErrorAt = (seq: number, min: number, op: 'prompt' | 'abort', message: string, session = 's1') =>
  row(seq, min, 'node.error', session, { op, message })

export const abortAt = (seq: number, min: number, session = 's1') => row(seq, min, 'node.abort', session, {})
