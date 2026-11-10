import { useLocalSearchParams, useRouter } from "expo-router";
import { useCallback, useEffect, useRef, useState } from "react";
import { Pressable, ScrollView, StyleSheet, Text, TextInput, View } from "react-native";

import { ApiError, type ProvidersResponse } from "../../../../api/client";
import { useInbox } from "../../../../approvals/InboxProvider";
import { providerLabel } from "../../../../projects/model";
import { useSession } from "../../../../session/SessionProvider";

type Providers = ProvidersResponse["providers"];

// Fixed text per error code: the Node's message is never shown.
const ERRORS: Record<string, string> = {
  provider_unavailable: "That provider is not available right now. Choose another or try again later.",
  unknown_project: "This project is no longer registered.",
  bad_request: "The session was refused: write a first prompt for the agent.",
  idempotency_key_reused: "That start was already used for a different request. Press Start again.",
  provider_error: "The provider could not start the session. Try again.",
};

function failure(e: unknown): string {
  if (e instanceof ApiError && e.status === 0) return "Could not reach the Node. Try again.";
  return (e instanceof ApiError && ERRORS[e.code]) || "The session could not be started.";
}

type Read = { kind: "loading" } | { kind: "failed" } | { kind: "ok"; providers: Providers };

// A new session in this project: a provider, a required first prompt, one Start. Start is one
// request with one Idempotency-Key; the session opens once the sessions snapshot holds it.
export default function NewSession() {
  const { id } = useLocalSearchParams<{ id: string }>();
  const router = useRouter();
  const { state } = useSession();
  const { projects, projectsLoaded, sessions, retrySessions } = useInbox();
  const client = state.status === "paired" ? state.client : null;

  const [read, setRead] = useState<Read>({ kind: "loading" });
  const [attempt, setAttempt] = useState(0);
  const [chosen, setChosen] = useState<string | null>(null);
  const [prompt, setPrompt] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [started, setStarted] = useState<string | null>(null);
  const locked = useRef(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!client) return;
    let live = true;
    setRead({ kind: "loading" });
    client.providers().then(
      (res) => {
        if (!live) return;
        setRead({ kind: "ok", providers: res.providers });
        setChosen((c) => c ?? res.providers.find((p) => p.status === "available")?.name ?? null);
      },
      () => live && setRead({ kind: "failed" }),
    );
    return () => {
      live = false;
    };
  }, [client, attempt]);

  // open the new session only once the snapshot holds it, so its screen never says "not found"
  useEffect(() => {
    if (started && sessions.some((s) => s.id === started)) router.replace({ pathname: "/sessions/[id]", params: { id: started } });
  }, [started, sessions, router]);

  const start = useCallback(() => {
    if (!client || locked.current || started) return;
    const text = prompt.trim();
    if (!text) return setError("Write a first prompt for the agent.");
    if (!chosen) return setError("Choose a provider.");
    locked.current = true;
    setBusy(true);
    setError(null);
    client
      .createSession(id, chosen, text)
      .then(
        (res) => {
          setStarted(res.session_id);
          retrySessions();
        },
        (e: unknown) => setError(failure(e)),
      )
      .finally(() => {
        locked.current = false;
        setBusy(false);
      });
  }, [client, prompt, chosen, id, started, retrySessions]);

  const project = projects.find((p) => p.id === id);
  if (!client) return null;
  if (!project) return <Text style={styles.pad}>{projectsLoaded ? "Project not found." : "Loading project..."}</Text>;
  const available = read.kind === "ok" && read.providers.some((p) => p.status === "available");

  return (
    <ScrollView contentContainerStyle={styles.pad} keyboardShouldPersistTaps="handled">
      <Text accessibilityRole="header" style={styles.heading}>
        New session
      </Text>
      <Text style={styles.small}>{`${project.name} · ${project.path}`}</Text>

      <Text style={styles.title}>Provider</Text>
      {read.kind === "loading" ? <Text>Loading providers...</Text> : null}
      {read.kind === "failed" ? (
        <View>
          <Text>Could not load the providers.</Text>
          <Pressable accessibilityRole="button" onPress={() => setAttempt((a) => a + 1)}>
            <Text style={styles.title}>Retry</Text>
          </Pressable>
        </View>
      ) : null}
      {read.kind === "ok" && !available ? <Text>No provider is available right now.</Text> : null}
      {read.kind === "ok"
        ? read.providers.map((p) => {
            const off = p.status !== "available";
            const on = chosen === p.name;
            const label = providerLabel(p.name);
            return (
              <Pressable
                key={p.name}
                accessibilityRole="radio"
                accessibilityLabel={off ? `${label}, unavailable${p.reason ? `: ${p.reason}` : ""}` : label}
                accessibilityState={{ checked: on, disabled: off }}
                disabled={off || busy}
                onPress={() => setChosen(p.name)}
                style={styles.option}
              >
                <Text>{`${on ? "◉" : "○"} `}</Text>
                <View>
                  <Text style={off ? styles.off : undefined}>{label}</Text>
                  {off ? <Text style={styles.small}>{`Unavailable${p.reason ? `: ${p.reason}` : ""}`}</Text> : null}
                </View>
              </Pressable>
            );
          })
        : null}

      <Text style={styles.title}>First prompt</Text>
      <TextInput
        style={styles.input}
        value={prompt}
        onChangeText={setPrompt}
        editable={!busy && !started}
        multiline
        placeholder="What should the agent do first?"
      />
      {error ? <Text accessibilityRole="alert">{error}</Text> : null}
      {started ? <Text>Waiting for the new session to appear...</Text> : null}
      <View style={styles.actions}>
        <Pressable accessibilityRole="button" onPress={() => router.back()} disabled={busy}>
          <Text>Cancel</Text>
        </Pressable>
        <Pressable
          accessibilityRole="button"
          accessibilityState={{ disabled: busy || !available || !!started }}
          disabled={!available}
          onPress={start}
        >
          <Text style={styles.title}>{busy ? "Starting..." : "Start"}</Text>
        </Pressable>
      </View>
    </ScrollView>
  );
}

const styles = StyleSheet.create({
  pad: { padding: 16, gap: 8 },
  heading: { fontSize: 22, fontWeight: "700" },
  title: { fontWeight: "700" },
  small: { fontSize: 12 },
  off: { opacity: 0.5 },
  option: { flexDirection: "row", paddingVertical: 8 },
  input: { borderWidth: 1, minHeight: 80, padding: 8 },
  actions: { flexDirection: "row", justifyContent: "flex-end", gap: 24, paddingTop: 8 },
});
