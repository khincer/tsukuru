import { useEffect, useId, useRef, useState } from 'react'
import { api, type MessagesResponse } from '../api/client'
import type { components } from '../api/schema'
import { RefreshIcon } from './icons'
import { errorText } from './ui'

type Session = components['schemas']['Session']
type Message = MessagesResponse['messages'][number]
type Part = Message['parts'][number]

// What the session said, read through the Node as soon as the screen opens and again after each run
// that ends: nothing is kept between visits to the screen. Every string below is the server's, already
// scrubbed, and goes on screen as a text node and nothing else.

const clock = (ms: number): string => {
  const at = new Date(ms)
  return Number.isNaN(at.getTime()) ? '' : at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
}

// A part the server cut says so next to the part: a transcript that stops mid-line must not look whole.
const Cut = ({ part }: { part: Part }) => (part.truncated ? <p className="meta">(cut)</p> : null)

function PartView({ part }: { part: Part }) {
  switch (part.type) {
    case 'text':
      return (
        <>
          <pre className="transcript-say">{part.text ?? ''}</pre>
          <Cut part={part} />
        </>
      )
    case 'reasoning':
      // Closed on purpose: the model's working is context, not the answer.
      return (
        <details className="transcript-thinking">
          <summary>Thinking</summary>
          <pre className="transcript-text">{part.text ?? ''}</pre>
          <Cut part={part} />
        </details>
      )
    case 'tool': {
      const call = part.tool
      if (!call) break // a tool part with no payload has nothing to draw: it reads like any other unknown part
      // Input and output are the bulky, least-trusted strings, so they stay behind a closed disclosure;
      // an empty side is left out rather than drawn as an empty box.
      const shown = call.input !== '' || call.output !== '' || part.truncated
      return (
        <>
          <p className="meta">{`${call.name} — ${call.status}`}</p>
          {shown ? (
            <details className="transcript-thinking">
              <summary>Input and output</summary>
              {call.input !== '' ? <pre className="transcript-text">{call.input}</pre> : null}
              {call.output !== '' ? <pre className="transcript-text">{call.output}</pre> : null}
              <Cut part={part} />
            </details>
          ) : null}
        </>
      )
    }
  }
  return <p className="meta">[other]</p>
}

export function Transcript({ session, state }: { session: Session; state?: string }) {
  const [nonce, setNonce] = useState(0) // Refresh or a finished run: a new read of the same session
  // The answer and the read it came from: the effect compares that read with the one being asked for.
  const [held, setHeld] = useState<{ nonce: number; data: MessagesResponse } | null>(null)
  const [error, setError] = useState<string | null>(null)
  const previous = useRef(state)
  const list = useRef<HTMLUListElement>(null)
  const title = useId()
  const data = held?.data ?? null
  const heldNonce = held?.nonce
  // Nothing held and nothing failed means a read is in flight; storing that too would be a second way
  // to say it, and the two would eventually disagree.
  const loading = data === null && error === null

  // A run that was seen to end has a new reply to show, as SessionUsage reads its figures again. A
  // status that first shows up as idle is not one.
  useEffect(() => {
    const was = previous.current
    previous.current = state
    if (state === 'idle' && was !== undefined && was !== 'idle') setNonce((n) => n + 1)
  }, [state])

  // A chat opens at its newest message, and every read lands there again. jsdom has no
  // scrollIntoView, so the call is guarded rather than assumed.
  useEffect(() => {
    const last = list.current?.lastElementChild
    if (last && typeof last.scrollIntoView === 'function') last.scrollIntoView({ block: 'end' })
  }, [data])

  // A different session is a different transcript: the old one must never sit under the new name, so a
  // session change drops what is on screen. A refresh does not — see below.
  useEffect(() => {
    setHeld(null)
    setError(null)
  }, [session.id])

  // One effect owns every read: the screen mounted, the route moved to another session, a run ended or
  // the operator pressed Refresh. A re-render reads nothing; `stale` drops an answer that arrives after
  // any of those, so one session's words can never be painted under another one's name.
  useEffect(() => {
    if (heldNonce === nonce) return
    let stale = false
    // A failure leaves the held transcript alone on purpose: the last read plus the reason it is out of
    // date says more than a blank panel.
    api
      .messages(session.id)
      .then((next) => {
        if (!stale) {
          setHeld({ nonce, data: next })
          setError(null)
        }
      })
      .catch((reason: unknown) => {
        if (!stale) setError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [session.id, nonce, heldNonce])

  // A conversation, shown as soon as the screen opens: the operator's words on the right in a bubble,
  // the agent's on the left. The side is for the eye; the role stays as text for assistive tech.
  return (
    <section className="transcript" aria-labelledby={title}>
      <div className="transcript-head">
        <h3 className="transcript-title" id={title}>
          Transcript
        </h3>
        <button
          type="button"
          className="button button--icon"
          aria-label="Refresh"
          title="Refresh"
          onClick={() => setNonce((n) => n + 1)}
        >
          <RefreshIcon />
        </button>
      </div>
      <p className="meta">Secrets in tool input and output may not be fully redacted.</p>
      {data?.truncated ? <p className="meta">Older messages or long parts were cut — this is not the whole transcript.</p> : null}
      {error ? <p className="problem" role="alert">{error}</p> : null}
      {loading ? <p className="meta">Reading the transcript…</p> : null}
      {data ? (
        <ul className="transcript-messages" ref={list}>
          {data.messages.map((m, n) => (
            // the provider's id is not promised unique, and a repeated key makes React drop or double a row
            <li key={`${n}:${m.id}`} className="transcript-message" data-role={m.role}>
              <div className="transcript-who">
                <span className="transcript-role visually-hidden">{m.role}</span>
                <span className="meta">{clock(m.time)}</span>
              </div>
              {m.parts.map((p, i) => (
                <PartView key={i} part={p} />
              ))}
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  )
}
