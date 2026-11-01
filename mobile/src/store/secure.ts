import * as SecureStore from "expo-secure-store";

// The only place the credential, its id and the Node base URL touch storage.
// Keychain/Keystore only, and never synced or restored onto another device.
export type Session = { credential: string; base: string; deviceId: string };

const KEYS = ["credential", "base", "deviceId"] as const;
const OPTS = { keychainAccessible: SecureStore.WHEN_UNLOCKED_THIS_DEVICE_ONLY };

export async function saveSession(s: Session): Promise<void> {
  for (const k of KEYS) await SecureStore.setItemAsync(k, s[k], OPTS);
}

// null unless all three items are present: a half-written session is no session.
export async function loadSession(): Promise<Session | null> {
  const [credential, base, deviceId] = await Promise.all(KEYS.map((k) => SecureStore.getItemAsync(k, OPTS)));
  return credential && base && deviceId ? { credential, base, deviceId } : null;
}

export async function clearSession(): Promise<void> {
  await Promise.all(KEYS.map((k) => SecureStore.deleteItemAsync(k, OPTS)));
}
