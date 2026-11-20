import { Link, useLocalSearchParams, useRouter } from "expo-router";
import { useMemo, useState } from "react";
import { Pressable, ScrollView, StyleSheet, Text, View } from "react-native";

import type { components } from "../../../../api/schema";
import { ApprovalCard } from "../../../../approvals/ApprovalCard";
import { useInbox } from "../../../../approvals/InboxProvider";
import { useReplies } from "../../../../approvals/useReplies";
import { plural, providerLabel, statusOf, subfolder, viewOf } from "../../../../projects/model";
import { RepoSummary, useRepo } from "../../../../projects/RepoSummary";
import { useSession } from "../../../../session/SessionProvider";
import { storyRows } from "../../../../thread/chronicle";
import { duration, laneOf, merge, total, type Lane } from "../../../../thread/lanes";
import { color, MONO } from "../../../../thread/theme";
import { Chips, ChronicleList, LaneAxis, LaneLegend, LaneTrack, Region, styles as thread } from "../../../../thread/Thread";
import { facts, namer, NOTHING_WAITED, stateWord, waitingNow } from "../../../../thread/words";

type Session = components["schemas"]["Session"];
type RepoRead = ReturnType<typeof useRepo>["read"];

// One project as a thread (design.md §9), in the §20 order a phone reads it: what waits for the
// operator first, then when each agent worked and waited, then the chronicle, then the repository.
// Membership is Session.project / Approval.project.
export default function ProjectScreen() {
  const { id } = useLocalSearchParams<{ id: string }>();
  const { state } = useSession();
  const { projects, projectsLoaded } = useInbox();
  const project = projects.find((p) => p.id === id);
  if (state.status !== "paired") return null;
  if (!project) return <Text style={styles.pad}>{projectsLoaded ? "Project not found." : "Loading project..."}</Text>;
  return <Thread key={project.id} projectId={project.id} />;
}

function Thread({ projectId }: { projectId: string }) {
  const { state } = useSession();
  const client = state.status === "paired" ? state.client : null;
  const router = useRouter();
  const { projects, sessions, statuses, approvals, events, settled, refetch } = useInbox();
  const { busy, onReply, shown } = useReplies(client, refetch, settled);
  const repo = useRepo(client!, projectId);
  const [selected, setSelected] = useState<string | null>(null);
  const project = projects.find((p) => p.id === projectId)!;
  const view = useMemo(() => viewOf(project, sessions, statuses, approvals), [project, sessions, statuses, approvals]);
  const now = Date.now();

  const pending = new Map<string, Set<string>>();
  for (const a of view.approvals) pending.set(a.session_id, (pending.get(a.session_id) ?? new Set()).add(a.permission_id));
  const isBusy = (s: Session) => statusOf(s, statuses) === "busy";
  // a session with a pending approval is waiting on the operator, not working
  const working = view.sessions.filter((s) => isBusy(s) && !pending.has(s.id)).length;
  const name = namer(view.sessions);
  const lanes = view.sessions.map((s) => ({
    session: s,
    lane: laneOf(events, s.id, { now, busyNow: isBusy(s), pending: pending.get(s.id) ?? new Set() }),
  }));
  const waited = lanes.reduce((n, l) => n + total(merge(l.lane.waiting)), 0);
  const story = storyRows(events, { sessions: view.sessions, pending: new Set(view.approvals.map((a) => a.permission_id)) });
  const rows = selected === null ? story : story.filter((r) => r.sessionId === selected);
  const byId = new Map(view.sessions.map((s) => [s.id, s]));
  const pick = (sid: string | null) => setSelected((cur) => (sid === null || cur === sid ? null : sid));
  const open = (sid: string) => router.push({ pathname: "/sessions/[id]", params: { id: sid } });
  const mine = new Set(view.approvals.map((a) => a.permission_id));
  const notes = shown.filter(([pid]) => mine.has(pid));

  return (
    <ScrollView style={styles.page}>
      <View style={styles.pad}>
        <Text accessibilityRole="header" style={styles.heading}>
          {project.name}
        </Text>
        <BranchLine read={repo.read} />
        <Text style={styles.small}>{project.path}</Text>
        <Text style={styles.text}>
          {facts([
            plural(view.sessions.length, "session", "sessions"),
            pending.size ? `${pending.size} waiting` : null,
            working ? `${working} working` : null,
          ])}
        </Text>
        <Link href={{ pathname: "/projects/[id]/new", params: { id: project.id } }} style={styles.action}>
          <Text style={styles.actionText}>New session</Text>
        </Link>
      </View>

      {notes.map(([pid, n]) => (
        <View key={pid} style={styles.note} accessibilityRole={n.tone === "error" ? "alert" : undefined}>
          <Text>{n.text}</Text>
        </View>
      ))}
      {view.approvals.length ? (
        <Region title="Waiting for you" waiting>
          {view.approvals.map((a) => (
            <ApprovalCard key={a.permission_id} approval={a} busy={busy.has(a.permission_id)} onReply={onReply} />
          ))}
        </Region>
      ) : (
        <Text style={[thread.small, styles.quiet]}>Nothing is waiting.</Text>
      )}

      <Region title="When your agents worked, last 2 hours" boxed>
        {view.sessions.length === 0 ? (
          <>
            <Text style={styles.serif}>The project is quiet.</Text>
            <Text style={thread.small}>No agent has worked in this folder yet.</Text>
          </>
        ) : (
          <>
            <WaitSummary waited={waited > 0 ? `They waited on you ${duration(waited)} in total.` : null} waitingNow={pending.size ? waitingNow(pending.size) : null} />
            <LaneAxis now={now} />
            {lanes.map(({ session: s, lane }) => (
              <SessionLane
                key={s.id}
                session={s}
                lane={lane}
                now={now}
                dir={subfolder(s.directory, project.path)}
                word={stateWord(pending.has(s.id), statusOf(s, statuses))}
                selected={selected === s.id}
                onPress={() => pick(s.id)}
              />
            ))}
            <LaneLegend />
          </>
        )}
      </Region>

      <Region title="Chronicle">
        {view.sessions.length ? (
          <Chips chips={view.sessions.map((s) => ({ id: s.id, label: name(s) }))} selected={selected} onSelect={pick} />
        ) : null}
        {selected !== null && byId.has(selected) ? (
          <Pressable accessibilityRole="link" onPress={() => open(selected)} style={styles.openRow}>
            <Text style={styles.link}>Open the session</Text>
          </Pressable>
        ) : null}
        <ChronicleList
          key={selected ?? ""}
          rows={rows}
          now={now}
          who={(r) => {
            const s = byId.get(r.sessionId);
            return s ? name(s) : r.sessionId;
          }}
          onOpen={open}
        />
      </Region>

      <RepoSummary read={repo.read} onRetry={repo.retry} />
    </ScrollView>
  );
}

