import type { ExpoConfig } from "expo/config";

// The EAS project id is only needed for push; it is read from the environment, never committed.
// Android only. android.package is a permanent store identity: set it before the first EAS build.
const config: ExpoConfig = {
  name: "Tsukuru",
  slug: "tsukuru",
  version: "0.1.0",
  platforms: ["android"],
  scheme: "tsukuru",
  orientation: "portrait",
  userInterfaceStyle: "dark",
  plugins: [
    "expo-router",
    "expo-notifications",
    // the QR scan on the pairing screen: camera only, never the microphone
    ["expo-camera", { recordAudioAndroid: false }],
  ],
  extra: { eas: { projectId: process.env.EAS_PROJECT_ID } },
};

export default config;
