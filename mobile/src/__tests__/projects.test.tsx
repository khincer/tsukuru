import { act, fireEvent, screen, waitFor, within } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import AppLayout from "../app/(app)/_layout";
import Projects from "../app/(app)/index";
import Settings from "../app/(app)/settings";
import SessionsList from "../app/(app)/sessions/index";
import RootLayout from "../app/_layout";
import Pair from "../app/pair";
import { fakeNode, projectOf, sessionOf, statusEvent } from "../../test/fakenode";
import { mem, pairedSession } from "../../test/memstore";
import { stubWebSocket } from "../../test/mockws";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));
jest.mock("../stream/signals", () => ({ rnSignals: () => ({ subscribe: () => () => {} }) }));

const routes = {
  _layout: RootLayout,
  pair: Pair,
  "(app)/_layout": AppLayout,
  "(app)/index": Projects,
  "(app)/settings": Settings,
  "(app)/approvals": () => null,
  "(app)/sessions/index": SessionsList,
};

const MARKUP = "<b>quiet</b>";
const ask = (pid: string, sid: string, project: string | null) => ({ permission_id: pid, session_id: sid, asked_seq: 1, raw: {}, project });

beforeEach(() => mem.clear());

async function open(n = fakeNode(), url = "/") {
  pairedSession();
  const sockets = stubWebSocket();
  global.fetch = n.fetchImpl as unknown as typeof fetch;
  await renderRouter(routes, { initialUrl: url });
  await waitFor(() => expect(sockets).toHaveLength(1));
  await act(async () => sockets[0]!.open());
  return { n, sockets };
}

// one waiting project, one working, two quiet, in the Node's order quiet-working-waiting-quiet
function world() {
  const n = fakeNode();
  n.world.projects = [projectOf("q1", MARKUP, "/w/q1"), projectOf("w1", "api", "/w/api"), projectOf("a1", "billing", "/w/billing"), projectOf("q2", "docs", "/w/docs")];
  n.world.sessions = [
    sessionOf("s1", "one", "busy", "w1", "claude"),
    sessionOf("s2", "two", "idle", "a1", "claude"),
    sessionOf("s3", "three", "busy", "a1", "opencode"),
    sessionOf("s4", "four", "idle", null, "claude"), // in no project: only All sessions lists it
  ];
  n.world.approvals = [ask("p1", "s2", "a1"), ask("p2", "s9", null)];
  return n;
}

it("opens on the projects, attention first, with provider counts and waiting and working as text", async () => {
  await open(world());
  expect(await screen.findByText("billing")).toBeTruthy();
  expect(screen.getByText("Projects")).toBeTruthy();
  expect(screen.getByText("4 projects · 1 waiting · 2 working")).toBeTruthy();

  const rows = screen.getAllByTestId("project-row");
  expect(rows.map((r) => within(r).getAllByText(/./)[0]!.props.children)).toEqual(["billing", "api", MARKUP, "docs"]);
  expect(within(rows[0]!).getByText("/w/billing")).toBeTruthy();
  expect(within(rows[0]!).getByText("Claude 1 · OpenCode 1")).toBeTruthy();
  expect(within(rows[0]!).getByText("◐ 1 waiting · 1 working")).toBeTruthy();
  expect(within(rows[1]!).getByText("● 1 working")).toBeTruthy();
  expect(within(rows[2]!).getByText("No sessions")).toBeTruthy();
  expect(within(rows[2]!).queryByText(/waiting|working/)).toBeNull();
});

it("shows the inbox count and Settings in the navigation, and every session is still reachable", async () => {
  await open(world());
  expect(await screen.findByText("Approvals (2)")).toBeTruthy(); // the approval in no project counts too
  await fireEvent.press(screen.getByText("All sessions"));
  expect(await screen.findByText("four")).toBeTruthy();
});

it("a status event moves a project up without a refetch", async () => {
  const n = world();
  const { sockets } = await open(n);
  await screen.findByText("billing");
  const before = n.sent("/projects").length;
  await act(async () => sockets[0]!.message(statusEvent(2, "s1", "idle")));
  await act(async () => sockets[0]!.message(statusEvent(3, "s4", "busy")));
  await waitFor(() => expect(screen.getByText("4 projects · 1 waiting · 1 working")).toBeTruthy());
  expect(n.sent("/projects")).toHaveLength(before);
});

it("says so when there are no projects yet", async () => {
  await open();
  expect(await screen.findByText("No projects yet. Add one from the desktop or web app.")).toBeTruthy();
});

it("a failed projects read says so with fixed text, and Retry reads it again", async () => {
  const n = world();
  n.world.projectsFailures = 1;
  await open(n);
  expect(await screen.findByText("Could not load the projects.")).toBeTruthy();
  expect(screen.queryByText(/boom/)).toBeNull();
  await fireEvent.press(screen.getByText("Retry"));
  expect(await screen.findByText("billing")).toBeTruthy();
});

it("re-reads the projects when a sessions snapshot names a project the app does not hold", async () => {
  const n = fakeNode();
  n.world.projects = [projectOf("a1", "billing")];
  n.world.sessions = [sessionOf("s1", "one", "idle", "a1")];
  const { sockets } = await open(n);
  await screen.findByText("billing");
  expect(n.sent("/projects")).toHaveLength(1);

  n.world.projects = [projectOf("a1", "billing"), projectOf("n1", "added on desktop")];
  n.world.sessions = [sessionOf("s1", "one", "idle", "a1"), sessionOf("s2", "two", "idle", "n1")];
  await act(async () => sockets[0]!.message(statusEvent(2, "s2", "busy"))); // unknown session: sessions re-read
  expect(await screen.findByText("added on desktop")).toBeTruthy();
  expect(n.sent("/projects")).toHaveLength(2);
});

it("signs out from Settings, back to pairing", async () => {
  await open(world());
  await fireEvent.press(await screen.findByText("Settings"));
  await fireEvent.press(await screen.findByText("Sign out"));
  expect(await screen.findByPlaceholderText("Paste the pairing link")).toBeTruthy();
  await waitFor(() => expect(mem.size).toBe(0));
});
