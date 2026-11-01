import { Stack } from "expo-router";

import { InboxProvider } from "../../approvals/InboxProvider";

// Everything under (app) needs a paired session: the inbox owns the event stream and the snapshots.
export default function AppLayout() {
  return (
    <InboxProvider>
      <Stack screenOptions={{ headerShown: true }}>
        <Stack.Screen name="approvals" options={{ title: "Approvals" }} />
      </Stack>
    </InboxProvider>
  );
}
