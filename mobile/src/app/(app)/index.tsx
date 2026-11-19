import { Link } from "expo-router";
import { memo, useMemo } from "react";
import { FlatList, Pressable, StyleSheet, Text, View } from "react-native";

import { useInbox } from "../../approvals/InboxProvider";
import { plural, projectViews, providerLabel, type ProjectView } from "../../projects/model";

// What a project's agents are doing, glyph beside the word (design.md §11); a quiet project says nothing.
export function attention(v: ProjectView): string | null {
  if (v.waiting > 0) return `◐ ${v.waiting} waiting · ${v.working} working`;
  if (v.working > 0) return `● ${v.working} working`;
  return null;
}

export function providerCounts(v: ProjectView): string {
  return v.providers.length ? v.providers.map(([name, n]) => `${providerLabel(name)} ${n}`).join(" · ") : "No sessions";
}

const Row = memo(function Row({ view }: { view: ProjectView }) {
  const line = attention(view);
  return (
    <Link href={{ pathname: "/projects/[id]", params: { id: view.project.id } }} style={styles.row} testID="project-row">
      <View>
        <Text style={styles.title}>{view.project.name}</Text>
        <Text style={styles.small}>{view.project.path}</Text>
        <Text style={styles.small}>{providerCounts(view)}</Text>
        {line ? <Text>{line}</Text> : null}
      </View>
    </Link>
  );
});

// The home: every project, the ones that need the operator first (design.md §20).
export default function Projects() {
  const { projects, sessions, statuses, approvals, projectsLoaded, projectsFailed, retryProjects } = useInbox();
  const views = useMemo(() => projectViews(projects, sessions, statuses, approvals), [projects, sessions, statuses, approvals]);
  const waiting = views.filter((v) => v.waiting > 0).length;
  const working = views.filter((v) => v.working > 0).length;

  return (
    <FlatList
      data={views}
      keyExtractor={(v) => v.project.id}
      renderItem={({ item }) => <Row view={item} />}
      ListHeaderComponent={
        <View style={styles.pad}>
          <View style={styles.nav}>
            <Link href="/approvals" accessibilityLabel={`Approvals, ${approvals.length} waiting`}>
              <Text style={styles.title}>{approvals.length ? `Approvals (${approvals.length})` : "Approvals"}</Text>
            </Link>
            <Link href="/settings">
              <Text>Settings</Text>
            </Link>
          </View>
          <Text accessibilityRole="header" style={styles.heading}>
            Projects
          </Text>
          {projectsLoaded && views.length ? (
            <Text style={styles.small}>{`${plural(views.length, "project", "projects")} · ${waiting} waiting · ${working} working`}</Text>
          ) : null}
        </View>
      }
      ListEmptyComponent={
        projectsFailed ? (
          <View style={styles.pad}>
            <Text>Could not load the projects.</Text>
            <Pressable accessibilityRole="button" onPress={retryProjects}>
              <Text style={styles.title}>Retry</Text>
            </Pressable>
          </View>
        ) : (
          <Text style={styles.pad}>{projectsLoaded ? "No projects yet. Add one from the desktop or web app." : "Loading projects..."}</Text>
        )
      }
      ListFooterComponent={
        <Link href="/sessions" style={styles.pad}>
          <Text>All sessions</Text>
        </Link>
      }
    />
  );
}

const styles = StyleSheet.create({
  pad: { padding: 16 },
  nav: { flexDirection: "row", justifyContent: "space-between", marginBottom: 16 },
  heading: { fontSize: 22, fontWeight: "700" },
  row: { padding: 16 },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
});
