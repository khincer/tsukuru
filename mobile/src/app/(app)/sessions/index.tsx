import { Link } from "expo-router";
import { memo, useMemo } from "react";
import { FlatList, Pressable, StyleSheet, Text, View } from "react-native";

import type { components } from "../../../api/schema";
import { useInbox } from "../../../approvals/InboxProvider";
import { StatusBadge } from "../../../sessions/StatusBadge";

type Session = components["schemas"]["Session"];

const Row = memo(function Row(p: { session: Session; status: string; pending: number }) {
  const { session, status, pending } = p;
  return (
    <Link href={{ pathname: "/sessions/[id]", params: { id: session.id } }} style={styles.row}>
      <View>
        <Text style={styles.title}>{session.title || session.id}</Text>
        <Text style={styles.small}>{session.directory}</Text>
        <StatusBadge status={status} />
        <Text style={styles.small}>{`${pending} pending`}</Text>
      </View>
    </Link>
  );
});

export default function Sessions() {
  const { sessions, statuses, approvals, sessionsLoaded, sessionsFailed, retrySessions } = useInbox();
  const pending = useMemo(() => {
    const counts: Record<string, number> = {};
    for (const a of approvals) counts[a.session_id] = (counts[a.session_id] ?? 0) + 1;
    return counts;
  }, [approvals]);

  return (
    <FlatList
      data={sessions}
      keyExtractor={(s) => s.id}
      renderItem={({ item }) => <Row session={item} status={statuses[item.id] ?? item.status} pending={pending[item.id] ?? 0} />}
      ListEmptyComponent={
        sessionsFailed ? (
          <View style={styles.status}>
            <Text>Could not load the sessions.</Text>
            <Pressable accessibilityRole="button" onPress={() => retrySessions()}>
              <Text style={styles.title}>Retry</Text>
            </Pressable>
          </View>
        ) : (
          <Text style={styles.status}>{sessionsLoaded ? "No sessions yet." : "Loading sessions..."}</Text>
        )
      }
    />
  );
}

const styles = StyleSheet.create({
  row: { padding: 16 },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
  status: { padding: 16 },
});
