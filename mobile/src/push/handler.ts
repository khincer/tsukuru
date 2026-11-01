import * as Notifications from "expo-notifications";
import { AppState } from "react-native";

// What a push means is decided from its `kind` alone. A path, URL or any other field in the payload
// is never followed: the payload is data from the network, not an instruction.
const isApprovals = (data: unknown) =>
  typeof data === "object" && data !== null && (data as { kind?: unknown }).kind === "approvals";

// Open in the foreground, the approvals inbox is already on screen, so its notification adds nothing.
// Anything else is left to the OS, which also covers a backgrounded app. No sound, no badge.
export function presentation(appState: string, data: unknown) {
  const show = !(appState === "active" && isApprovals(data));
  return { shouldShowBanner: show, shouldShowList: show, shouldPlaySound: false, shouldSetBadge: false };
}

export function routeFor(data: unknown): "/approvals" | "/" {
  return isApprovals(data) ? "/approvals" : "/";
}

export function installHandler(appState: () => string = () => AppState.currentState ?? "unknown"): void {
  Notifications.setNotificationHandler({
    handleNotification: async (n) => presentation(appState(), n.request.content.data),
  });
}
