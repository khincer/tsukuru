import config from "../../app.config";

// The QR scan needs the camera and nothing else: a fixed permission string, no microphone.
it("configures expo-camera with a camera permission string and no microphone", () => {
  const entry = config.plugins?.find((p) => Array.isArray(p) && p[0] === "expo-camera") as [string, Record<string, unknown>] | undefined;
  expect(entry).toBeDefined();
  expect(entry?.[1]).toEqual({
    cameraPermission: "Tsukuru uses the camera only to scan the pairing QR code shown by your Node.",
    microphonePermission: false,
    recordAudioAndroid: false,
  });
});
