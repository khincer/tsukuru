import Constants from "expo-constants";
import * as Device from "expo-device";
import * as Notifications from "expo-notifications";
import { Platform } from "react-native";

import type { Client } from "../api/client";

type PushClient = Pick<Client, "putPushToken" | "deletePushToken">;

// Push is optional everywhere here: it is off without an EAS project id and off a real device, and
// every failure is swallowed, so the rest of the app never depends on it. The Expo token is sent
// only in the PUT body; nothing here logs or renders it.
function projectId(): string | null {
  const id = Constants.expoConfig?.extra?.eas?.projectId;
  return typeof id === "string" && id !== "" ? id : null;
}

const enabled = () => Device.isDevice && projectId() !== null;

export async function registerPush(client: PushClient): Promise<void> {
  try {
    const id = projectId();
    if (!Device.isDevice || id === null) return;
    let perm = await Notifications.getPermissionsAsync();
    if (!perm.granted) perm = await Notifications.requestPermissionsAsync();
    if (!perm.granted) return;
    if (Platform.OS === "android") {
      await Notifications.setNotificationChannelAsync("approvals", {
        name: "Approvals",
        importance: Notifications.AndroidImportance.HIGH,
      });
    }
    const token = await Notifications.getExpoPushTokenAsync({ projectId: id });
    await client.putPushToken(token.data);
  } catch {
    // no permission, no network, no native module: the app works without push
  }
}

// Registers now and again when the device token rotates; the returned function stops listening.
export function startPush(client: PushClient): () => void {
  void registerPush(client);
  if (!enabled()) return () => {};
  const sub = Notifications.addPushTokenListener(() => void registerPush(client));
  return () => sub.remove();
}

// Best effort, before the device is revoked: sign-out must complete whatever happens here.
export async function unregisterPush(client: PushClient): Promise<void> {
  if (!enabled()) return;
  try {
    await client.deletePushToken();
  } catch {
    // the Node may be unreachable; revoking the device removes the token on its side
  }
}
