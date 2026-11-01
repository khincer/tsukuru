import { useCallback, useRef, useState } from "react";

import { ApiError } from "../api/client";

export type Note = { error: boolean; text: string };

// Fixed texts only: nothing the Node wrote is shown as a failure reason.
function failure(e: unknown): string {
  if (!(e instanceof ApiError)) return "The request could not be sent.";
  if (e.status === 409) return "The session changed state. Try again.";
  return e.status === 0 ? "Could not reach the Node. Try again." : "The request could not be sent.";
}

// One control that talks to the Node: a ref gates a second press now, the state paints the lock.
// The handler returns nothing, so a press never waits on the request.
export function useAction(run: () => Promise<void>, done: string) {
  const locked = useRef(false);
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<Note | null>(null);
  const start = useCallback(() => {
    if (locked.current) return;
    locked.current = true;
    setBusy(true);
    setNote(null);
    run().then(
      () => setNote({ error: false, text: done }),
      (e: unknown) => setNote({ error: true, text: failure(e) }),
    ).finally(() => {
      locked.current = false;
      setBusy(false);
    });
  }, [run, done]);
  return { start, busy, note };
}
