import { beforeEach, describe, expect, it } from 'vitest'
import type { components } from '../api/schema'
import { initialState, isReset, needsApprovals, reducer } from './reducer'

type Event = components['schemas']['Event']
type Session = components['schemas']['Session']
type SessionsResponse = components['schemas']['SessionsResponse']
type ApprovalsResponse = components['schemas']['ApprovalsResponse']
type Approval = components['schemas']['Approval']
type CommandState = components['schemas']['CommandState']

const mk = {
  asked(seq: number, sid: string, pid: string): Event {
    return {
      seq,
      ts: 't',
      type: 'provider.permission.asked',
      session_id: sid,
      payload: { permission_id: pid, session_id: sid },
    }
  },
  replied(seq: number, sid: string, pid: string): Event {
    return {
      seq,
      ts: 't',
      type: 'provider.permission.replied',
      session_id: sid,
      payload: { session_id: sid, permission_id: pid },
    }
  },
  transitioned(
    seq: number,
    cid: string,
    state: CommandState,
    pid: string,
    reason?: string,
  ): Event {
    return {
      seq,
      ts: 't',
      type: 'command.transitioned',
      payload: {
        command_id: cid,
        kind: 'reply_permission',
        state,
        permission_id: pid,
        reason,
      },
    }
  },
  // The Node stores the provider's SSE properties verbatim as payload.raw
  // (commands/service.go), so the type is at raw.status.type (events/store.go).
  status(seq: number, sid: string, status: 'busy' | 'idle'): Event {
    return {
      seq,
      ts: 't',
      type: 'provider.session.status',
      session_id: sid,
      payload: { session_id: sid, raw: { sessionID: sid, status: { type: status } } },
    }
  },
  sessionError(seq: number, sid: string): Event {
    return {
      seq,
      ts: 't',
      type: 'provider.session.error',
      session_id: sid,
      payload: { session_id: sid },
    }
  },
  prompt(seq: number, sid: string, text: string): Event {
    return {
      seq,
      ts: 't',
      type: 'node.prompt',
      session_id: sid,
      payload: { session_id: sid, text },
    }
  },
  abort(seq: number, sid: string): Event {
    return {
      seq,
      ts: 't',
      type: 'node.abort',
      session_id: sid,
      payload: { session_id: sid },
    }
  },
  nodeError(seq: number, sid: string): Event {
    return {
      seq,
      ts: 't',
      type: 'node.error',
      session_id: sid,
      payload: { op: 'prompt', session_id: sid, message: 'x' },
    }
  },
}

describe('reducer S7 idempotency', () => {
  it('ignores events with seq <= lastSeq and returns the SAME state object', () => {
    const s0 = reducer(initialState, { type: 'events', events: [mk.asked(1, 's1', 'p1')] })
    const s1 = reducer(s0, { type: 'events', events: [mk.asked(1, 's1', 'p1')] })

    expect(s1).toBe(s0)
    expect(s1.events).toHaveLength(1)
    expect(s1.lastSeq).toBe(1)
  })

  it('applies only the newer event when 4,5,5,6 arrive at lastSeq 5', () => {
    const s0 = reducer(initialState, { type: 'events', events: [mk.asked(5, 's1', 'p1')] })
    const s1 = reducer(s0, {
      type: 'events',
      events: [
        mk.asked(4, 's1', 'p2'),
        mk.asked(5, 's1', 'p3'),
        mk.asked(5, 's1', 'p4'),
        mk.asked(6, 's1', 'p5'),
      ],
    })

    expect(s1.events.map((e) => e.seq)).toEqual([5, 6])
    expect(s1.lastSeq).toBe(6)
  })

  it('applies events in arrival order and does not reorder (3,1,2 keeps only 3)', () => {
    const s1 = reducer(initialState, {
      type: 'events',
      events: [mk.asked(3, 's1', 'p1'), mk.asked(1, 's1', 'p2'), mk.asked(2, 's1', 'p3')],
    })

    expect(s1.events.map((e) => e.seq)).toEqual([3])
    expect(s1.lastSeq).toBe(3)
  })

  it('yields deep-equal state when the same sequence is applied twice', () => {
    const batch = [mk.asked(1, 's1', 'p1'), mk.status(2, 's1', 'busy'), mk.abort(3, 's1')]
    const s1 = reducer(initialState, { type: 'events', events: batch })
    const s2 = reducer(s1, { type: 'events', events: batch })

    expect(s2).toBe(s1)
    expect(s2.events).toHaveLength(3)
  })
})

