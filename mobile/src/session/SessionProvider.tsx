import { randomUUID } from "expo-crypto";
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";

import { ApiError, createClient, type Client } from "../api/client";
import { parseLink } from "../pairing/parseLink";
import { startPush, unregisterPush } from "../push/register";
import { clearSession, loadSession, saveSession, type Session } from "../store/secure";

export const SIGNED_OUT_NOTICE = "Your session ended. Pair this device again.";

// Fixed texts only: a pairing link carries the one-time code, so nothing derived from it is shown.
const PAIR_MESSAGES = {
  not_https: "Use the https link shown by your Tsukuru Node.",
  no_code: "That link has no pairing code.",
  invalid: "That is not a pairing link.",
  rejected: "The Node did not accept that link. Create a new one and try again.",
  network: "Could not reach the Node. Check the connection and try again.",
} as const;

export type SessionState =
  | { status: "loading" }
  | { status: "unpaired"; notice: string | null }
  | { status: "paired"; session: Session; client: Client };

export type PairResult = { ok: true } | { ok: false; message: string };

type Ctx = {
  state: SessionState;
  pair(link: string): Promise<PairResult>;
  // revoke this device (best effort), clear the store, back to pairing
  signOut(): Promise<void>;
  // the Node refused the credential: clear the store, back to pairing with the notice
  expire(): Promise<void>;
};

const SessionContext = createContext<Ctx | null>(null);

export function useSession(): Ctx {
  const ctx = useContext(SessionContext);
  if (!ctx) throw new Error("useSession needs a SessionProvider");
  return ctx;
}

export function SessionProvider({ children, fetchImpl }: { children: ReactNode; fetchImpl?: typeof fetch }) {
  const [state, setState] = useState<SessionState>({ status: "loading" });
  // the credential in force: a refusal reported by a client of an earlier session must not end this one
  const current = useRef<string | null>(null);

  const expireFor = useCallback(async (credential: string) => {
    if (current.current !== credential) return;
    current.current = null;
    await clearSession();
    setState({ status: "unpaired", notice: SIGNED_OUT_NOTICE });
  }, []);

  const connect = useCallback(
    (s: Session): SessionState => {
      current.current = s.credential;
      const client = createClient({
        base: s.base,
        getToken: () => s.credential,
        onUnauthorized: () => expireFor(s.credential),
        uuid: randomUUID,
        fetchImpl,
      });
      return { status: "paired", session: s, client };
    },
    [expireFor, fetchImpl],
  );

  useEffect(() => {
    let live = true;
    void loadSession().then((s) => {
      if (live) setState(s ? connect(s) : { status: "unpaired", notice: null });
    });
    return () => {
      live = false;
    };
  }, [connect]);

  // push follows the paired client: registered on pairing and on start, token changes included
  const client = state.status === "paired" ? state.client : null;
  useEffect(() => (client ? startPush(client) : undefined), [client]);

  const pair = useCallback(
    async (link: string): Promise<PairResult> => {
      const parsed = parseLink(link);
      if (!parsed.ok) return { ok: false, message: PAIR_MESSAGES[parsed.reason] };
      try {
        // the code goes in the exchange body and nowhere else; it is not kept past this call
        const anon = createClient({ base: parsed.base, getToken: () => null, onUnauthorized: () => {}, uuid: randomUUID, fetchImpl });
        const r = await anon.exchange(parsed.code);
        const s: Session = { credential: r.credential, base: parsed.base, deviceId: r.id };
        await saveSession(s);
        setState(connect(s));
        return { ok: true };
      } catch (e) {
        return { ok: false, message: e instanceof ApiError && e.status !== 0 ? PAIR_MESSAGES.rejected : PAIR_MESSAGES.network };
      }
    },
    [connect, fetchImpl],
  );

  const signOut = useCallback(async () => {
    if (state.status !== "paired") return;
    current.current = null;
    await unregisterPush(state.client);
    try {
      await state.client.revoke(state.session.deviceId);
    } catch {
      // the Node may be unreachable: this device still signs out
    }
    await clearSession();
    setState({ status: "unpaired", notice: null });
  }, [state]);

  const expire = useCallback(async () => {
    if (current.current) await expireFor(current.current);
  }, [expireFor]);

  const value = useMemo(() => ({ state, pair, signOut, expire }), [state, pair, signOut, expire]);
  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}
