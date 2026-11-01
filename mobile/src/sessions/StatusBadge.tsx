import { Text } from "react-native";

// State is a glyph plus a word, never colour alone.
const BADGES: Record<string, string> = {
  busy: "● Busy",
  idle: "○ Idle",
};

export function StatusBadge({ status }: { status: string }) {
  return <Text accessibilityLabel={`Status: ${BADGES[status]?.slice(2) ?? "Unknown"}`}>{BADGES[status] ?? "? Unknown"}</Text>;
}
