import { ApiError } from '../api/client'
import type { StreamStatus } from '../stream/stream'

// The one place a REST failure becomes a sentence. Nothing is interpolated from the request, so
// there is no token to redact: it only ever travels in the Authorization header.
export function errorText(e: unknown): string {
  if (!(e instanceof ApiError)) return 'Something went wrong.'
  switch (e.status) {
    case 0:
      return 'Cannot reach the Node.'
    case 401:
      return 'That token was rejected.'
    case 403:
      return 'Access denied from this address.'
    case 404:
      return 'Not found.'
    case 502:
      return `The agent provider is unavailable — ${e.message}`
    default:
      return e.message
  }
}

// A wrong address is a dead end unless it carries the way out. The href is the only exit, so it has
// to stay "#/": anything else leaves the operator with no way home and no way to say so.
export function NotFound() {
  return (
    <div>
      <p className="lede">That address holds nothing.</p>
      <a className="link" href="#/">
        Back to projects
      </a>
    </div>
  )
}

// The header pill says the one thing a developer needs without opening the network panel: is the
// log still flowing.
export function pillText(status: StreamStatus): string {
  switch (status) {
    case 'live':
      return 'live'
    case 'reconnecting':
      return 'reconnecting'
    case 'unauthorized':
      return 'token rejected'
    case 'denied':
      return 'access denied'
    case 'stopped':
      return 'stopped'
    default:
      return 'connecting'
  }
}