import { useCallback, useState } from "react";
import { Pressable, StyleSheet, Text, TextInput, View } from "react-native";

import type { Client } from "../api/client";
import { useAction } from "./useAction";

export function PromptBox({ client, sessionId }: { client: Client; sessionId: string }) {
  const [text, setText] = useState("");
  const run = useCallback(async () => {
    await client.prompt(sessionId, text.trim());
    setText("");
  }, [client, sessionId, text]);
  const { start, busy, note } = useAction(run, "Prompt sent.");
  const send = () => {
    if (text.trim()) start();
  };
  return (
    <View style={styles.box}>
      <TextInput
        style={styles.input}
        value={text}
        onChangeText={setText}
        editable={!busy}
        multiline
        placeholder="Write a prompt"
      />
      <Pressable accessibilityRole="button" disabled={busy} onPress={send}>
        <Text>{busy ? "Sending..." : "Send"}</Text>
      </Pressable>
      {note ? <Text accessibilityRole={note.error ? "alert" : undefined}>{note.text}</Text> : null}
    </View>
  );
}

const styles = StyleSheet.create({
  box: { padding: 16, gap: 8 },
  input: { borderWidth: 1, minHeight: 80, padding: 8 },
});
