import { useCallback } from "react";
import { Pressable, StyleSheet, Text, View } from "react-native";

import type { Client } from "../api/client";
import { useAction } from "./useAction";

export function AbortButton({ client, sessionId }: { client: Client; sessionId: string }) {
  const run = useCallback(() => client.abort(sessionId), [client, sessionId]);
  const { start, busy, note } = useAction(run, "Abort requested.");
  return (
    <View style={styles.box}>
      <Pressable accessibilityRole="button" disabled={busy} onPress={start}>
        <Text>Abort</Text>
      </Pressable>
      {note ? <Text accessibilityRole={note.error ? "alert" : undefined}>{note.text}</Text> : null}
    </View>
  );
}

const styles = StyleSheet.create({ box: { padding: 16, gap: 8 } });
