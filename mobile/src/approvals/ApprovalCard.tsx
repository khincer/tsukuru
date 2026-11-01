import { memo } from "react";
import { Pressable, StyleSheet, Text, View } from "react-native";

import type { Reply } from "../api/client";
import type { components } from "../api/schema";
import { describeApproval } from "./describeApproval";

type Approval = components["schemas"]["Approval"];

// Text only: every value comes from the provider, so nothing here is parsed as markup or opened.
// Reject sits first and quiet; the answer that cannot be undone is the one with the weight.
function ApprovalCardView({
  approval,
  busy,
  onReply,
}: {
  approval: Approval;
  busy: boolean;
  onReply: (permissionId: string, reply: Reply) => void;
}) {
  const facts = describeApproval(approval);
  const id = approval.permission_id;
  const risk = facts.markers.length ? `Risk: ${facts.risk} (${facts.markers.join(", ")})` : `Risk: ${facts.risk}`;
  return (
    <View style={styles.card}>
      <Text style={styles.action}>
        {facts.action ?? "The agent asked for permission and did not describe what it wants to run."}
      </Text>
      {facts.reason ? <Text>{facts.reason}</Text> : null}
      {facts.targets.length ? <Text>{`Touches: ${facts.targets.join(" ")}`}</Text> : null}
      <Text style={styles.risk}>{risk}</Text>
      <View style={styles.actions}>
        <Pressable accessibilityRole="button" disabled={busy} onPress={() => void onReply(id, "reject")} style={styles.button}>
          <Text>Reject</Text>
        </Pressable>
        <Pressable accessibilityRole="button" disabled={busy} onPress={() => void onReply(id, "once")} style={styles.button}>
          <Text style={styles.approve}>Approve</Text>
        </Pressable>
      </View>
    </View>
  );
}

// Memoized so a snapshot or a reply note elsewhere in the list re-renders only the rows that changed.
export const ApprovalCard = memo(ApprovalCardView);

const styles = StyleSheet.create({
  card: { padding: 12, gap: 6, borderWidth: StyleSheet.hairlineWidth, borderRadius: 8, marginHorizontal: 16, marginBottom: 8 },
  action: { fontWeight: "600" },
  risk: { fontSize: 12 },
  actions: { flexDirection: "row", gap: 12, justifyContent: "flex-end" },
  button: { paddingVertical: 8, paddingHorizontal: 12 },
  approve: { fontWeight: "700" },
});
