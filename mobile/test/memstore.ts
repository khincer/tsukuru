// An in-memory stand-in for expo-secure-store: jest.mock("expo-secure-store", () => require("<path>/test/memstore")).
export const mem = new Map<string, string>();
export const WHEN_UNLOCKED_THIS_DEVICE_ONLY = "THIS_DEVICE_ONLY";
export const setItemAsync = async (k: string, v: string) => void mem.set(k, v);
export const getItemAsync = async (k: string) => mem.get(k) ?? null;
export const deleteItemAsync = async (k: string) => void mem.delete(k);
export const pairedSession = () => {
  mem.set("credential", "tok-SECRET_123");
  mem.set("base", "https://node.example");
  mem.set("deviceId", "dev-1");
};
