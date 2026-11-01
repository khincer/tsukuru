import { useEffect, useLayoutEffect, useRef, useState } from "react";

import type { components } from "../api/schema";
import { rnSignals } from "./signals";
import { openStream, type StreamStatus } from "./stream";

type Event = components["schemas"]["Event"];

// What the stream needs from a paired session. Only base and token decide the socket's identity;
// probe and onUnauthorized are read from a ref so a new object per render cannot restart it.
export type Connection = {
  base: string;
  token: string;
  probe(from: number): Promise<number>;
  onUnauthorized(): void;
};

// One stream per (credential, epoch), always from 0: the whole log, then live. A credential change or an
// epoch bump means the events in hand belong to a log this client no longer trusts, so the socket is
// torn down and refilled rather than continued. No connection (unpaired) opens no socket.
export function useEventStream(
  conn: Connection | null,
  epoch: number,
  onEvent: (e: Event) => void,
  onReset: () => void,
): StreamStatus {
  const [status, setStatus] = useState<StreamStatus>("connecting");
  const live = useRef({ conn, onEvent, onReset });
  // Layout, not passive: a frame can arrive between a commit and its passive effects, and it must
  // reach the handler of the render the screen already shows, not the one before it.
  useLayoutEffect(() => {
    live.current = { conn, onEvent, onReset };
  });

  const base = conn?.base;
  const token = conn?.token;
  useEffect(() => {
    if (!base || !token) return;
    setStatus("connecting");
    const stream = openStream({
      base,
      token,
      from: 0,
      onEvent: (e) => live.current.onEvent(e),
      onStatus: setStatus,
      onReset: () => live.current.onReset(),
      onUnauthorized: () => live.current.conn?.onUnauthorized(),
      probe: (from) => (live.current.conn as Connection).probe(from),
      signals: rnSignals(),
    });
    return () => stream.stop();
  }, [base, token, epoch]);

  return status;
}
