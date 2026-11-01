import { act, renderHook } from "@testing-library/react-native";

import { ApiError } from "../api/client";
import { stubWebSocket } from "../../test/mockws";
import { useEventStream, type Connection } from "./useEventStream";

const mockSubscribe = jest.fn(() => jest.fn());
jest.mock("./signals", () => ({ rnSignals: () => ({ subscribe: mockSubscribe }) }));

const conn = (token: string): Connection => ({
  base: "https://node.example",
  token,
  probe: jest.fn(async () => 0),
  onUnauthorized: jest.fn(),
});

beforeEach(() => mockSubscribe.mockClear());

// The callbacks are inline arrows on purpose: a new identity per render must not restart the socket.
it("no connection opens no socket; a token or epoch change restarts the stream from 0", async () => {
  const none = stubWebSocket();
  const without = await renderHook(() => useEventStream(null, 0, () => {}, () => {}));
  expect(none).toHaveLength(0);
  await without.unmount();

  const sockets = stubWebSocket();
  const a = conn("tok-A");
  const { rerender, unmount } = await renderHook(
    ({ c, epoch }: { c: Connection; epoch: number }) => useEventStream(c, epoch, () => {}, () => {}),
    { initialProps: { c: a, epoch: 0 } },
  );
  expect(sockets[0].url).toBe("wss://node.example/api/v1/ws?from_seq=0");
  expect(sockets[0].protocols).toEqual(["tsukuru.v1", "bearer.tok-A"]);
  expect(mockSubscribe).toHaveBeenCalledTimes(1); // the stream is wired to the app-state and network signals

  await rerender({ c: { ...a }, epoch: 0 }); // same credential, new object: no restart
  expect(sockets).toHaveLength(1);

  await rerender({ c: conn("tok-B"), epoch: 0 });
  expect(sockets[0].closeCodes).toEqual([1000]);
  expect(sockets[1].protocols).toEqual(["tsukuru.v1", "bearer.tok-B"]);

  await rerender({ c: conn("tok-B"), epoch: 1 });
  expect(sockets[2].url).toContain("from_seq=0");

  await unmount();
  expect(sockets[2].closeCodes).toEqual([1000]);
  sockets[2].remoteClose();
  expect(sockets).toHaveLength(3); // an unmounted stream never reconnects
});

it("reports the status, forwards events and resets, and signals a refused credential", async () => {
  const sockets = stubWebSocket();
  const c = conn("tok-A");
  c.probe = jest.fn(async () => {
    throw new ApiError(401, "unauthorized", "no");
  });
  const onEvent = jest.fn();
  const { result } = await renderHook(() => useEventStream(c, 0, onEvent, () => {}));
  expect(result.current).toBe("connecting");
  await act(async () => sockets[0].open());
  expect(result.current).toBe("live");
  sockets[0].message(JSON.stringify({ seq: 1, type: "session_started" }));
  expect(onEvent).toHaveBeenCalledWith({ seq: 1, type: "session_started" });

  // policy close: the probe finds the credential refused
  await act(async () => sockets[0].remoteClose(1008));
  expect(c.onUnauthorized).toHaveBeenCalledTimes(1);
  expect(result.current).toBe("unauthorized");
});
