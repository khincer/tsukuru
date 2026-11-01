import { createContext, useContext, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState, type ReactNode } from "react";

import type { Client } from "../api/client";
import type { components } from "../api/schema";
import { useSession } from "../session/SessionProvider";
import { coalesce } from "../state/coalesce";
import { initialState, isReset, needsApprovals, reducer } from "../state/reducer";
import { useEventStream, type Connection } from "../stream/useEventStream";
import type { StreamStatus } from "../stream/stream";

type Approval = components["schemas"]["Approval"];
type Session = components["schemas"]["Session"];
type Event = components["schemas"]["Event"];

// The four command states with no way out: once a command reaches one, its outcome is on the stream.
const TERMINAL = new Set(["SUCCEEDED", "FAILED", "CANCELLED", "REJECTED"]);

export type Inbox = {
  approvals: Approval[];
  sessions: Session[];
  // newest known status per session id: snapshots and live status events folded
  statuses: Readonly<Record<string, string>>;
  // false until the first approvals snapshot lands, so "empty" is never confused with "not yet"
  loaded: boolean;
  // the same for the sessions snapshot, which lands on its own
  sessionsLoaded: boolean;
  // the last sessions snapshot failed: the list says so instead of loading forever
  sessionsFailed: boolean;
  loadFailed: boolean;
  status: StreamStatus;
  // permission ids whose reply command has ended
  settled: ReadonlySet<string>;
  refetch(): void;
  retrySessions(): void;
};

const InboxContext = createContext<Inbox | null>(null);

export function useInbox(): Inbox {
  const ctx = useContext(InboxContext);
  if (!ctx) throw new Error("useInbox needs an InboxProvider");
  return ctx;
}

// Holds the folded event log and the snapshots for a paired session. The Node owns what is pending,
// so the list is never derived from events: an event that could change it refetches the snapshot.
export function InboxProvider({ children }: { children: ReactNode }) {
  const { state, expire } = useSession();
  if (state.status !== "paired") return null;
  // keyed on the credential: a different session starts from an empty log
  return (
    <Live key={state.session.credential} base={state.session.base} token={state.session.credential} client={state.client} expire={expire}>
      {children}
    </Live>
  );
}

function Live(p: { base: string; token: string; client: Client; expire(): Promise<void>; children: ReactNode }) {
  const { base, token, client, expire } = p;
  const [log, dispatch] = useReducer(reducer, initialState);
  const [epoch, setEpoch] = useState(0);
  const [loaded, setLoaded] = useState(false);
  const [sessionsLoaded, setSessionsLoaded] = useState(false);
  const [sessionsFailed, setSessionsFailed] = useState(false);
  const [loadFailed, setLoadFailed] = useState(false);
  const [settled, setSettled] = useState<ReadonlySet<string>>(() => new Set());

  // read when a request is SENT, never when it lands: a snapshot behind that point is a reset log
  const lastSeq = useRef(0);
  const known = useRef<Session[]>([]);
  useLayoutEffect(() => {
    lastSeq.current = log.lastSeq;
    known.current = log.sessions;
  });

  const loaders = useMemo(() => {
    const resetAll = () => {
      dispatch({ type: "reset" });
      setLoaded(false);
      setSessionsLoaded(false);
      setEpoch((e) => e + 1); // the stream resumes from its last seq, so only a new epoch reopens it at 0
    };
    const approvals = coalesce(async () => {
      const at = lastSeq.current;
      try {
        const res = await client.approvals();
        if (isReset(res.as_of_seq, at)) return resetAll();
        dispatch({ type: "approvals", res });
        setLoaded(true);
        setLoadFailed(false);
      } catch {
        setLoadFailed(true); // a 401 already went to the session through the client
      }
    });
    const sessions = coalesce(async () => {
      const at = lastSeq.current;
      try {
        const res = await client.sessions();
        if (isReset(res.as_of_seq, at)) return resetAll();
        dispatch({ type: "sessions", res });
        setSessionsLoaded(true);
        setSessionsFailed(false);
      } catch {
        // group headings fall back to the session id; the approvals themselves are unaffected
        setSessionsFailed(true);
      }
    });
    return { approvals, sessions, refetch: () => void approvals(), retrySessions: () => void sessions() };
  }, [client]);

  useEffect(() => {
    void loaders.approvals();
    void loaders.sessions();
  }, [loaders, epoch]);

  const conn: Connection = { base, token, probe: (from) => client.probe(from), onUnauthorized: () => void expire() };
  const status = useEventStream(
    conn,
    epoch,
    (e: Event) => {
      dispatch({ type: "events", events: [e] });
      if (needsApprovals(e)) void loaders.approvals();
      if (e.session_id && !known.current.some((s) => s.id === e.session_id)) void loaders.sessions();
      if (e.type === "command.transitioned" && TERMINAL.has(e.payload.state)) {
        setSettled((s) => new Set(s).add(e.payload.permission_id));
      }
    },
    () => {
      dispatch({ type: "reset" });
      setLoaded(false);
      setSessionsLoaded(false);
      void loaders.approvals();
      void loaders.sessions();
    },
  );

  const statuses = useMemo(
    () => Object.fromEntries(Object.entries(log.status).map(([id, st]) => [id, st.value])),
    [log.status],
  );
  const value = useMemo<Inbox>(
    () => ({
      approvals: log.approvals,
      sessions: log.sessions,
      statuses,
      loaded,
      sessionsLoaded,
      sessionsFailed,
      loadFailed,
      status,
      settled,
      refetch: loaders.refetch,
      retrySessions: loaders.retrySessions,
    }),
    [log.approvals, log.sessions, statuses, loaded, sessionsLoaded, sessionsFailed, loadFailed, status, settled, loaders],
  );
  return <InboxContext.Provider value={value}>{p.children}</InboxContext.Provider>;
}
