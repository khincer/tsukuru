import * as SecureStore from "expo-secure-store";

import { clearSession, loadSession, saveSession } from "./secure";

// In-memory stand-in for the keychain; records the options every write used.
const mockMem = new Map<string, string>();
const mockWrites: { key: string; opts: unknown }[] = [];
jest.mock("expo-secure-store", () => ({
  WHEN_UNLOCKED_THIS_DEVICE_ONLY: "THIS_DEVICE_ONLY",
  setItemAsync: jest.fn(async (k: string, v: string, opts: unknown) => {
    mockMem.set(k, v);
    mockWrites.push({ key: k, opts });
  }),
  getItemAsync: jest.fn(async (k: string) => mockMem.get(k) ?? null),
  deleteItemAsync: jest.fn(async (k: string) => void mockMem.delete(k)),
}));

const session = { credential: "cred-sentinel", base: "https://node.example", deviceId: "dev-1" };

beforeEach(() => {
  mockMem.clear();
  mockWrites.length = 0;
});

describe("secure store", () => {
  it("round-trips the credential, the base URL and the device id", async () => {
    await saveSession(session);
    expect([...mockMem.keys()].sort()).toEqual(["base", "credential", "deviceId"]);
    expect(await loadSession()).toEqual(session);
  });

  it("keeps every item on this device only", async () => {
    await saveSession(session);
    expect(mockWrites).toHaveLength(3);
    for (const w of mockWrites) expect(w.opts).toEqual({ keychainAccessible: "THIS_DEVICE_ONLY" });
  });

  it("loads null when nothing, or only part of a session, is stored", async () => {
    expect(await loadSession()).toBeNull();
    mockMem.set("credential", "x");
    expect(await loadSession()).toBeNull();
  });

  it("clear deletes all three keys", async () => {
    await saveSession(session);
    await clearSession();
    expect(mockMem.size).toBe(0);
    expect(SecureStore.deleteItemAsync).toHaveBeenCalledTimes(3);
  });
});
