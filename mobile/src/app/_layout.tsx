import { Stack } from "expo-router";
import { useEffect } from "react";

import { installHandler } from "../push/handler";
import { useNotificationRouting } from "../push/useNotificationRouting";
import { SessionProvider, useSession } from "../session/SessionProvider";

// The session gate: a screen is reachable only in its own state, and a refused credential flips
// the guards, which sends the user back to pairing.
function Gate() {
  const { state } = useSession();
  const paired = state.status === "paired";
  useNotificationRouting(paired);
  if (state.status === "loading") return null;
  return (
    <Stack screenOptions={{ headerShown: false }}>
      <Stack.Protected guard={paired}>
        <Stack.Screen name="index" />
        <Stack.Screen name="(app)" />
      </Stack.Protected>
      <Stack.Protected guard={!paired}>
        <Stack.Screen name="pair" />
      </Stack.Protected>
    </Stack>
  );
}

export default function RootLayout() {
  useEffect(() => installHandler(), []);
  return (
    <SessionProvider>
      <Gate />
    </SessionProvider>
  );
}
