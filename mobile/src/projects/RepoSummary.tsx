import { useCallback, useEffect, useState } from "react";
import { Pressable, StyleSheet, Text, View } from "react-native";

import type { Client, RepoSummary as Repo } from "../api/client";
import { age, plural } from "./model";

type Read = { kind: "loading" } | { kind: "failed" } | { kind: "ok"; repo: Repo };

// The lines that fit a phone: branch and base, ahead/behind, origin, the last commit, then one small
// line of identity, GitHub user, stashes and tag. Absent fields are skipped, never guessed.
export function repoLines(r: Repo, now = Date.now()): { main: string[]; byline: string | null; small: string | null } {
  const main: string[] = [];
  if (r.branch) main.push(r.base ? `${r.branch} from ${r.base}` : r.branch);
  if (r.ahead !== undefined && r.behind !== undefined) main.push(`${r.ahead} ahead · ${r.behind} behind`);
  if (r.origin) main.push(r.origin);
  if (r.last_commit) main.push(`${r.last_commit.hash} ${r.last_commit.subject}`);
  let byline: string | null = null;
  if (r.last_commit) {
    const when = age(Date.parse(r.last_commit.time) || 0, now);
    byline = when ? `by ${r.last_commit.author}, ${when}` : `by ${r.last_commit.author}`;
  }
  const small: string[] = [];
  const id = r.identity;
  if (id?.name || id?.email) small.push([id.name, id.email ? `<${id.email}>` : ""].filter(Boolean).join(" "));
  if (r.github_user) small.push(`GitHub ${r.github_user}`);
  if (r.stashes) small.push(plural(r.stashes, "stash", "stashes"));
  if (r.tags) small.push(r.tags);
  return { main, byline, small: small.length ? small.join(" · ") : null };
}

export type RepoRead = Read;

// One read per project screen: the header shows the branch and the summary at the bottom the rest.
export function useRepo(client: Client, projectId: string): { read: Read; retry: () => void } {
  const [read, setRead] = useState<Read>({ kind: "loading" });
  const load = useCallback(() => {
    let live = true;
    setRead({ kind: "loading" });
    client.repo(projectId).then(
      (repo) => live && setRead({ kind: "ok", repo }),
      () => live && setRead({ kind: "failed" }), // fixed text: the Node's message is never shown
    );
    return () => {
      live = false;
    };
  }, [client, projectId]);
  const [attempt, setAttempt] = useState(0);
  useEffect(load, [load, attempt]);
  return { read, retry: useCallback(() => setAttempt((a) => a + 1), []) };
}

export function RepoSummary({ read, onRetry }: { read: Read; onRetry: () => void }) {
  return (
    <View style={styles.box}>
      <Text accessibilityRole="header" style={styles.title}>
        Repository
      </Text>
      {read.kind === "loading" ? <Text style={styles.small}>Reading the repository...</Text> : null}
      {read.kind === "failed" ? (
        <View>
          <Text>Could not read the repository.</Text>
          <Pressable accessibilityRole="button" onPress={onRetry} style={styles.retry}>
            <Text style={styles.title}>Retry</Text>
          </Pressable>
        </View>
      ) : null}
      {read.kind === "ok" && !read.repo.git ? <Text>Not a Git repository</Text> : null}
      {read.kind === "ok" && read.repo.git ? <Lines repo={read.repo} /> : null}
    </View>
  );
}

function Lines({ repo }: { repo: Repo }) {
  const { main, byline, small } = repoLines(repo);
  return (
    <View>
      {main.map((line, i) => (
        <Text key={i}>{line}</Text>
      ))}
      {byline ? <Text style={styles.small}>{byline}</Text> : null}
      {small ? <Text style={styles.small}>{small}</Text> : null}
    </View>
  );
}

const styles = StyleSheet.create({
  box: { padding: 16, gap: 4 },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
  retry: { minHeight: 44, justifyContent: "center" },
});
