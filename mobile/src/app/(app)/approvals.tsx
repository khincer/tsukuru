import { useCallback, useMemo } from "react";
import { FlatList, Pressable, StyleSheet, Text, View } from "react-native";

import type { components } from "../../api/schema";
import { ApprovalCard } from "../../approvals/ApprovalCard";
import { useInbox } from "../../approvals/InboxProvider";
import { useReplies } from "../../approvals/useReplies";
import { useSession } from "../../session/SessionProvider";

type Approval = components["schemas"]["Approval"];
const OTHER = "Other folders";

type Row =
  | { kind: "group"; key: string; title: string }
  | { kind: "header"; key: string; title: string; directory: string | null }
  | { kind: "card"; key: string; approval: Approval };

export default function Approvals() {
  const { state } = useSession();
  const { approvals, sessions, projects, loaded, loadFailed, settled, refetch } = useInbox();
  const client = state.status === "paired" ? state.client : null;

  const { busy, onReply, shown } = useReplies(client, refetch, settled);

  // One group per held project with a pending approval, in the Node's project order, then "Other
  // folders" for Approval.project null or a project this device does not hold: no approval is ever
  // left without a card. Inside a group, one heading per session (its id while it is not loaded).
  const rows = useMemo(() => {
    const held = new Set(projects.map((p) => p.id));
    const groups = new Map<string, Approval[]>();
    for (const a of approvals) {
      const g = a.project !== null && held.has(a.project) ? a.project : OTHER;
      groups.set(g, [...(groups.get(g) ?? []), a]);
    }
    const order = [...projects.map((p) => [p.id, p.name] as const), [OTHER, OTHER] as const];
    const out: Row[] = [];
    for (const [gid, title] of order) {
      const asks = groups.get(gid);
      if (!asks) continue;
      out.push({ kind: "group", key: `g:${gid}`, title });
      const bySession = new Map<string, Approval[]>();
      for (const a of asks) bySession.set(a.session_id, [...(bySession.get(a.session_id) ?? []), a]);
      for (const [sid, group] of bySession) {
        const s = sessions.find((x) => x.id === sid);
        out.push({ kind: "header", key: `h:${gid}:${sid}`, title: s?.title || sid, directory: s?.directory ?? null });
        for (const approval of group) out.push({ kind: "card", key: approval.permission_id, approval });
      }
    }
    return out;
  }, [approvals, sessions, projects]);

  const renderItem = useCallback(
    ({ item }: { item: Row }) =>
      item.kind === "group" ? (
        <View style={styles.group} testID="project-group">
          <Text accessibilityRole="header" style={styles.groupTitle}>
            {item.title}
          </Text>
        </View>
      ) : item.kind === "header" ? (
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
  group: { paddingHorizontal: 16, paddingTop: 24 },
  groupTitle: { fontSize: 18, fontWeight: "700" },
  header: { paddingHorizontal: 16, paddingTop: 16, paddingBottom: 8 },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
  note: { paddingHorizontal: 16, paddingVertical: 6 },
  status: { padding: 16 },
});
