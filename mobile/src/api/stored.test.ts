import { createStoredClient } from "./stored";

const mockMem = new Map<string, string>();
jest.mock("expo-secure-store", () => ({
  WHEN_UNLOCKED_THIS_DEVICE_ONLY: "THIS_DEVICE_ONLY",
  setItemAsync: jest.fn(async (k: string, v: string) => void mockMem.set(k, v)),
  getItemAsync: jest.fn(async (k: string) => mockMem.get(k) ?? null),
  deleteItemAsync: jest.fn(async (k: string) => void mockMem.delete(k)),
}));
jest.mock("expo-crypto", () => ({ randomUUID: () => "crypto-uuid" }));

const T = "tok-SECRET_123";
beforeEach(() => {
  mockMem.clear();
  for (const [k, v] of Object.entries({ credential: T, base: "https://node.example", deviceId: "d1" })) mockMem.set(k, v);
});

describe("stored client", () => {
  it("is null without a session", async () => {
    mockMem.clear();
    expect(await createStoredClient()).toBeNull();
  });

  it("uses the stored base and credential, and expo-crypto for the Idempotency-Key", async () => {
    const seen: { url: string; headers: Headers }[] = [];
    globalThis.fetch = (async (url: string, init: RequestInit) => {
      seen.push({ url, headers: new Headers(init.headers) });
      return new Response(null, { status: 204 });
    }) as unknown as typeof fetch;
    const client = await createStoredClient();
    await client!.abort("s1");
    expect(seen[0].url).toBe("https://node.example/api/v1/sessions/s1/abort");
    expect(seen[0].headers.get("Authorization")).toBe(`Bearer ${T}`);
    expect(seen[0].headers.get("Idempotency-Key")).toBe("crypto-uuid");
  });

  it("clears every stored item when the Node answers 401", async () => {
    globalThis.fetch = (async () => new Response(null, { status: 401 })) as unknown as typeof fetch;
    const client = await createStoredClient();
    await expect(client!.sessions()).rejects.toMatchObject({ status: 401 });
    expect(mockMem.size).toBe(0);
  });
});
