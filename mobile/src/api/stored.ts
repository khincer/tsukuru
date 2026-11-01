import { randomUUID } from "expo-crypto";

import { createClient, type Client } from "./client";
import { clearSession, loadSession } from "../store/secure";

// The client for the paired device: base URL and credential come from the secure store,
// and a refused credential wipes it. null when this device is not paired.
export async function createStoredClient(): Promise<Client | null> {
  const s = await loadSession();
  if (!s) return null;
  return createClient({
    base: s.base,
    getToken: () => s.credential,
    onUnauthorized: clearSession,
    uuid: randomUUID,
  });
}
