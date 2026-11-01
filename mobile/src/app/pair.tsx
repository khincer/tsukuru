import { useState } from "react";
import { Pressable, StyleSheet, Text, TextInput, View } from "react-native";

import { useSession } from "../session/SessionProvider";

// Pairing by pasted link. The link carries the one-time code, so the field is masked, emptied the moment
// it is submitted, and nothing derived from it (not even a parse error) is ever rendered.
export default function Pair() {
  const { state, pair } = useSession();
  const [link, setLink] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const message = error ?? (state.status === "unpaired" ? state.notice : null);

  async function submit() {
    const value = link;
    setLink("");
    setError(null);
    setBusy(true);
    const r = await pair(value);
    if (!r.ok) {
      setError(r.message);
      setBusy(false);
    }
  }

  return (
    <View style={styles.screen}>
      <Text style={styles.title}>Pair this device</Text>
      <TextInput
        style={styles.input}
        placeholder="Paste the pairing link"
        value={link}
        onChangeText={setLink}
        secureTextEntry
        autoCapitalize="none"
        autoCorrect={false}
        editable={!busy}
      />
      {message ? <Text accessibilityRole="alert">{message}</Text> : null}
      <Pressable accessibilityRole="button" disabled={busy || link.trim() === ""} onPress={() => void submit()} style={styles.button}>
        <Text>Pair</Text>
      </Pressable>
    </View>
  );
}

const styles = StyleSheet.create({
  screen: { flex: 1, justifyContent: "center", padding: 24, gap: 12 },
  title: { fontSize: 20, fontWeight: "600" },
  input: { borderWidth: 1, borderRadius: 8, padding: 12 },
  button: { padding: 12, borderWidth: 1, borderRadius: 8, alignItems: "center" },
});
