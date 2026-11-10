import type { components } from "../api/schema";
import { age, plural, projectViews, providerLabel, subfolder, viewOf } from "./model";

type Session = components["schemas"]["Session"];
type Approval = components["schemas"]["Approval"];
type ProjectSummary = components["schemas"]["ProjectSummary"];

const project = (id: string, path = "/work/" + id): ProjectSummary => ({
  id,
  name: id.toUpperCase(),
  path,
  created_at: "2026-01-01T00:00:00Z",
  sessions: {},
  waiting: 0,
  busy: 0,
});
const session = (id: string, project: string | null, provider = "claude", status: Session["status"] = "idle", updated = 1): Session => ({
  id,
  project_id: "provider-stamp",
  directory: "/work/x",
  title: id,
  updated,
  provider,
  status,
  project,
});
const ask = (pid: string, sid: string, project: string | null): Approval => ({ permission_id: pid, session_id: sid, asked_seq: 1, project });

it("membership comes from Session.project and Approval.project, never project_id", () => {
  const v = viewOf(
    project("p1"),
    [session("a", "p1"), session("b", "p1", "opencode"), session("c", "p1", "claude"), session("d", "provider-stamp")],
    {},
    [ask("x", "a", "p1"), ask("y", "zzz", "p1"), ask("z", "d", null)],
  );
  expect(v.sessions.map((s) => s.id)).toEqual(["a", "b", "c"]);
  expect(v.providers).toEqual([
    ["claude", 2],
    ["opencode", 1],
  ]);
  expect(v.approvals.map((a) => a.permission_id)).toEqual(["x", "y"]); // y's session is not loaded: still counted
  expect(v.waiting).toBe(2);
});

it("working follows the live status over the snapshot", () => {
  const v = viewOf(project("p1"), [session("a", "p1", "claude", "idle"), session("b", "p1", "claude", "busy")], { a: "busy", b: "idle" }, []);
  expect(v.working).toBe(1);
  expect(v.sessions.find((s) => s.id === "a")).toBeTruthy();
});

it("orders waiting, then working, then quiet, keeping the Node's order inside each group", () => {
  const projects = ["q1", "w1", "a1", "q2", "a2", "w2"].map((id) => project(id));
  const sessions = [session("s-w1", "w1", "claude", "busy"), session("s-w2", "w2"), session("s-a2", "a2", "claude", "busy")];
  const approvals = [ask("x", "s-a1", "a1"), ask("y", "s-a2", "a2")];
  const order = projectViews(projects, sessions, { "s-w2": "busy" }, approvals).map((v) => v.project.id);
  expect(order).toEqual(["a1", "a2", "w1", "w2", "q1", "q2"]);
});

it("age reads milliseconds or seconds and says nothing for 0", () => {
  const now = Date.UTC(2026, 0, 2);
  expect(age(0, now)).toBe("");
  expect(age(now - 10_000, now)).toBe("just now");
  expect(age(now - 5 * 60_000, now)).toBe("5m ago");
  expect(age((now - 3 * 3_600_000) / 1000, now)).toBe("3h ago");
  expect(age(now - 2 * 86_400_000, now)).toBe("2d ago");
});

it("subfolder is relative to the project folder, case-insensitive on Windows", () => {
  expect(subfolder("/work/app", "/work/app/")).toBe("");
  expect(subfolder("/work/app/api", "/work/app")).toBe("api");
  expect(subfolder("/work/apple", "/work/app")).toBe("/work/apple");
  expect(subfolder(String.raw`C:\Work\App\web`, String.raw`c:\work\app`)).toBe("web");
});

it("labels and plurals", () => {
  expect(providerLabel("claude")).toBe("Claude");
  expect(providerLabel("opencode")).toBe("OpenCode");
  expect(providerLabel("<b>x</b>")).toBe("<b>x</b>");
  expect(plural(1, "session", "sessions")).toBe("1 session");
  expect(plural(0, "session", "sessions")).toBe("0 sessions");
});
