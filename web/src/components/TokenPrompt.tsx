import { useState, type FormEvent } from 'react'

// The gate shown when nothing is held: no code, no credential and no token. Nothing else in the app
// runs, so no request and no socket is ever made without one. The value is a password field, and it
// may be a pairing link, a bare pairing code or a TSUKURU_TOKEN — the Node decides which.
export function TokenPrompt(props: {
  notice?: string | undefined
  onSubmit: (token: string) => Promise<void>
}) {
  const [value, setValue] = useState('')
  const [problem, setProblem] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent) {
    e.preventDefault()
    const trimmed = value.trim()
    if (!trimmed) {
      setProblem('Nothing to paste.')
      return
    }
    setProblem(null)
    setBusy(true)
    try {
      await props.onSubmit(trimmed)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="gate" onSubmit={submit}>
      <h1 className="wordmark">Tsukuru</h1>
      <p className="lede">
        Open the pairing link the Node printed, paste its code, or paste a TSUKURU_TOKEN. A pasted
        token is kept in this tab only.
      </p>
      {props.notice ? (
        <p className="notice" role="alert">
          {props.notice}
        </p>
      ) : null}
      <label className="label" htmlFor="session-token">
        Paste the pairing link, the pairing code, or a TSUKURU_TOKEN
      </label>
      <input
        id="session-token"
        className="input"
        name="token"
        type="password"
        autoComplete="off"
        spellCheck={false}
        value={value}
        onChange={(e) => setValue(e.target.value)}
      />
      {problem ? (
        <p className="problem" role="alert">
          {problem}
        </p>
      ) : null}
      <button className="action" type="submit" disabled={busy}>
        {busy ? 'Checking' : 'Connect'}
      </button>
    </form>
  )
}