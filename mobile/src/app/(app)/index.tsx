import { Link, useRouter } from "expo-router";
import { useMemo, useState } from "react";
import { Pressable, ScrollView, StyleSheet, Text, View } from "react-native";

import type { components } from "../../api/schema";
import { ApprovalCard } from "../../approvals/ApprovalCard";
import { useInbox } from "../../approvals/InboxProvider";
import { useReplies } from "../../approvals/useReplies";
import { plural, projectViews, providerLabel, statusOf, type ProjectView } from "../../projects/model";
import { useSession } from "../../session/SessionProvider";
import { clock, storyRows, type StoryRow } from "../../thread/chronicle";
import { duration, laneOf, merge, total, unionLanes, type Lane } from "../../thread/lanes";
import { color } from "../../thread/theme";
import { Chips, ChronicleList, LaneAxis, LaneLegend, LaneTrack, Region, styles as thread } from "../../thread/Thread";
import { facts, NOTHING_WAITED, waitingNow } from "../../thread/words";

type Session = components["schemas"]["Session"];

// How many approvals the home answers in place: the common case, never the inbox itself.
const SHOWN = 2;

const rank = (v: ProjectView) => (v.waiting > 0 ? 0 : v.working > 0 ? 1 : 2);
// Session.updated is the provider's clock: milliseconds, or seconds when small enough (model.age).
const updatedMs = (s: Session) => (s.updated < 1e11 ? s.updated * 1000 : s.updated);

// The home as a thread, one level up from a project (design.md §9), in the §20 order: what waits on
// the operator, the lanes across projects, the agents working now, then the chronicle across projects.
export default function Projects() {
  const { projects, projectsLoaded, projectsFailed, retryProjects, approvals } = useInbox();
  const ready = projectsLoaded && projects.length > 0;
  return (
    <ScrollView style={styles.page}>
      <View style={styles.pad}>
        <View style={styles.nav}>
          <Link href="/approvals" accessibilityLabel={`Approvals, ${approvals.length} waiting`} style={styles.navLink}>
            <Text style={styles.bold}>{approvals.length ? `Approvals (${approvals.length})` : "Approvals"}</Text>
          </Link>
          <Link href="/settings" style={styles.navLink}>
            <Text>Settings</Text>
          </Link>
        </View>
        <Text accessibilityRole="header" style={styles.heading}>
          Projects
        </Text>
        {ready ? <Summary /> : null}
      </View>
      {ready ? (
        <Home />
      ) : projectsFailed ? (
        <View style={styles.pad}>
          <Text>Could not load the projects.</Text>
          <Pressable accessibilityRole="button" onPress={retryProjects} style={styles.button}>
            <Text style={styles.bold}>Retry</Text>
          </Pressable>
        </View>
      ) : (
        <Text style={styles.pad}>{projectsLoaded ? "No projects yet. Add one from the desktop or web app." : "Loading projects..."}</Text>
      )}
      <Link href="/sessions" style={[styles.pad, styles.navLink]}>
        <Text>All sessions</Text>
      </Link>
    </ScrollView>
  );
}

// Who waits and who works, across the registered projects. A session with a pending approval is
// waiting, not working; a zero count is left out.
function useCounts() {
  const { projects, sessions, statuses, approvals } = useInbox();
  return useMemo(() => {
    const known = new Set(projects.map((p) => p.id));
    const mine = approvals.filter((a) => a.project !== null && known.has(a.project));
    const waiting = new Set(mine.map((a) => a.session_id));
    const members = sessions.filter((s) => s.project && known.has(s.project));
    const working = members.filter((s) => statusOf(s, statuses) === "busy" && !waiting.has(s.id));
    return { mine, waiting, members, working };
  }, [projects, sessions, statuses, approvals]);
}

function Summary() {
  const { projects } = useInbox();
  const { waiting, working } = useCounts();
  return (
    <Text style={styles.text}>
      {plural(projects.length, "project", "projects")}
      {waiting.size ? (
        <>
          {" · "}
          <Text style={thread.accent}>{`◐ ${waiting.size} waiting on you`}</Text>
        </>
      ) : null}
      {working.length ? ` · ● ${working.length} working` : null}
    </Text>
  );
}

