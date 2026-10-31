import { useEffect, useRef, useState } from 'react'
import { api, type Usage } from '../api/client'

// What the provider says this session has consumed, as one muted line in the header. Cost is the
// provider's own number and says so; it is never a bill. Absent parts are left out, a reported 0 is
// shown, and a failure or an unsupported provider draws nothing at all: the header is not an alarm.
// Every value is built into one string and rendered as a text node.

const grouped = (n: number): string => n.toLocaleString('en-US')

// Cents, except below a cent where rounding would turn a real cost into $0.00.
const dollars = (n: number): string =>
  n.toLocaleString('en-US', {
    style: 'currency',
    currency: 'USD',
    minimumFractionDigits: 2,
    maximumFractionDigits: n > 0 && n < 0.01 ? 4 : 2,
  })

const sum = (a?: number, b?: number): number | undefined => (a === undefined && b === undefined ? undefined : (a ?? 0) + (b ?? 0))

export function usageLine(u: Usage): { text: string; title: string } | null {
  const parts: string[] = []
  if (u.input_tokens !== undefined) parts.push(`${grouped(u.input_tokens)} in`)
  if (u.output_tokens !== undefined) parts.push(`${grouped(u.output_tokens)} out`)
  const cache = sum(u.cache_read_tokens, u.cache_write_tokens)
  if (cache !== undefined) parts.push(`${grouped(cache)} cache`)
  if (u.cost_usd !== undefined) parts.push(`${dollars(u.cost_usd)}${u.partial ? ' (partial)' : ''} provider-reported`)
  if (parts.length === 0) return null

  const detail: string[] = []
  if (u.cache_read_tokens !== undefined) detail.push(`Cache read ${grouped(u.cache_read_tokens)}`)
  if (u.cache_write_tokens !== undefined) detail.push(`cache write ${grouped(u.cache_write_tokens)}`)
  if (u.reasoning_tokens !== undefined) detail.push(`reasoning ${grouped(u.reasoning_tokens)}`)
  const title = [
    'Figures are provider-reported, not a bill.',
    detail.length ? `${detail.join(', ')}.` : '',
    u.partial ? 'Some model costs were unknown; the cost is a lower bound.' : '',
  ]
    .filter(Boolean)
    .join(' ')
  return { text: parts.join(' · '), title }
}

export function SessionUsage({ sessionId, state }: { sessionId: string; state: string | undefined }) {
  // The answer is kept with the session it was read for, so a session change shows nothing until the
  // new answer arrives, and an old one can never be painted under the new name.
  const [held, setHeld] = useState<{ sid: string; usage: Usage | null } | null>(null)
  const [reads, setReads] = useState(0)
  const previous = useRef(state)
  // The session this mount learned is unsupported: nothing more is read for it.
  const unsupported = useRef<string | null>(null)

  // A read is wanted after a run that was seen to end. A status that first shows up as idle is not one.
  useEffect(() => {
    const was = previous.current
    previous.current = state
    if (state === 'idle' && was !== undefined && was !== 'idle') setReads((n) => n + 1)
  }, [state])

  // One effect owns every read: open, a session change, a finished run. `stale` drops an answer that
  // arrives after any of them. A failed read hides the line rather than keeping the last good value.
  useEffect(() => {
    if (unsupported.current === sessionId) return
    let stale = false
    api
      .usage(sessionId)
      .then((res) => {
        if (stale) return
        if (!res.supported) unsupported.current = sessionId
        setHeld({ sid: sessionId, usage: res.supported ? (res.usage ?? null) : null })
      })
      .catch(() => {
        if (!stale) setHeld({ sid: sessionId, usage: null })
      })
    return () => {
      stale = true
    }
  }, [sessionId, reads])

  const line = held !== null && held.sid === sessionId && held.usage !== null ? usageLine(held.usage) : null
  if (line === null) return null
  return (
    <p className="meta usage" title={line.title}>
      {line.text}
    </p>
  )
}
