// Ported verbatim from web/src/state/trace.ts (commandTraces, TERMINAL).
import type { Reply } from '../api/client'
import type { components } from '../api/schema'

type Event = components['schemas']['Event']
type CommandState = components['schemas']['CommandState']

export interface Trace {
  commandId: string
  permissionId: string
  sessionId: string
  projectId: string
  reply?: Reply
  reason?: string
  states: CommandState[]
  /** The latest state: `states.at(-1)`. */
  state: CommandState
  createdAt: string
  updatedAt: string
  /** Set exactly when `state` is terminal. */
  completedAt?: string
  /** Set exactly when `state` is FAILED. */
  error?: { code: string; message: string }
}

// Mirrors node/internal/commands/view.go: the states with no outgoing edge, the four the operator is
// waiting for. The session screen reads its result banner from the same set.
export const TERMINAL: ReadonlySet<CommandState> = new Set<CommandState>(['SUCCEEDED', 'FAILED', 'CANCELLED', 'REJECTED'])

// One trace per command_id from the held `command.transitioned` rows, mirroring commands.ViewOf: rows
// are read in ascending seq (each seq once) and the LAST one carries state, reply, reason and
// permission. `sessions` keeps only commands of those session ids; undefined keeps all.
export function commandTraces(events: Event[], sessions?: ReadonlySet<string>): Trace[] {
  const rows = Array.from(
    new Map(
      events
        .filter((e): e is Extract<Event, { type: 'command.transitioned' }> => e.type === 'command.transitioned')
        .map((e) => [e.seq, e]),
    ).values(),
  ).sort((a, b) => a.seq - b.seq)

  const byCommand = new Map<string, typeof rows>()
  for (const row of rows) {
    const id = row.payload?.command_id
    if (!id) continue
    byCommand.set(id, [...(byCommand.get(id) ?? []), row])
  }

  const traces: Trace[] = []
  for (const group of byCommand.values()) {
    const first = group[0]
    const last = group.at(-1)
    const p = last?.payload
    if (!first || !last || !p) continue
    if (sessions && !sessions.has(last.session_id ?? '')) continue
    const terminal = TERMINAL.has(p.state)
    traces.push({
      commandId: p.command_id,
      permissionId: p.permission_id,
      sessionId: last.session_id ?? '',
      projectId: last.project_id ?? '',
      reply: p.reply,
      reason: p.reason,
      states: group.map((r) => r.payload!.state),
      state: p.state,
      createdAt: first.ts,
      updatedAt: last.ts,
      completedAt: terminal ? last.ts : undefined,
      error: p.state === 'FAILED' ? { code: p.error_code ?? '', message: p.error_message ?? '' } : undefined,
    })
  }
  return traces // Map keeps insertion order, i.e. ascending first seq
}