function Home() {
  const { state } = useSession();
  const client = state.status === "paired" ? state.client : null;
  const router = useRouter();
  const { projects, sessions, statuses, approvals, events, settled, refetch } = useInbox();
  const { busy, onReply, shown } = useReplies(client, refetch, settled);
  const { mine, waiting, members, working } = useCounts();
  const [selected, setSelected] = useState<string | null>(null);
  const now = Date.now();

  const known = new Map(projects.map((p) => [p.id, p]));
  const member = new Map(members.map((s) => [s.id, s]));
  const pendingOf = new Map<string, Set<string>>();
  for (const a of approvals) pendingOf.set(a.session_id, (pendingOf.get(a.session_id) ?? new Set()).add(a.permission_id));
  const sessionLanes = new Map<string, Lane>(
    members.map((s) => [s.id, laneOf(events, s.id, { now, busyNow: statusOf(s, statuses) === "busy", pending: pendingOf.get(s.id) ?? new Set() })]),
  );
  const story = storyRows(events, { sessions: members, pending: new Set(approvals.map((a) => a.permission_id)) });
  const projectOf = (r: StoryRow) => known.get(member.get(r.sessionId)?.project ?? "");

  // the latest thing seen of a project: its last chronicle row, else its sessions' own clock
  const latest = new Map<string, number>();
  for (const r of story) {
    const p = projectOf(r)?.id;
    const t = Date.parse(r.ts);
    if (p && !Number.isNaN(t)) latest.set(p, Math.max(latest.get(p) ?? 0, t));
  }
  const recency = (v: ProjectView) => Math.max(latest.get(v.project.id) ?? 0, ...v.sessions.map(updatedMs));
  const views = projectViews(projects, sessions, statuses, approvals).sort((a, b) => rank(a) - rank(b) || recency(b) - recency(a));
  const lanes = views.map((v) => ({ view: v, lane: unionLanes(v.sessions.flatMap((s) => sessionLanes.get(s.id) ?? [])) }));
  const waitedBy = views.map((v) => v.sessions.reduce((n, s) => n + total(merge(sessionLanes.get(s.id)?.waiting ?? [])), 0));
  const waited = waitedBy.reduce((n, m) => n + m, 0);
  const waitedIn = waitedBy.filter((m) => m > 0).length;
  const firstWaiting = views.find((v) => v.approvals.length > 0)?.project.name;

  const withRows = new Set(story.map((r) => projectOf(r)?.id));
  const rows = selected === null ? story : story.filter((r) => projectOf(r)?.id === selected);
  const pick = (id: string | null) => setSelected((cur) => (id === null || cur === id ? null : id));
  const openSession = (id: string) => router.push({ pathname: "/sessions/[id]", params: { id } });
  const answerable = mine.slice(0, SHOWN);
  const more = mine.length - answerable.length;
  const ids = new Set(answerable.map((a) => a.permission_id));
  const notes = shown.filter(([pid]) => ids.has(pid));

  return (
    <View>
      {notes.map(([pid, n]) => (
        <View key={pid} style={styles.note} accessibilityRole={n.tone === "error" ? "alert" : undefined}>
          <Text>{n.text}</Text>
        </View>
      ))}
      {mine.length ? (
        <Region title="Waiting for you" waiting>
          {answerable.map((a) => (
            <View key={a.permission_id} style={styles.asked}>
              <Text style={[thread.small, styles.askedProject]}>{known.get(a.project ?? "")?.name ?? ""}</Text>
              <ApprovalCard approval={a} busy={busy.has(a.permission_id)} onReply={onReply} />
            </View>
          ))}
          <View style={styles.inboxLine}>
            {more > 0 ? <Text style={thread.small}>{`${more} more waiting.`}</Text> : null}
            <Link href="/approvals" style={styles.navLink}>
              <Text style={styles.link}>Approvals inbox</Text>
            </Link>
          </View>
        </Region>
      ) : (
        <Text style={[thread.small, styles.quiet]}>Nothing is waiting.</Text>
      )}

      <Region title="Across your projects, last 2 hours" boxed>
        <View style={styles.summary}>
          {waited > 0 || waiting.size === 0 ? (
            <Text style={thread.small}>
              {waited > 0 ? `Agents waited on you ${duration(waited)} in ${plural(waitedIn, "project", "projects")}.` : NOTHING_WAITED}
            </Text>
          ) : null}
          {waiting.size ? (
            <Text style={[thread.small, thread.accent]}>
              {waiting.size === 1 && firstWaiting !== undefined ? `One is waiting now, in ${firstWaiting}.` : waitingNow(waiting.size)}
            </Text>
          ) : null}
        </View>
        <LaneAxis now={now} />
        {lanes.map(({ view, lane }) => (
          <ProjectLane
            key={view.project.id}
            view={view}
            lane={lane}
            now={now}
            waiting={new Set(view.approvals.map((a) => a.session_id)).size}
            working={view.sessions.filter((s) => working.includes(s)).length}
            onPress={() => router.push({ pathname: "/projects/[id]", params: { id: view.project.id } })}
          />
        ))}
        <LaneLegend />
      </Region>

      {working.length ? (
        <Region title="Working now">
          {working.map((s) => {
            const since = sessionLanes.get(s.id)?.busySince;
            return (
              <Pressable key={s.id} testID="working-row" accessibilityRole="link" onPress={() => openSession(s.id)} style={styles.working}>
                <View style={styles.workingMeta}>
                  <Text style={thread.small}>{`${known.get(s.project ?? "")?.name ?? ""} · ${providerLabel(s.provider)}`}</Text>
                  <Text style={[thread.small, thread.accent]}>{since === undefined ? "● Working" : `● ${duration(now - since)}`}</Text>
                </View>
                {/* text, never markup: the title is whatever the provider put there */}
                <Text style={thread.text}>{s.title || s.id}</Text>
              </Pressable>
            );
          })}
        </Region>
      ) : null}

      <Region title="Chronicle">
        {withRows.size ? (
          <Chips
            chips={projects.filter((p) => withRows.has(p.id)).map((p) => ({ id: p.id, label: p.name }))}
            selected={selected}
            onSelect={pick}
          />
        ) : null}
        <ChronicleList
          key={selected ?? ""}
          rows={rows}
          now={now}
          who={(r) => providerLabel(member.get(r.sessionId)?.provider ?? "")}
          above={(r) => projectOf(r)?.name}
          onOpen={openSession}
        />
      </Region>
    </View>
  );
}

