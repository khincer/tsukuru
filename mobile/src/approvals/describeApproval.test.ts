import type { components } from "../api/schema";
import { describeApproval, replyNote } from "./describeApproval";

type Approval = components["schemas"]["Approval"];

const approval = (over: Partial<Approval> = {}): Approval =>
  ({ permission_id: "per_1", session_id: "s1", asked_seq: 1, ...over }) as Approval;

it("describes what the agent wants, why, and what it touches", () => {
  const f = describeApproval(
    approval({
      raw: {
        tool: "bash",
        command: "npm run db:migrate",
        reason: "Apply the migration created in the previous step.",
        cwd: "services/billing-api",
        files: ["db/migrations/0042_add_invoices.sql"],
      },
    }),
  );
  expect(f.action).toBe("npm run db:migrate");
  expect(f.reason).toBe("Apply the migration created in the previous step.");
  expect(f.targets).toEqual(["services/billing-api", "db/migrations/0042_add_invoices.sql"]);
  expect(f.risk).toBe("elevated");
});

it("a destructive command is high risk, and says which word said so", () => {
  const f = describeApproval(approval({ raw: { tool: "bash", command: "rm -rf ./data" } }));
  expect(f.risk).toBe("high");
  expect(f.markers).toEqual(["rm -rf"]);
});

it("a read is routine, so a card is not all alarm", () => {
  expect(describeApproval(approval({ raw: { tool: "read", command: "cat README.md" } })).risk).toBe("routine");
});

const v2 = (resources: unknown, action: unknown = "shell") =>
  approval({ raw: { action, id: "per_1", resources, save: [], sessionID: "ses_1", source: {} } });

it("an OpenCode 2.x shell request is judged on its resources, not on the word shell", () => {
  const f = describeApproval(v2(["rm -rf /tmp/x"]));
  expect(f.action).toBe("shell");
  expect(f.targets).toEqual(["rm -rf /tmp/x"]);
  expect(f.risk).toBe("high");
  expect(f.markers).toEqual(["rm -rf"]);
});

it("a harmless v2 resource keeps the existing heuristics verdict", () => {
  const f = describeApproval(v2(["ls"]));
  expect(f.targets).toEqual(["ls"]);
  expect(f.risk).toBe("routine");
});

it("with several v2 resources the most dangerous one decides", () => {
  const f = describeApproval(v2(["ls", "git commit -m x", "sudo reboot"]));
  expect(f.risk).toBe("high");
  expect(f.markers).toEqual(["sudo"]);
  expect(f.targets).toEqual(["ls", "git commit -m x", "sudo reboot"]);
});

it("v2 resources with no dangerous word are elevated when one edits", () => {
  expect(describeApproval(v2(["ls", "git commit -m x"])).risk).toBe("elevated");
});

it("empty or malformed v2 resources add nothing and stay as before", () => {
  expect(describeApproval(v2([])).risk).toBe("routine");
  expect(describeApproval(v2([], null)).risk).toBe("unknown");
  // A lone string is still shown and judged: hiding it would hide the command.
  expect(describeApproval(v2("rm -rf /")).risk).toBe("high");
  expect(describeApproval(v2([1, null, "  ", "ls"])).targets).toEqual(["ls"]);
});

it("resources alone, with no action word, still get judged", () => {
  expect(describeApproval(v2(["sudo ls"], null)).risk).toBe("high");
});

it("a Claude Bash rm -rf is high risk, judged on its resource", () => {
  const f = describeApproval(
    approval({ raw: { action: "Bash", resources: ["rm -rf build"], tool_name: "Bash", input: { command: "rm -rf build" } } }),
  );
  expect(f.action).toBe("Bash");
  expect(f.targets).toEqual(["rm -rf build"]);
  expect(f.risk).toBe("high");
  expect(f.markers).toEqual(["rm -rf"]);
});

it("a Claude mcp__ tool with no resources is routine, not unknown and not an error", () => {
  const f = describeApproval(approval({ raw: { action: "mcp__x", tool_name: "mcp__x", input: { anything: 1 } } }));
  expect(f.action).toBe("mcp__x");
  expect(f.targets).toEqual([]);
  expect(f.risk).toBe("routine");
});

it("a provider that described nothing is unknown, never invented", () => {
  expect(describeApproval(approval())).toEqual({ action: null, reason: null, targets: [], risk: "unknown", markers: [] });
});

it("keeps markup-shaped provider text as inert strings", () => {
  const f = describeApproval(approval({ raw: { command: "<img src=x onerror=alert(1)>", reason: "<b>why</b>" } }));
  expect(f.action).toBe("<img src=x onerror=alert(1)>");
  expect(f.reason).toBe("<b>why</b>");
});

it("a non-terminal reply state reads as sent, however the Node spells it", () => {
  for (const state of ["REQUESTED", "ACCEPTED", "DISPATCHED", "ACKNOWLEDGED", "EXECUTING", "SUCCEEDED"]) {
    expect(replyNote(state as never)).toMatchObject({ tone: "info" });
  }
  expect(replyNote("ACKNOWLEDGED").text).toMatch(/awaiting/i);
});

it("already_resolved is information and FAILED is a fault, with or without a reason", () => {
  expect(replyNote("REJECTED", "already_resolved")).toMatchObject({ tone: "info" });
  expect(replyNote("REJECTED", "already_resolved").text).toMatch(/already resolved/i);
  expect(replyNote("FAILED", "provider_failed")).toMatchObject({ tone: "error" });
  expect(replyNote("FAILED", "provider_failed").text).toMatch(/provider_failed/);
  expect(replyNote("FAILED")).toMatchObject({ tone: "error" });
});
