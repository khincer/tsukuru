import { act, renderHook, waitFor } from "@testing-library/react-native";
import type { ReactNode } from "react";

import { SessionProvider, SIGNED_OUT_NOTICE, useSession } from "./SessionProvider";

const mockMem = new Map<string, string>();
jest.mock("expo-secure-store", () => ({
  WHEN_UNLOCKED_THIS_DEVICE_ONLY: "THIS_DEVICE_ONLY",
  setItemAsync: jest.fn(async (k: string, v: string) => void mockMem.set(k, v)),
  getItemAsync: jest.fn(async (k: string) => mockMem.get(k) ?? null),
  deleteItemAsync: jest.fn(async (k: string) => void mockMem.delete(k)),
}));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));
const mockUnregister = jest.fn(async (_c: unknown) => {});
jest.mock("../push/register", () => ({ startPush: () => () => {}, unregisterPush: (c: unknown) => mockUnregister(c) }));

const CODE = "SENTINEL-CODE-42";
const CRED = "tok-SECRET_123";
const LINK = `https://node.example/#code=${CODE}`;

type Call = { url: string; init: RequestInit };
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });

function setup(reply: (c: Call) => Response | Promise<Response> = () => json(200, {})) {
  const calls: Call[] = [];
  const fetchImpl = jest.fn(async (url: string, init: RequestInit) => {
    const c = { url, init };
    calls.push(c);
    return reply(c);
  }) as unknown as typeof fetch;
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SessionProvider fetchImpl={fetchImpl}>{children}</SessionProvider>
  );
  return { calls, wrapper };
}

const paired = () => {
  mockMem.set("credential", CRED);
  mockMem.set("base", "https://node.example");
  mockMem.set("deviceId", "dev-1");
};

beforeEach(() => mockMem.clear());

it("settles to unpaired when nothing is stored, and paired when a session is", async () => {
  const a = setup();
  const un = await renderHook(() => useSession(), { wrapper: a.wrapper });
  await waitFor(() => expect(un.result.current.state).toEqual({ status: "unpaired", notice: null }));

  paired();
  const b = setup();
  const pd = await renderHook(() => useSession(), { wrapper: b.wrapper });
  await waitFor(() => expect(pd.result.current.state.status).toBe("paired"));
});

describe("pair", () => {
  it("exchanges the code in the body only, stores the credential, and keeps no trace of the code", async () => {
    const { calls, wrapper } = setup(() => json(200, { id: "dev-9", name: "Phone", credential: CRED }));
    const { result } = await renderHook(() => useSession(), { wrapper });
    await waitFor(() => expect(result.current.state.status).toBe("unpaired"));

    let out: unknown;
    await act(async () => {
      out = await result.current.pair(LINK);
    });
    expect(out).toEqual({ ok: true });
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe("https://node.example/api/v1/auth/exchange");
    expect(calls[0].init.method).toBe("POST");
    expect(JSON.parse(calls[0].init.body as string)).toEqual({ code: CODE });
    expect((calls[0].init.headers as Record<string, string>).Authorization).toBeUndefined();
    expect(Object.fromEntries(mockMem)).toEqual({ credential: CRED, base: "https://node.example", deviceId: "dev-9" });
    expect(JSON.stringify([...mockMem.values(), calls[0].url, result.current.state.status])).not.toContain(CODE);
    expect(JSON.stringify(result.current.state, (k, v) => (k === "client" ? undefined : v))).not.toContain(CODE);
    expect(result.current.state.status).toBe("paired");
  });

  it("rejects a malformed link with a fixed message and no request", async () => {
    const { calls, wrapper } = setup();
    const { result } = await renderHook(() => useSession(), { wrapper });
    await waitFor(() => expect(result.current.state.status).toBe("unpaired"));
    const bad = `http://node.example/#code=${CODE}`;
    let out: { ok: boolean; message?: string } | undefined;
    await act(async () => {
      out = await result.current.pair(bad);
    });
    expect(out?.ok).toBe(false);
    expect(out?.message).toBeTruthy();
    expect(out?.message).not.toContain(CODE);
    expect(out?.message).not.toContain("node.example");
    expect(calls).toHaveLength(0);
    expect(mockMem.size).toBe(0);
  });

  it("maps a refused or unreachable exchange to a fixed message, storing nothing", async () => {
    for (const reply of [
      () => json(400, { error: { code: "invalid_code", message: `bad ${CODE}` } }),
      () => Promise.reject(new TypeError(`offline ${CODE}`)),
    ]) {
      const { wrapper } = setup(reply);
      const { result } = await renderHook(() => useSession(), { wrapper });
      await waitFor(() => expect(result.current.state.status).toBe("unpaired"));
      let out: { ok: boolean; message?: string } | undefined;
      await act(async () => {
        out = await result.current.pair(LINK);
      });
      expect(out?.ok).toBe(false);
      expect(out?.message).toBeTruthy();
      expect(out?.message).not.toContain(CODE);
      expect(mockMem.size).toBe(0);
      expect(result.current.state.status).toBe("unpaired");
    }
  });
});

it("a 401 on an authenticated call clears the store and returns to pairing with the fixed notice", async () => {
  paired();
  const { wrapper } = setup(() => json(401, { error: { code: "unauthorized", message: "no" } }));
  const { result } = await renderHook(() => useSession(), { wrapper });
  await waitFor(() => expect(result.current.state.status).toBe("paired"));
  const st = result.current.state;
  if (st.status !== "paired") throw new Error("not paired");

  await act(async () => {
    await st.client.sessions().catch(() => {});
  });
  expect(result.current.state).toEqual({ status: "unpaired", notice: SIGNED_OUT_NOTICE });
  expect(mockMem.size).toBe(0);
});

describe("signOut", () => {
  it("revokes this device with its credential, clears the store and shows pairing without a notice", async () => {
    paired();
    const { calls, wrapper } = setup(() => new Response(null, { status: 204 }));
    const { result } = await renderHook(() => useSession(), { wrapper });
    await waitFor(() => expect(result.current.state.status).toBe("paired"));
    await act(async () => result.current.signOut());
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe("https://node.example/api/v1/auth/devices/dev-1");
    expect(calls[0].init.method).toBe("DELETE");
    expect((calls[0].init.headers as Record<string, string>).Authorization).toBe(`Bearer ${CRED}`);
    expect(mockMem.size).toBe(0);
    expect(result.current.state).toEqual({ status: "unpaired", notice: null });
  });

  it("drops the push token before it revokes the device", async () => {
    paired();
    const order: string[] = [];
    mockUnregister.mockImplementationOnce(async () => void order.push("unregister"));
    const { wrapper } = setup(() => (order.push("revoke"), new Response(null, { status: 204 })));
    const { result } = await renderHook(() => useSession(), { wrapper });
    await waitFor(() => expect(result.current.state.status).toBe("paired"));
    await act(async () => result.current.signOut());
    expect(order).toEqual(["unregister", "revoke"]);
  });

  it("swallows a failed revoke and still clears the store", async () => {
    paired();
    const { calls, wrapper } = setup(() => Promise.reject(new TypeError("offline")));
    const { result } = await renderHook(() => useSession(), { wrapper });
    await waitFor(() => expect(result.current.state.status).toBe("paired"));
    await act(async () => result.current.signOut());
    expect(calls).toHaveLength(1);
    expect(mockMem.size).toBe(0);
    expect(result.current.state).toEqual({ status: "unpaired", notice: null });
  });
});
