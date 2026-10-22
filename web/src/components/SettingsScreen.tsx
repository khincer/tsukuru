import { useEffect, useState } from 'react'
import { api, type Device, type NodeInfo } from '../api/client'
import { errorText } from './ui'

// Screen-local state on purpose: devices and node info are not in the event stream, so nothing here
// is lifted into the Shell. The Shell's "a screen must never take its own second snapshot" rule is
// about sessions and approvals only.
// Local date and time: the time-only clock in SessionScreen is wrong for a device paired days ago.
function when(ts: string): string {
  const d = new Date(ts)
  return Number.isNaN(d.getTime()) ? ts : d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
}

export function SettingsScreen({ onSignOut: _onSignOut }: { onSignOut: () => Promise<void> }) {
  const [node, setNode] = useState<NodeInfo | null>(null)
  const [nodeError, setNodeError] = useState<string | null>(null)
  // No answer and no failure yet means a read is in flight (the ChangesTab pattern).
  const loading = node === null && nodeError === null
  useEffect(() => {
    let stale = false
    api
      .node()
      .then((next) => {
        if (!stale) setNode(next)
      })
      .catch((reason: unknown) => {
        if (!stale) setNodeError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [])

  const [devices, setDevices] = useState<Device[] | null>(null)
  const [devicesError, setDevicesError] = useState<string | null>(null)
  const devicesLoading = devices === null && devicesError === null
  // Active first, revoked after; the server order holds inside each group.
  const ordered = devices ? [...devices.filter((d) => !d.revoked_at), ...devices.filter((d) => d.revoked_at)] : []

  useEffect(() => {
    let stale = false
    api
      .devices()
      .then((next) => {
        if (!stale) setDevices(next)
      })
      .catch((reason: unknown) => {
        if (!stale) setDevicesError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [])

  return (
    <div>
      <h2>Settings</h2>
      <section>
        <h3>Devices</h3>
        {devicesLoading ? <p className="meta">Loading devices</p> : null}
        {devicesError ? (
          <p className="notice" role="alert">
            {devicesError}
          </p>
        ) : null}
        {devices ? (
          <ul className="list">
            {ordered.map((d) => (
              <li key={d.id} className={d.revoked_at ? 'row device-revoked' : 'row'}>
                <div className="row-link">
                  <span className="row-title">{d.name}</span>
                  <span className="meta">Created {when(d.created_at)}</span>
                  <span className="meta">Last used {d.last_used_at ? when(d.last_used_at) : 'never'}</span>
                  {d.revoked_at ? <span className="meta">Revoked {when(d.revoked_at)}</span> : null}
                </div>
                {d.current ? <span className="meta">This device</span> : null}
                {d.revoked_at ? null : <button className="quiet">Revoke</button>}
              </li>
            ))}
          </ul>
        ) : null}
      </section>
      <section>
        <h3>Node</h3>
        {loading ? <p className="meta">Loading node</p> : null}
        {nodeError ? (
          <p className="notice" role="alert">
            {nodeError}
          </p>
        ) : null}
        {node ? (
          <dl>
            <dt>Node id</dt>
            <dd>{node.node_id}</dd>
            <dt>Version</dt>
            <dd>{node.version}</dd>
            <dt>Started</dt>
            <dd>{node.started_at}</dd>
          </dl>
        ) : null}
      </section>
    </div>
  )
}
