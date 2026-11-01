import * as Notifications from "expo-notifications";
import { useRouter } from "expo-router";
import { useEffect } from "react";

import { routeFor } from "./handler";

// A tap opens the approvals inbox, whether it started the app (the last response, read once the
// device is paired) or arrived while the app was running. Nothing happens while unpaired.
export function useNotificationRouting(paired: boolean): void {
  const router = useRouter();
  useEffect(() => {
    if (!paired) return;
    const open = (r: Notifications.NotificationResponse) => {
      if (r.actionIdentifier !== Notifications.DEFAULT_ACTION_IDENTIFIER) return;
      router.push(routeFor(r.notification.request.content.data));
    };
    const last = Notifications.getLastNotificationResponse();
    if (last) {
      open(last);
      Notifications.clearLastNotificationResponse();
    }
    const sub = Notifications.addNotificationResponseReceivedListener(open);
    return () => sub.remove();
  }, [paired, router]);
}