// Overlap: the snapshot is folded on top of a stream already at its position, then
// the batch that overlaps it arrives. Only 11 is new (spec: web-event-stream).
describe('reducer snapshot/stream overlap', () => {
  it('changes only 11 when a snapshot at as_of_seq 10 meets events 9,10,11', () => {
    const upto10 = Array.from({ length: 10 }, (_, i) => mk.asked(i + 1, 's1', `p${i + 1}`))
    const s0 = reducer(initialState, { type: 'events', events: upto10 })
    const res: SessionsResponse = {
      as_of_seq: 10,
      sessions: [{ id: 's1', project_id: 'p', directory: 'd', title: 't', updated: 0, provider: 'fake', status: 'busy', project: null }],
    }
    const s1 = reducer(s0, { type: 'sessions', res })
    const s2 = reducer(s1, {
      type: 'events',
      events: [mk.asked(9, 's1', 'p9'), mk.asked(10, 's1', 'p10'), mk.asked(11, 's1', 'p11')],
    })

    expect(s1.sessions).toEqual(res.sessions)
    expect(s2.lastSeq).toBe(11)
    expect(s2.events.map((e) => e.seq)).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11])
  })
})

describe('reducer status merge', () => {
  it('event wins when its seq is newer than stored status seq', () => {
    const s0 = reducer(initialState, { type: 'events', events: [mk.status(5, 's1', 'busy')] })
    const s1 = reducer(s0, { type: 'events', events: [mk.status(8, 's1', 'idle')] })

    expect(s1.status.s1!).toEqual({ value: 'idle', seq: 8 })
  })

  it('does not overwrite a newer status with an older event', () => {
    const s0 = reducer(initialState, { type: 'events', events: [mk.status(8, 's1', 'idle')] })
    const s1 = reducer(s0, { type: 'events', events: [mk.status(5, 's1', 'busy')] })

    expect(s1.status.s1!).toEqual({ value: 'idle', seq: 8 })
  })

  it('keeps snapshot status when a later event has a lower seq', () => {
    const res: SessionsResponse = {
      as_of_seq: 100,
      sessions: [{ id: 's1', project_id: 'p', directory: 'd', title: 't', updated: 0, provider: 'fake', status: 'idle', project: null }],
    }
    const s0 = reducer(initialState, { type: 'sessions', res })
    const s1 = reducer(s0, { type: 'events', events: [mk.status(50, 's1', 'busy')] })

    expect(s1.status.s1!).toEqual({ value: 'idle', seq: 100 })
  })

  it('snapshot sets status only when stored seq is below as_of_seq', () => {
    const s0 = reducer(initialState, { type: 'events', events: [mk.status(10, 's1', 'busy')] })
    const older: SessionsResponse = {
      as_of_seq: 8,
      sessions: [{ id: 's1', project_id: 'p', directory: 'd', title: 't', updated: 0, provider: 'fake', status: 'idle', project: null }],
    }
    const same: SessionsResponse = {
      as_of_seq: 10,
      sessions: [{ id: 's1', project_id: 'p', directory: 'd', title: 't', updated: 0, provider: 'fake', status: 'idle', project: null }],
    }
    const newer: SessionsResponse = {
      as_of_seq: 11,
      sessions: [{ id: 's1', project_id: 'p', directory: 'd', title: 't', updated: 0, provider: 'fake', status: 'idle', project: null }],
    }

    expect(reducer(s0, { type: 'sessions', res: older }).status.s1!).toEqual({ value: 'busy', seq: 10 })
    expect(reducer(s0, { type: 'sessions', res: same }).status.s1!).toEqual({ value: 'busy', seq: 10 })
    expect(reducer(s0, { type: 'sessions', res: newer }).status.s1!).toEqual({ value: 'idle', seq: 11 })
  })
})

