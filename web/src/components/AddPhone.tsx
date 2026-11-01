import { useEffect, useRef, useState } from 'react'
import { api } from '../api/client'
import { PairingQr } from './PairingQr'

// What the screen keeps of a minted code: the link only as the QR input and the expiry. The code
// itself is dropped on arrival; neither is ever rendered as text, an attribute, a log or an error.
type Showing = { pairUrl: string | null; expiresAt: number }

function minutesLeft(ms: number): string {
  const m = Math.ceil(ms / 60_000)
  return m === 1 ? 'Expires in 1 minute' : `Expires in ${m} minutes`
}

// Add a phone: an already-paired device mints a fresh one-time code on demand and shows it to the
// phone as a QR code. Done, expiry and leaving the screen all drop it.
export function AddPhone() {
  const [showing, setShowing] = useState<Showing | null>(null)
  const [busy, setBusy] = useState(false)
  const [expired, setExpired] = useState(false)
  const [failed, setFailed] = useState(false)
  const [now, setNow] = useState(() => Date.now())
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  useEffect(() => {
    if (!showing) return
    const tick = () => {
      const t = Date.now()
      if (t >= showing.expiresAt) {
        setShowing(null)
        setExpired(true)
      } else {
        setNow(t)
      }
    }
    const id = setInterval(tick, 1000)
    return () => clearInterval(id)
  }, [showing])

  const mint = () => {
    setBusy(true)
    setExpired(false)
    setFailed(false)
    api
      .pairingCode()
      .then((p) => {
        if (!mounted.current) return
        setNow(Date.now())
        setShowing({ pairUrl: p.pair_url, expiresAt: Date.parse(p.expires_at) })
      })
      .catch(() => {
        // fixed text: whatever came back is never shown
        if (mounted.current) setFailed(true)
      })
      .finally(() => {
        if (mounted.current) setBusy(false)
      })
  }

  return (
    <section>
      <h3>Add a phone</h3>
      {failed ? (
        <p className="notice" role="alert">
          Could not create a pairing code.
        </p>
      ) : null}
      {showing ? (
        <div className="pairing">
          {showing.pairUrl ? (
            <>
              <PairingQr text={showing.pairUrl} />
              <p>Scan with the Tsukuru app</p>
              <p className="meta">{minutesLeft(showing.expiresAt - now)}</p>
            </>
          ) : (
            <p className="notice">Set TSUKURU_PUBLIC_URL on the Node to pair a phone over Tailscale.</p>
          )}
          <button className="quiet" onClick={() => setShowing(null)}>
            Done
          </button>
        </div>
      ) : expired ? (
        <>
          <p className="meta">That code expired.</p>
          <button className="action" disabled={busy} onClick={mint}>
            New code
          </button>
        </>
      ) : (
        <button className="action" disabled={busy} onClick={mint}>
          Add a phone
        </button>
      )}
    </section>
  )
}
