import { CameraView, useCameraPermissions, type BarcodeScanningResult } from "expo-camera";
import { useRef, useState } from "react";
import { Pressable, StyleSheet, Text, TextInput, View } from "react-native";

import { useSession } from "../session/SessionProvider";

const CAMERA_DENIED = "Camera access is off. Paste the pairing link instead.";

// Pairing by scanned QR code or pasted link. Both carry the one-time code, so the field is masked and
// emptied the moment it is submitted, a scan is handed straight to pair() and never stored, and nothing
// derived from either (not even a parse error) is ever rendered.
export default function Pair() {
  const { state, pair } = useSession();
  const [link, setLink] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [camera, setCamera] = useState<"off" | "on" | "denied">("off");
  // asked only when the user taps Scan, never on mount
  const [, requestCamera] = useCameraPermissions({ get: false });
  // a ref, not state: the native view can deliver several scans before a re-render
  const scanned = useRef(false);
  const message = error ?? (camera === "denied" ? CAMERA_DENIED : null) ?? (state.status === "unpaired" ? state.notice : null);

  async function run(value: string) {
    setError(null);
    setBusy(true);
    const r = await pair(value);
    if (!r.ok) {
      setError(r.message);
      setBusy(false);
      scanned.current = false;
    }
  }

  async function submit() {
    const value = link;
    setLink("");
    await run(value);
  }

  async function startScan() {
    setError(null);
    let granted = false;
    try {
      granted = (await requestCamera()).granted;
    } catch {
      // no camera module or no camera: the same fixed text as a refusal, and paste still works
    }
    scanned.current = false;
    setCamera(granted ? "on" : "denied");
  }

  function onScan(r: BarcodeScanningResult) {
    if (scanned.current) return; // scan once: later frames while pairing are ignored
    scanned.current = true;
    setCamera("off");
    void run(r.data);
  }

  return (
    <View style={styles.screen}>
      <Text style={styles.title}>Pair this device</Text>
      {camera === "on" ? (
        <>
          <CameraView
            style={styles.camera}
            facing="back"
            barcodeScannerSettings={{ barcodeTypes: ["qr"] }}
            onBarcodeScanned={busy ? undefined : onScan}
          />
          <Pressable accessibilityRole="button" onPress={() => setCamera("off")} style={styles.button}>
            <Text>Cancel</Text>
          </Pressable>
        </>
      ) : (
        <Pressable accessibilityRole="button" disabled={busy} onPress={() => void startScan()} style={styles.button}>
          <Text>Scan QR code</Text>
        </Pressable>
      )}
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
  camera: { width: "100%", aspectRatio: 1, borderRadius: 8, overflow: "hidden" },
  input: { borderWidth: 1, borderRadius: 8, padding: 12 },
  button: { padding: 12, borderWidth: 1, borderRadius: 8, alignItems: "center" },
});
