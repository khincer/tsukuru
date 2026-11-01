import { useEffect, useState } from 'react'
import { api, type Device, type NodeConfig, type NodeInfo } from '../api/client'
import { AddPhone } from './AddPhone'
import { errorText } from './ui'

// Local date and time: the time-only clock in SessionScreen is wrong for a device paired days ago.
function when(ts: string): string {
  const d = new Date(ts)
  return Number.isNaN(d.getTime()) ? ts : d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
}

// How the UI names a provider. A name with no entry is shown as the Node sent it, as text.
const PROVIDER_LABELS: Record<string, string> = { claude: 'Claude', opencode: 'OpenCode', fake: 'Fake' }
const providerLabel = (name: string): string => PROVIDER_LABELS[name] ?? name

const WEB_LABELS: Record<string, string> = { embedded: 'Embedded', directory: 'Directory', none: 'None' }

// The effective configuration, field by field: only these named fields are ever read, so a key
// the Node did not document is never rendered. Provider-specific rows appear only when set.
function ConfigRows({ config }: { config: NodeConfig }) {
  return (
    <>
      <dt>Listen address</dt>
      <dd>{config.listen_addr}</dd>
      <dt>Public URL</dt>
      <dd>{config.public_url ?? 'Not set'}</dd>
      <dt>Allowed origins</dt>
      <dd>{config.allowed_origins.length > 0 ? config.allowed_origins.join(', ') : 'None'}</dd>
      <dt>Static token</dt>
      <dd>{config.static_token ? 'Set' : 'Not set'}</dd>
      <dt>Web client</dt>
      <dd>{WEB_LABELS[config.web_client] ?? config.web_client}</dd>
      {config.claude_permission_mode ? (
        <>
          <dt>Permission mode</dt>
          <dd>{config.claude_permission_mode}</dd>
        </>
      ) : null}
      {config.opencode_url ? (
        <>
          <dt>OpenCode URL</dt>
          <dd>{config.opencode_url}</dd>
        </>
      ) : null}
    </>
  )
}

// Screen-local state on purpose: devices and node info are not in the event stream, so nothing here
// is lifted into the Shell. The Shell's "a screen must never take its own second snapshot" rule is
// about sessions and approvals only.
export function SettingsScreen({
  onSignOut,
  signingOut,
}: {
  onSignOut: () => Promise<void>
  signingOut: boolean
}) {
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

  const [config, setConfig] = useState<NodeConfig | null>(null)
  const [configError, setConfigError] = useState<string | null>(null)
  useEffect(() => {
    let stale = false
    api
      .nodeConfig()
      .then((next) => {
        if (!stale) setConfig(next)
      })
      .catch((reason: unknown) => {
        if (!stale) setConfigError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [])

  const [devices, setDevices] = useState<Device[] | null>(null)
  const [devicesError, setDevicesError] = useState<string | null>(null)
  // Bumped after a revoke so the list is read again; the old list stays up until the new one lands.
  const [nonce, setNonce] = useState(0)
  // One confirm open at a time. `focusBack` is the row whose Revoke takes focus after a cancel.
  const [confirming, setConfirming] = useState<string | null>(null)
  const [focusBack, setFocusBack] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [revokeError, setRevokeError] = useState<string | null>(null)
  const [revoked, setRevoked] = useState(false)
  const devicesLoading = devices === null && devicesError === null
  // Active first, revoked after; the server order holds inside each group.
  const ordered = devices ? [...devices.filter((d) => !d.revoked_at), ...devices.filter((d) => d.revoked_at)] : []

  useEffect(() => {
    let stale = false
    api
      .devices()
      .then((next) => {
        if (!stale) {
          setDevices(next)
          setDevicesError(null)
        }
      })
      .catch((reason: unknown) => {
        if (!stale) setDevicesError(errorText(reason))
      })
    return () => {
      stale = true
    }
  }, [nonce])

  const locked = busy || signingOut
  const open = (id: string) => {
    setConfirming(id)
    setFocusBack(null)
    setRevokeError(null)
    setRevoked(false)
  }
  const cancel = (id: string) => {
    setConfirming(null)
    setFocusBack(id)
  }
  const confirm = (d: Device) => {
    // The current device is revoked by the Shell's sign-out, which also clears the stores and
    // shows the clean notice; the screen never sends that DELETE itself.
    if (d.current) {
      void onSignOut()
      return
    }
    const id = d.id
    setBusy(true)
    api
      .revoke(id)
      .then(() => {
        setRevoked(true)
        setNonce((n) => n + 1)
      })
      .catch((reason: unknown) => {
        setRevokeError(errorText(reason))
        setFocusBack(id)
      })
      .finally(() => {
        setConfirming(null)
        setBusy(false)
      })
  }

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
        {revokeError ? (
          <p className="notice" role="alert">
            {revokeError}
          </p>
        ) : null}
        {revoked ? (
          <p className="meta" role="status">
            Revoked.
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
                {d.revoked_at ? null : confirming === d.id ? (
                  <div
                    key="confirm"
                    className="device-actions"
                    onKeyDown={(e) => {
                      if (e.key === 'Escape' && !locked) cancel(d.id)
                    }}
                  >
                    <button className="action" disabled={locked} onClick={() => confirm(d)}>
                      Confirm
                    </button>
                    <button className="quiet" autoFocus disabled={locked} onClick={() => cancel(d.id)}>
                      Cancel
                    </button>
                  </div>
                ) : (
                  <div key="idle" className="device-actions">
                    <button className="quiet" autoFocus={focusBack === d.id} disabled={locked} onClick={() => open(d.id)}>
                      Revoke
                    </button>
                  </div>
                )}
              </li>
            ))}
          </ul>
        ) : null}
      </section>
      <AddPhone />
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
            <dt>Provider</dt>
            <dd>{providerLabel(node.provider.name)}</dd>
            <dt>Started</dt>
            <dd>
              <time dateTime={node.started_at}>{when(node.started_at)}</time>
            </dd>
            {config ? <ConfigRows config={config} /> : null}
          </dl>
        ) : null}
        {configError ? (
          <p className="notice" role="alert">
            {configError}
          </p>
        ) : null}
      </section>
    </div>
  )
}