describe('reducer sessions action', () => {
  it('replaces the session list and merges status by seq', () => {
    const s0 = reducer(initialState, { type: 'events', events: [mk.status(5, 's1', 'busy')] })
    const res: SessionsResponse = {
      as_of_seq: 3,
      sessions: [{ id: 's1', project_id: 'p', directory: 'd', title: 't', updated: 0, provider: 'fake', status: 'idle', project: null }],
    }
    const s1 = reducer(s0, { type: 'sessions', res })

    expect(s1.sessions).toEqual(res.sessions)
    expect(s1.status.s1!).toEqual({ value: 'busy', seq: 5 })
  })
})

describe('reducer approvals', () => {
  it('drops stale snapshots and returns identity; accepts equal as_of_seq', () => {
    const a1: Approval = { permission_id: 'p1', session_id: 's1', asked_seq: 1, project: null }
    const s0 = reducer(initialState, {
      type: 'approvals',
      res: { as_of_seq: 10, approvals: [a1] },
    })
    const stale = reducer(s0, { type: 'approvals', res: { as_of_seq: 8, approvals: [] } })
    const equal = reducer(s0, { type: 'approvals', res: { as_of_seq: 10, approvals: [] } })

    expect(stale).toBe(s0)
    expect(equal).not.toBe(s0)
    expect(equal.approvalsAsOf).toBe(10)
  })
})

describe('reducer commands', () => {
  it('records command.transitioned including the already_resolved reason; latest seq wins', () => {
    const s1 = reducer(initialState, {
      type: 'events',
      events: [
        mk.transitioned(1, 'c1', 'ACKNOWLEDGED', 'p1'),
        mk.transitioned(2, 'c1', 'REJECTED', 'p1', 'already_resolved'),
        mk.transitioned(3, 'c1', 'SUCCEEDED', 'p1'),
      ],
    })
    const s2 = reducer(initialState, {
      type: 'events',
      events: [mk.transitioned(4, 'c2', 'REJECTED', 'p2', 'already_resolved')],
    })

    expect(s1.commands.c1).toEqual({ state: 'SUCCEEDED', seq: 3 })
    expect(s2.commands.c2).toEqual({ state: 'REJECTED', reason: 'already_resolved', seq: 4 })
  })
})

describe('needsApprovals', () => {
  it('is true for permission asked/replied, command.transitioned and node.abort', () => {
    expect(needsApprovals(mk.asked(1, 's1', 'p1'))).toBe(true)
    expect(needsApprovals(mk.replied(1, 's1', 'p1'))).toBe(true)
    expect(needsApprovals(mk.transitioned(1, 'c1', 'SUCCEEDED', 'p1'))).toBe(true)
    expect(needsApprovals(mk.abort(1, 's1'))).toBe(true)
  })

  it('is false for status, session error, prompt and node error', () => {
    expect(needsApprovals(mk.status(1, 's1', 'busy'))).toBe(false)
    expect(needsApprovals(mk.sessionError(1, 's1'))).toBe(false)
    expect(needsApprovals(mk.prompt(1, 's1', 'hi'))).toBe(false)
    expect(needsApprovals(mk.nodeError(1, 's1'))).toBe(false)
  })
})

describe('reset', () => {
  it('returns the initial state with approvalsAsOf -1 and lastSeq 0', () => {
    const s0 = reducer(initialState, {
      type: 'events',
      events: [mk.asked(1, 's1', 'p1'), mk.status(2, 's1', 'busy')],
    })
    const s1 = reducer(s0, { type: 'reset' })

    expect(s1).toEqual(initialState)
    expect(s1.approvalsAsOf).toBe(-1)
    expect(s1.lastSeq).toBe(0)
  })
})

describe('isReset', () => {
  it('is true when asOf is less than the captured issue seq', () => {
    expect(isReset(3, 500)).toBe(true)
  })

  it('is false when asOf equals or exceeds the captured issue seq', () => {
    expect(isReset(5, 5)).toBe(false)
    expect(isReset(8, 5)).toBe(false)
  })
})
