import { renderHook } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { lastSocket, stubWebSocket } from '../test/mockws'
import { useEventStream } from './useEventStream'

afterEach(() => vi.unstubAllGlobals())

// The callbacks are inline arrows on purpose: a new identity per render must not restart the socket.
it('no token opens no socket, and a token or epoch change restarts the stream from 0', () => {
  const none = stubWebSocket()
  const without = renderHook(() => useEventStream(null, 0, () => {}, () => {}))
  expect(none).toHaveLength(0)
  without.unmount()

  const sockets = stubWebSocket()
  const { rerender, unmount } = renderHook(
    ({ token, epoch }) => useEventStream(token, epoch, () => {}, () => {}),
    { initialProps: { token: 'tok-A', epoch: 0 } },
  )
  expect(sockets[0]?.url).toContain('from_seq=0')

  rerender({ token: 'tok-B', epoch: 0 })
  expect(sockets[0]?.closeCodes).toEqual([1000])
  expect(sockets[1]?.url).toContain('from_seq=0')

  rerender({ token: 'tok-B', epoch: 1 })
  expect(sockets[2]?.url).toContain('from_seq=0')

  unmount()
  expect(sockets[2]?.closeCodes).toEqual([1000])
  lastSocket(sockets).remoteClose()
  expect(sockets).toHaveLength(3) // an unmounted stream never reconnects
})
