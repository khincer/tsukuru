import { useCallback, useMemo } from "react";
import { FlatList, Pressable, StyleSheet, Text, View } from "react-native";

import type { components } from "../../api/schema";
import { ApprovalCard } from "../../approvals/ApprovalCard";
import { useInbox } from "../../approvals/InboxProvider";
import { useReplies } from "../../approvals/useReplies";
import { useSession } from "../../session/SessionProvider";

type Approval = components["schemas"]["Approval"];
type Row =
  | { kind: "header"; key: string; title: string; directory: string | null }
  | { kind: "card"; key: string; approval: Approval };

export default function Approvals() {
  const { state } = useSession();
  const { approvals, sessions, loaded, loadFailed, settled, refetch } = useInbox();
  const client = state.status === "paired" ? state.client : null;

  const { busy, onReply, shown } = useReplies(client, refetch, settled);

  const rows = useMemo(() => {
    const bySession = new Map<string, Approval[]>();
    for (const a of approvals) bySession.set(a.session_id, [...(bySession.get(a.session_id) ?? []), a]);
    const out: Row[] = [];
    for (const [sid, group] of bySession) {
      const s = sessions.find((x) => x.id === sid);
      out.push({ kind: "header", key: `h:${sid}`, title: s?.title || sid, directory: s?.directory ?? null });
      for (const approval of group) out.push({ kind: "card", key: approval.permission_id, approval });
    }
    return out;
  }, [approvals, sessions]);

  const renderItem = useCallback(
    ({ item }: { item: Row }) =>
      item.kind === "header" ? (
        <View style={styles.header}>
          <Text style={styles.title}>{item.title}</Text>
          {item.directory ? <Text style={styles.small}>{item.directory}</Text> : null}
        </View>
      ) : (
        <ApprovalCard approval={item.approval} busy={busy.has(item.key)} onReply={onReply} />
      ),
    [busy, onReply],
  );

  return (
    <FlatList
      data={rows}
      keyExtractor={(row) => row.key}
      renderItem={renderItem}
      ListHeaderComponent={
        <View>
          {loadFailed && loaded ? <Text style={styles.status}>Could not refresh approvals.</Text> : null}
          {shown.map(([id, n]) => (
            <View key={id} style={styles.note} accessibilityRole={n.tone === "error" ? "alert" : undefined}>
              <Text style={styles.small}>{id}</Text>
              <Text>{n.text}</Text>
            </View>
          ))}
        </View>
      }
      ListEmptyComponent={
        <View>
          <Text style={styles.status}>
            {loaded ? "No approvals are waiting." : loadFailed ? "Could not load approvals." : "Loading approvals..."}
          </Text>
          {loadFailed ? (
            <Pressable accessibilityRole="button" onPress={refetch}>
              <Text style={styles.status}>Retry</Text>
            </Pressable>
          ) : null}
        </View>
      }
    />
  );
}

const styles = StyleSheet.create({
  header: { paddingHorizontal: 16, paddingTop: 16, paddingBottom: 8 },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
  note: { paddingHorizontal: 16, paddingVertical: 6 },
  status: { padding: 16 },
});
