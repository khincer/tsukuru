import { useCallback, useMemo, useRef, useState } from "react";
import { FlatList, Pressable, StyleSheet, Text, View } from "react-native";

import { ApiError, type Reply } from "../../api/client";
import type { components } from "../../api/schema";
import { ApprovalCard } from "../../approvals/ApprovalCard";
import { replyNote, SENT_TEXT, type ReplyNote } from "../../approvals/describeApproval";
import { useInbox } from "../../approvals/InboxProvider";
import { useSession } from "../../session/SessionProvider";

type Approval = components["schemas"]["Approval"];

// Fixed texts only: nothing the Node or the provider wrote is shown as a failure reason.
const CONFLICT = "This request changed before your answer arrived. The list was refreshed.";
const NETWORK = "Could not reach the Node. Try again.";
const GENERIC = "The reply could not be sent.";

function failure(e: unknown): ReplyNote {
  const text = e instanceof ApiError ? (e.status === 409 ? CONFLICT : e.status === 0 ? NETWORK : GENERIC) : GENERIC;
  return { tone: "error", text };
}

type Row =
  | { kind: "header"; key: string; title: string; directory: string | null }
  | { kind: "card"; key: string; approval: Approval };

export default function Approvals() {
  const { state } = useSession();
  const { approvals, sessions, loaded, loadFailed, settled, refetch } = useInbox();
  const client = state.status === "paired" ? state.client : null;

  // the rows being answered: a ref gates a second press now, the state paints the lock
  const locked = useRef(new Set<string>());
  const [busy, setBusy] = useState<ReadonlySet<string>>(() => new Set());
  const [notes, setNotes] = useState<Record<string, ReplyNote>>({});

  const onReply = useCallback(
    async (permissionId: string, reply: Reply) => {
      if (!client || locked.current.has(permissionId)) return;
      locked.current.add(permissionId);
      setBusy(new Set(locked.current));
      setNotes(({ [permissionId]: _gone, ...rest }) => rest);
      let note: ReplyNote;
      try {
        const res = await client.reply(permissionId, reply);
        note = replyNote(res.state, res.reason);
      } catch (e) {
        note = failure(e);
      }
      setNotes((n) => ({ ...n, [permissionId]: note }));
      locked.current.delete(permissionId);
      setBusy(new Set(locked.current));
      refetch(); // the list is only true after a fresh snapshot, whatever the answer was
    },
    [client, refetch],
  );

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

  const shown = Object.entries(notes).filter(([id, n]) => !(n.text === SENT_TEXT && settled.has(id)));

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