// The wait in words. With nothing in the window but an agent waiting now, the "now" line alone is
// true: the ask it waits on is older than the log this device holds.
export function WaitSummary({ waited, waitingNow }: { waited: string | null; waitingNow: string | null }) {
  return (
    <View style={styles.summary}>
      {waited || !waitingNow ? <Text style={thread.small}>{waited ?? NOTHING_WAITED}</Text> : null}
      {waitingNow ? <Text style={[thread.small, thread.accent]}>{waitingNow}</Text> : null}
    </View>
  );
}

function BranchLine({ read }: { read: RepoRead }) {
  if (read.kind !== "ok" || !read.repo.git || !read.repo.branch) return null;
  const r = read.repo;
  const ahead = r.ahead !== undefined && r.base ? ` · ${r.ahead} ahead of ${r.base}` : "";
  return <Text style={styles.branch}>{`${r.branch}${ahead}`}</Text>;
}

function SessionLane(p: {
  session: Session;
  lane: Lane;
  now: number;
  dir: string;
  word: { text: string; live: boolean };
  selected: boolean;
  onPress: () => void;
}) {
  const { session, lane, now, dir, word, selected, onPress } = p;
  const provider = providerLabel(session.provider);
  const title = session.title || session.id;
  return (
    <Pressable
      testID="session-lane"
      accessibilityRole="button"
      accessibilityState={{ selected }}
      onPress={onPress}
      style={[styles.lane, selected ? styles.laneOn : null]}
    >
      <View style={styles.laneMeta}>
        <Text style={thread.small}>{provider}</Text>
        <Text style={[thread.small, word.live ? thread.accent : null]}>{word.text}</Text>
      </View>
      {/* text, never markup: the title is whatever the provider put there */}
      <Text style={thread.text} numberOfLines={1}>
        {title}
      </Text>
      {dir ? (
        <Text style={styles.dir} numberOfLines={1}>
          {dir}
        </Text>
      ) : null}
      <LaneTrack lane={lane} now={now} name={`${provider}, ${title}`} />
    </Pressable>
  );
}

const styles = StyleSheet.create({
  page: { backgroundColor: color.canvas },
  pad: { padding: 16, gap: 4 },
  heading: { fontSize: 28, fontFamily: "serif", color: color.text },
  serif: { fontSize: 20, fontFamily: "serif", color: color.text },
  branch: { fontSize: 12, fontFamily: MONO, color: color.muted },
  small: { fontSize: 12, color: color.muted },
  text: { fontSize: 14, color: color.text },
  action: { minHeight: 44, paddingVertical: 12 },
  actionText: { fontWeight: "700", color: color.text },
  note: { paddingHorizontal: 16, paddingVertical: 6 },
  quiet: { marginHorizontal: 16, marginBottom: 24 },
  lane: { minHeight: 44, paddingVertical: 8, paddingHorizontal: 8, marginHorizontal: -8, gap: 2, borderRadius: 8 },
  laneOn: { backgroundColor: color.surface2 },
  laneMeta: { flexDirection: "row", gap: 8 },
  dir: { fontSize: 12, fontFamily: MONO, color: color.muted },
  openRow: { minHeight: 44, justifyContent: "center" },
  summary: { flexDirection: "row", flexWrap: "wrap", columnGap: 8 },
  link: { color: color.text, textDecorationLine: "underline" },
});
