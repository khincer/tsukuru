import { useState, type FormEvent } from 'react'

// The gate shown when there is no token: nothing else in the app runs, so no request and no socket
// is ever made without one. The value is a password field, verified by the Node before it is stored.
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
      setProblem('The token cannot be empty.')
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
      <p className="lede">Paste the token the Node printed. It is kept in this tab only.</p>
      {props.notice ? (
        <p className="notice" role="alert">
          {props.notice}
        </p>
      ) : null}
      <label className="label" htmlFor="session-token">
        Session token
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