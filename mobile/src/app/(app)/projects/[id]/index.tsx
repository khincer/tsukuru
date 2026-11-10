import { Link, useLocalSearchParams } from "expo-router";
import { memo, useMemo } from "react";
import { FlatList, StyleSheet, Text, View } from "react-native";

import type { components } from "../../../../api/schema";
import { ApprovalCard } from "../../../../approvals/ApprovalCard";
import { useInbox } from "../../../../approvals/InboxProvider";
import { useReplies } from "../../../../approvals/useReplies";
import { age, plural, providerLabel, statusOf, subfolder, viewOf } from "../../../../projects/model";
import { RepoSummary } from "../../../../projects/RepoSummary";
import { useSession } from "../../../../session/SessionProvider";
import { StatusBadge } from "../../../../sessions/StatusBadge";

type Session = components["schemas"]["Session"];

const SessionRow = memo(function SessionRow(p: { session: Session; root: string; status: string }) {
  const { session, root, status } = p;
  const where = subfolder(session.directory, root);
  const when = age(session.updated);
  return (
    <Link href={{ pathname: "/sessions/[id]", params: { id: session.id } }} style={styles.row} testID="session-row">
      <View>
        <Text style={styles.title}>{session.title || session.id}</Text>
        <Text style={styles.small}>{where || "Project folder"}</Text>
        <Text style={styles.small}>{providerLabel(session.provider)}</Text>
        <StatusBadge status={status} />
        {when ? <Text style={styles.small}>{when}</Text> : null}
      </View>
    </Link>
  );
});

// One project: what waits for the operator first, then its sessions of every provider, then the
// repository (design.md §9, collapsed in §20 order). Membership is Session.project / Approval.project.
export default function ProjectScreen() {
  const { id } = useLocalSearchParams<{ id: string }>();
  const { state } = useSession();
  const { projects, projectsLoaded, sessions, statuses, approvals, settled, refetch } = useInbox();
  const client = state.status === "paired" ? state.client : null;
  const { busy, onReply, shown } = useReplies(client, refetch, settled);
  const project = projects.find((p) => p.id === id);
  const view = useMemo(() => (project ? viewOf(project, sessions, statuses, approvals) : null), [project, sessions, statuses, approvals]);

  if (!client) return null;
  if (!view) return <Text style={styles.pad}>{projectsLoaded ? "Project not found." : "Loading project..."}</Text>;
  const waitingSessions = new Set(view.approvals.map((a) => a.session_id)).size;
  const mine = new Set(view.approvals.map((a) => a.permission_id));
  const notes = shown.filter(([pid]) => mine.has(pid));

  return (
    <FlatList
      data={view.sessions}
      keyExtractor={(s) => s.id}
      renderItem={({ item }) => <SessionRow session={item} root={view.project.path} status={statusOf(item, statuses)} />}
      ListHeaderComponent={
        <View>
          <View style={styles.pad}>
            <Text accessibilityRole="header" style={styles.heading}>
              {view.project.name}
            </Text>
            <Text style={styles.small}>{view.project.path}</Text>
            <Text>{`${plural(view.sessions.length, "session", "sessions")} · ${waitingSessions} waiting · ${view.working} working`}</Text>
            <Link href={{ pathname: "/projects/[id]/new", params: { id: view.project.id } }} style={styles.action}>
              <Text style={styles.title}>New session</Text>
            </Link>
          </View>
          {notes.map(([pid, n]) => (
            <View key={pid} style={styles.note} accessibilityRole={n.tone === "error" ? "alert" : undefined}>
              <Text>{n.text}</Text>
            </View>
          ))}
          {view.approvals.map((a) => (
            <ApprovalCard key={a.permission_id} approval={a} busy={busy.has(a.permission_id)} onReply={onReply} />
          ))}
          <Text accessibilityRole="header" style={[styles.title, styles.section]}>
            Sessions
          </Text>
        </View>
      }
      ListEmptyComponent={<Text style={styles.pad}>No sessions in this project yet.</Text>}
      ListFooterComponent={<RepoSummary client={client} projectId={view.project.id} />}
    />
  );
}

const styles = StyleSheet.create({
  pad: { padding: 16, gap: 4 },
  heading: { fontSize: 22, fontWeight: "700" },
  section: { paddingHorizontal: 16, paddingTop: 8 },
  action: { paddingVertical: 8 },
  note: { paddingHorizontal: 16, paddingVertical: 6 },
  row: { padding: 16 },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
});
