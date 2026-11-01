import type { ExpoConfig } from "expo/config";

// The EAS project id is only needed for push (M5); it is read from the environment, never committed.
const config: ExpoConfig = {
  name: "Tsukuru",
  slug: "tsukuru",
  version: "0.1.0",
  scheme: "tsukuru",
  orientation: "portrait",
  userInterfaceStyle: "dark",
  plugins: ["expo-router"],
  extra: { eas: { projectId: process.env.EAS_PROJECT_ID } },
};

export default config;
