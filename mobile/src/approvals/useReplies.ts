import { useCallback, useRef, useState } from "react";

import { ApiError, type Client, type Reply } from "../api/client";
import { replyNote, SENT_TEXT, type ReplyNote } from "./describeApproval";

// Fixed texts only: nothing the Node or the provider wrote is shown as a failure reason.
const CONFLICT = "This request changed before your answer arrived. The list was refreshed.";
const NETWORK = "Could not reach the Node. Try again.";
const GENERIC = "The reply could not be sent.";

function failure(e: unknown): ReplyNote {
  const text = e instanceof ApiError ? (e.status === 409 ? CONFLICT : e.status === 0 ? NETWORK : GENERIC) : GENERIC;
  return { tone: "error", text };
}

// Answering approvals, shared by the inbox and the project screen: a ref gates a second press on the
// same row now, the state paints the lock; every answer ends in a fresh snapshot.
export function useReplies(client: Client | null, refetch: () => void, settled: ReadonlySet<string>) {
  const locked = useRef(new Set<string>());
  const [busy, setBusy] = useState<ReadonlySet<string>>(() => new Set());
  const [notes, setNotes] = useState<Record<string, ReplyNote>>({});

  const onReply = useCallback(
    async (permissionId: string, reply: Reply) => {
      if (!client || locked.current.has(permissionId)) return;
      locked.current.add(permissionId);
      setBusy(new Set(locked.current));
      setNotes(({ [permissionId]: _gone, ...rest }) => rest);
      let note: ReplyNote;
      try {
        const res = await client.reply(permissionId, reply);
        note = replyNote(res.state, res.reason);
      } catch (e) {
        note = failure(e);
      }
      setNotes((n) => ({ ...n, [permissionId]: note }));
      locked.current.delete(permissionId);
      setBusy(new Set(locked.current));
      refetch(); // the list is only true after a fresh snapshot, whatever the answer was
    },
    [client, refetch],
  );

  // a "sent" note goes once its command has ended; its outcome is then on the stream
  const shown = Object.entries(notes).filter(([id, n]) => !(n.text === SENT_TEXT && settled.has(id)));
  return { busy, onReply, shown };
}
