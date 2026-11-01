import { useLocalSearchParams } from "expo-router";
import { ScrollView, StyleSheet, Text, View } from "react-native";

import { useInbox } from "../../../approvals/InboxProvider";
import { useSession } from "../../../session/SessionProvider";
import { AbortButton } from "../../../sessions/AbortButton";
import { PromptBox } from "../../../sessions/PromptBox";
import { StatusBadge } from "../../../sessions/StatusBadge";

export default function SessionScreen() {
  const { id } = useLocalSearchParams<{ id: string }>();
  const { state } = useSession();
  const { sessions, statuses, sessionsLoaded } = useInbox();
  const session = sessions.find((s) => s.id === id);
  if (state.status !== "paired") return null;
  if (!session) return <Text style={styles.pad}>{sessionsLoaded ? "Session not found." : "Loading session..."}</Text>;
  return (
    <ScrollView>
      <View style={styles.pad}>
        <Text style={styles.title}>{session.title || session.id}</Text>
        <Text style={styles.small}>{session.directory}</Text>
        <StatusBadge status={statuses[session.id] ?? session.status} />
      </View>
      <PromptBox client={state.client} sessionId={session.id} />
      <AbortButton client={state.client} sessionId={session.id} />
    </ScrollView>
  );
}

const styles = StyleSheet.create({
  pad: { padding: 16 },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
});
