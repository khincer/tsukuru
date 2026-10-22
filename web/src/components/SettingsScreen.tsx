import { useEffect, useState } from 'react'
import { api, type NodeInfo } from '../api/client'
import { errorText } from './ui'

// Screen-local state on purpose: devices and node info are not in the event stream, so nothing here
// is lifted into the Shell. The Shell's "a screen must never take its own second snapshot" rule is
// about sessions and approvals only.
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

  return (
    <div>
      <h2>Settings</h2>
      <section>
        <h3>Devices</h3>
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
