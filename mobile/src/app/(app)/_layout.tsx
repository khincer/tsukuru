import { Stack } from "expo-router";

import { InboxProvider } from "../../approvals/InboxProvider";

// Everything under (app) needs a paired session: the inbox owns the event stream and the snapshots.
export default function AppLayout() {
  return (
    <InboxProvider>
      <Stack screenOptions={{ headerShown: true }}>
        <Stack.Screen name="index" options={{ title: "Tsukuru" }} />
        <Stack.Screen name="approvals" options={{ title: "Approvals" }} />
        <Stack.Screen name="settings" options={{ title: "Settings" }} />
        <Stack.Screen name="projects/[id]/index" options={{ title: "Project" }} />
        <Stack.Screen name="projects/[id]/new" options={{ title: "New session" }} />
        <Stack.Screen name="sessions/index" options={{ title: "All sessions" }} />
        <Stack.Screen name="sessions/[id]" options={{ title: "Session" }} />
      </Stack>
    </InboxProvider>
  );
}
