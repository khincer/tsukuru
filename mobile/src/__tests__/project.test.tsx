import { act, fireEvent, screen, waitFor, within } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import AppLayout from "../app/(app)/_layout";
import Projects from "../app/(app)/index";
import Project from "../app/(app)/projects/[id]/index";
import Detail from "../app/(app)/sessions/[id]";
import RootLayout from "../app/_layout";
import { fakeNode, json, projectOf, sessionOf, statusEvent } from "../../test/fakenode";
import { mem, pairedSession } from "../../test/memstore";
import { stubWebSocket } from "../../test/mockws";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => {
  let n = 0;
  return { randomUUID: () => `key-${++n}` };
});
jest.mock("../stream/signals", () => ({ rnSignals: () => ({ subscribe: () => () => {} }) }));

const routes = {
  _layout: RootLayout,
  pair: () => null,
  "(app)/_layout": AppLayout,
  "(app)/index": Projects,
  "(app)/approvals": () => null,
  "(app)/projects/[id]/index": Project,
  "(app)/sessions/[id]": Detail,
};

const ask = (pid: string, sid: string, project: string | null, command: string) => ({
  permission_id: pid,
  session_id: sid,
  asked_seq: 1,
  raw: { command },
  project,
});
const at = (s: ReturnType<typeof sessionOf>, directory: string, updated = 0) => ({ ...s, directory, updated });

beforeEach(() => mem.clear());

function world() {
  const n = fakeNode();
  n.world.projects = [projectOf("a1", "<b>billing</b>", "/w/billing"), projectOf("b1", "docs", "/w/docs")];
  n.world.sessions = [
    at(sessionOf("s1", "root work", "idle", "a1", "claude"), "/w/billing"),
    at(sessionOf("s2", "api work", "busy", "a1", "opencode"), "/w/billing/api"),
    at(sessionOf("s3", "docs work", "idle", "b1"), "/w/docs"),
  ];
  n.world.approvals = [ask("per_1", "s1", "a1", "npm run migrate"), ask("per_2", "s3", "b1", "rm -rf docs")];
  n.world.repo = async () =>
    json(200, {
      git: true,
      origin: "https://github.com/acme/billing",
      branch: "feat/x",
      base: "origin/main",
      ahead: 2,
      behind: 1,
      identity: { name: "Ana", email: "ana@example.com" },
      github_user: "ana",
      stashes: 1,
      tags: "v1.2.0",
      last_commit: { hash: "abc1234", subject: "<i>fix</i> totals", author: "Ana", time: "2026-01-01T00:00:00Z" },
    });
  return n;
}

async function open(n = world(), url = "/projects/a1") {
  pairedSession();
  const sockets = stubWebSocket();
  global.fetch = n.fetchImpl as unknown as typeof fetch;
  await renderRouter(routes, { initialUrl: url });
  await waitFor(() => expect(sockets).toHaveLength(1));
  await act(async () => sockets[0]!.open());
  return { n, sockets };
}

it("opens from the projects list", async () => {
  await open(world(), "/");
  await fireEvent.press(await screen.findByText("docs"));
  expect(await screen.findByText("/w/docs")).toBeTruthy();
  expect(await screen.findByText("rm -rf docs")).toBeTruthy();
});

it("shows the header, only this project's approvals, and every provider's sessions", async () => {
  await open();
  expect(await screen.findByText("<b>billing</b>")).toBeTruthy();
  expect(screen.getByText("/w/billing")).toBeTruthy();
  expect(screen.getByText("2 sessions · 1 waiting · 1 working")).toBeTruthy();
  expect(screen.getByText("New session")).toBeTruthy();

  expect(await screen.findByText("npm run migrate")).toBeTruthy();
  expect(screen.queryByText("rm -rf docs")).toBeNull(); // another project's approval

  const rows = screen.getAllByTestId("session-row");
  expect(rows).toHaveLength(2);
  expect(within(rows[0]!).getByText("root work")).toBeTruthy();
  expect(within(rows[0]!).getByText("Project folder")).toBeTruthy();
  expect(within(rows[0]!).getByText("Claude")).toBeTruthy();
  expect(within(rows[0]!).getByText("○ Idle")).toBeTruthy();
  expect(within(rows[1]!).getByText("api")).toBeTruthy();
  expect(within(rows[1]!).getByText("OpenCode")).toBeTruthy();
  expect(within(rows[1]!).getByText("● Busy")).toBeTruthy();
  expect(screen.queryByText("docs work")).toBeNull();
});

it("answers an approval from the project with its own Idempotency-Key", async () => {
  const n = world();
  await open(n);
  await fireEvent.press(await screen.findByText("Approve"));
  await waitFor(() => expect(n.calls.filter((c) => c.url.endsWith("/reply"))).toHaveLength(1));
  const call = n.calls.find((c) => c.url.endsWith("/reply"))!;
  expect(call.url).toBe("https://node.example/api/v1/approvals/per_1/reply");
  expect(JSON.parse(call.body!)).toEqual({ reply: "once" });
  expect(call.headers["Idempotency-Key"]).toMatch(/^key-\d+$/);
});

it("a session row opens the session screen", async () => {
  await open();
  await fireEvent.press(await screen.findByText("api work"));
  expect(await screen.findByText("/w/billing/api")).toBeTruthy();
  expect(screen.getByText("Send")).toBeTruthy();
});

it("follows the stream: a status event changes the working count without a refetch", async () => {
  const { n, sockets } = await open();
  await screen.findByText("2 sessions · 1 waiting · 1 working");
  const before = n.sent("/sessions").length;
  await act(async () => sockets[0]!.message(statusEvent(2, "s1", "busy")));
  expect(await screen.findByText("2 sessions · 1 waiting · 2 working")).toBeTruthy();
  expect(n.sent("/sessions")).toHaveLength(before);
});

it("summarises the repository compactly, as text", async () => {
  await open();
  expect(await screen.findByText("feat/x from origin/main")).toBeTruthy();
  expect(screen.getByText("2 ahead · 1 behind")).toBeTruthy();
  expect(screen.getByText("https://github.com/acme/billing")).toBeTruthy();
  expect(screen.getByText("abc1234 <i>fix</i> totals")).toBeTruthy();
  expect(screen.getByText(/^by Ana, \d+d ago$/)).toBeTruthy();
  expect(screen.getByText("Ana <ana@example.com> · GitHub ana · 1 stash · v1.2.0")).toBeTruthy();
});

it("says Not a Git repository when the folder is not one", async () => {
  const n = world();
  n.world.repo = async () => json(200, { git: false });
  await open(n);
  expect(await screen.findByText("Not a Git repository")).toBeTruthy();
});

it("a failed repository read is fixed text with Retry", async () => {
  const n = world();
  let fail = true;
  n.world.repo = async () => (fail ? json(500, { error: { code: "internal", message: "SECRET-GIT" } }) : json(200, { git: false }));
  await open(n);
  expect(await screen.findByText("Could not read the repository.")).toBeTruthy();
  expect(screen.queryByText(/SECRET-GIT/)).toBeNull();
  fail = false;
  await fireEvent.press(screen.getByText("Retry"));
  expect(await screen.findByText("Not a Git repository")).toBeTruthy();
});

it("an unknown project says so once the projects are loaded", async () => {
  await open(world(), "/projects/zz");
  expect(await screen.findByText("Project not found.")).toBeTruthy();
});

it("a project with no sessions says so", async () => {
  const n = world();
  n.world.sessions = [];
  n.world.approvals = [];
  await open(n);
  expect(await screen.findByText("No sessions in this project yet.")).toBeTruthy();
});