function ProjectLane(p: { view: ProjectView; lane: Lane; now: number; waiting: number; working: number; onPress: () => void }) {
  const { view, lane, now, waiting, working, onPress } = p;
  const words: Array<{ text: string; live: boolean }> = [];
  if (waiting) words.push({ text: `◐ ${waiting} waiting`, live: true });
  if (working) words.push({ text: `● ${working} working`, live: true });
  if (!words.length && view.sessions.length) {
    words.push({ text: lane.idleSince === undefined ? "○ idle" : `○ idle since ${clock(new Date(lane.idleSince).toISOString())}`, live: false });
  }
  return (
    <Pressable testID="project-lane" accessibilityRole="link" onPress={onPress} style={styles.lane}>
      {/* text, never markup: the name is the operator's */}
      <Text style={styles.laneTitle} numberOfLines={1}>
        {view.project.name}
      </Text>
      <View style={styles.laneMeta}>
        <Text style={thread.small}>{facts([plural(view.sessions.length, "session", "sessions")])}</Text>
        {words.map((w) => (
          <Text key={w.text} style={[thread.small, w.live ? thread.accent : null]}>
            {w.text}
          </Text>
        ))}
      </View>
      {view.sessions.length ? (
        <LaneTrack lane={lane} now={now} name={view.project.name} />
      ) : (
        <Text style={thread.small}>No agent has worked here yet.</Text>
      )}
    </Pressable>
  );
}

const styles = StyleSheet.create({
  page: { backgroundColor: color.canvas },
  pad: { padding: 16, gap: 4 },
  nav: { flexDirection: "row", justifyContent: "space-between", marginBottom: 16 },
  navLink: { minHeight: 44, paddingVertical: 12 },
  heading: { fontSize: 28, fontFamily: "serif", color: color.text },
  text: { fontSize: 14, color: color.text },
  bold: { fontWeight: "700" },
  button: { minHeight: 44, justifyContent: "center" },
  note: { paddingHorizontal: 16, paddingVertical: 6 },
  quiet: { marginHorizontal: 16, marginBottom: 24 },
  asked: { gap: 4 },
  askedProject: { marginHorizontal: 16, fontWeight: "600" },
  inboxLine: { flexDirection: "row", alignItems: "center", flexWrap: "wrap", gap: 8, marginHorizontal: 16 },
  link: { color: color.text, textDecorationLine: "underline" },
  summary: { flexDirection: "row", flexWrap: "wrap", columnGap: 8 },
  lane: { minHeight: 44, paddingVertical: 8, gap: 2 },
  laneTitle: { fontSize: 14, fontWeight: "600", color: color.text },
  laneMeta: { flexDirection: "row", flexWrap: "wrap", gap: 8 },
  working: { minHeight: 44, paddingVertical: 8, gap: 2, borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: color.border },
  workingMeta: { flexDirection: "row", justifyContent: "space-between", gap: 8 },
});
