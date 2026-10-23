import { useEffect, useState } from 'react'
import { api, type MessagesResponse } from '../api/client'
import type { components } from '../api/schema'

type Session = components['schemas']['Session']
type Message = MessagesResponse['messages'][number]
type Part = Message['parts'][number]

// What the session said, read through the Node when the operator opens the panel: nothing is kept
// between visits to the screen and the closed panel costs no request. Every string below is the
// server's, already scrubbed, and goes on screen as a text node and nothing else.

const clock = (ms: number): string => {
  const at = new Date(ms)
  return Number.isNaN(at.getTime()) ? '' : at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
}

function PartView({ part }: { part: Part }) {
  switch (part.type) {
    case 'text':
      return <pre className="transcript-text">{part.text ?? ''}</pre>
    case 'reasoning':
      // Closed on purpose: the model's working is context, not the answer.
      return (
        <details className="transcript-thinking">
          <summary>Thinking</summary>
          <pre className="transcript-text">{part.text ?? ''}</pre>
        </details>
      )
    default:
      // tool parts arrive in a later change; until then they read like any part this screen does not draw
      return <p className="meta">[other]</p>
  }
}

export function Transcript({ session }: { session: Session }) {
  const [open, setOpen] = useState(false)
  const [data, setData] = useState<MessagesResponse | null>(null)
  // No answer yet while open is the only "loading": storing it too would be a second way to say it.
  const loading = open && data === null

  // The first open reads; closing and opening again keeps what is held.
  useEffect(() => {
    if (!open || data !== null) return
    let stale = false
    api
      .messages(session.id)
      .then((next) => {
        if (!stale) setData(next)
      })
      .catch(() => {
        // the failure state is drawn by a later change; the rejection must not escape unhandled
      })
    return () => {
      stale = true
    }
  }, [open, data, session.id])

  return (
    <details className="transcript" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>Transcript</summary>
      <div className="transcript-body">
        {loading ? <p className="meta">Reading the transcript…</p> : null}
        {data ? (
          <ul className="transcript-messages">
            {data.messages.map((m) => (
              <li key={m.id} className="transcript-message">
                <div className="transcript-who">
                  <span className="transcript-role">{m.role}</span>
                  <span className="meta">{clock(m.time)}</span>
                </div>
                {m.parts.map((p, i) => (
                  <PartView key={i} part={p} />
                ))}
              </li>
            ))}
          </ul>
        ) : null}
      </div>
    </details>
  )
}
