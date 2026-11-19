import { useEffect, useId, useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { api, ApiError, type ProviderStatus } from '../api/client'
import { ProviderIcon, providerLabel } from './icons'
import { errorText } from './ui'

// Fixed words per refusal (openapi createProjectSession). The Node's own message is never shown: it
// is not written for this screen and may say more than the operator needs.
export const START_ERRORS: Record<string, string> = {
  provider_unavailable: 'That provider is not available right now. Choose another or try again later.',
  unknown_project: 'This project is no longer registered.',
  bad_request: 'The session was refused: write a first prompt for the agent.',
  idempotency_key_reused: 'That start was already used for a different request. Press Start again.',
  provider_error: 'The provider could not start the session. Try again.',
}

function startError(e: unknown): string {
  if (e instanceof ApiError && START_ERRORS[e.code] !== undefined) return START_ERRORS[e.code]!
  return errorText(e)
}

// The new session sheet: a provider, a required first prompt (Claude writes no transcript until the
// first message, so a project never fills with empty sessions), Cancel and Start. It sits under the
// project header rather than over it, so the project it starts in stays in view.
export function NewSessionSheet({
  projectId,
  onCancel,
  onStarted,
}: {
  projectId: string
  onCancel: () => void
  /** The Node answered 202: open the new session. */
  onStarted: (sessionId: string) => void | Promise<void>
}) {
  const titleId = useId()
  const [providers, setProviders] = useState<ProviderStatus[] | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [choice, setChoice] = useState<string | null>(null)
  const [prompt, setPrompt] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  // The ref holds before React re-renders: a second click in the same tick is not a second request.
  const inFlight = useRef(false)
  const heading = useRef<HTMLHeadingElement>(null)

  useEffect(() => {
    heading.current?.focus()
    let stale = false
    api
      .providers()
      .then((res) => {
        if (stale) return
        setProviders(res.providers)
        setChoice(res.providers.find((p) => p.status === 'available')?.name ?? null)
      })
      .catch((reason: unknown) => {
        if (!stale) setLoadError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [])

  const ready = choice !== null && prompt.trim() !== '' && !busy

  async function start(e: FormEvent): Promise<void> {
    e.preventDefault()
    if (!ready || inFlight.current || choice === null) return
    inFlight.current = true
    setBusy(true)
    setError(null)
    try {
      const res = await api.createSession(projectId, choice, prompt)
      await onStarted(res.session_id)
    } catch (reason) {
      setError(startError(reason))
    } finally {
      inFlight.current = false
      setBusy(false)
    }
  }

  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'Escape') {
      e.stopPropagation()
      onCancel()
    }
  }

  const none = providers !== null && !providers.some((p) => p.status === 'available')

  return (
    <section className="sheet" role="dialog" aria-labelledby={titleId} onKeyDown={onKeyDown}>
      <h3 className="cell-name" id={titleId} tabIndex={-1} ref={heading}>
        New session
      </h3>
      <form className="sheet-form" onSubmit={(e) => void start(e)}>
        <fieldset className="providers">
          <legend className="label">Provider</legend>
          {providers === null && loadError === null ? <p className="meta">Reading the providers…</p> : null}
          {loadError ? (
            <p className="notice" role="alert">
              {loadError}
            </p>
          ) : null}
          {none ? <p className="meta">No provider can start a session right now.</p> : null}
          {(providers ?? []).map((p) => {
            const off = p.status !== 'available'
            return (
              <label className="provider-choice" key={p.name} data-unavailable={off ? 'true' : undefined}>
                <input
                  type="radio"
                  name="provider"
                  value={p.name}
                  checked={choice === p.name}
                  disabled={off || busy}
                  onChange={() => setChoice(p.name)}
                />
                <ProviderIcon name={p.name} />
                <span>{providerLabel(p.name)}</span>
                {p.version ? <span className="meta">{p.version}</span> : null}
                {off && p.reason ? <span className="meta">{p.reason}</span> : null}
              </label>
            )
          })}
        </fieldset>
        <label className="label" htmlFor={`${titleId}-prompt`}>
          First prompt
        </label>
        <textarea
          id={`${titleId}-prompt`}
          className="input"
          rows={4}
          required
          value={prompt}
          disabled={busy}
          onChange={(e) => setPrompt(e.target.value)}
        />
        {error ? (
          <p className="notice" role="alert">
            {error}
          </p>
        ) : null}
        <div className="inline-actions">
          <button type="button" className="button" onClick={onCancel}>
            Cancel
          </button>
          <button type="submit" className="action" disabled={!ready}>
            {busy ? 'Starting…' : 'Start'}
          </button>
        </div>
      </form>
    </section>
  )
}
