import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { components } from '../api/schema'
import { openStream, type StreamStatus } from './stream'

type Event = components['schemas']['Event']

// One stream per (token, epoch), always from 0: the whole log, then live. A token change or an epoch
// bump means the events in hand belong to a log this client no longer trusts, so the socket is torn
// down and refilled rather than continued. The callbacks live in a ref so an inline arrow in the
// caller cannot tear the socket down on every render.
export function useEventStream(
  token: string | null,
  epoch: number,
  onEvent: (e: Event) => void,
  onReset: () => void,
): StreamStatus {
  const [status, setStatus] = useState<StreamStatus>('connecting')
  const handlers = useRef({ onEvent, onReset })
  // Layout, not passive: a frame can arrive between a commit and its passive effects, and it must
  // reach the handler of the render the DOM already shows, not the one before it.
  useLayoutEffect(() => {
    handlers.current = { onEvent, onReset }
  })

  useEffect(() => {
    if (!token) return
    const stream = openStream({
      token,
      from: 0,
      onEvent: (e) => handlers.current.onEvent(e),
      onStatus: setStatus,
      onReset: () => handlers.current.onReset(),
    })
    return () => stream.stop()
  }, [token, epoch])

  return status
}
