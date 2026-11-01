import type { ExpoConfig } from "expo/config";

// The EAS project id is only needed for push; it is read from the environment, never committed.
const config: ExpoConfig = {
  name: "Tsukuru",
  slug: "tsukuru",
  version: "0.1.0",
  scheme: "tsukuru",
  orientation: "portrait",
  userInterfaceStyle: "dark",
  plugins: [
    "expo-router",
    "expo-notifications",
    // the QR scan on the pairing screen: camera only, never the microphone
    [
      "expo-camera",
      {
        cameraPermission: "Tsukuru uses the camera only to scan the pairing QR code shown by your Node.",
        microphonePermission: false,
        recordAudioAndroid: false,
      },
    ],
  ],
  extra: { eas: { projectId: process.env.EAS_PROJECT_ID } },
};

export default config;
