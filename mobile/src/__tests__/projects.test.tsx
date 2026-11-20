import { act, fireEvent, screen, waitFor, within } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import AppLayout from "../app/(app)/_layout";
import Projects from "../app/(app)/index";
import Project from "../app/(app)/projects/[id]/index";
import Detail from "../app/(app)/sessions/[id]";
import Settings from "../app/(app)/settings";
import SessionsList from "../app/(app)/sessions/index";
import RootLayout from "../app/_layout";
import Pair from "../app/pair";
import { askedAt, NOW, promptAt, statusAt } from "../../test/events";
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
  "(app)/projects/[id]/index": Project,
  "(app)/sessions/[id]": Detail,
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

const lanes = () => screen.getAllByTestId("project-lane");
const laneNamed = (name: string) => lanes().find((l) => within(l).queryByText(name) !== null)!;
// an event row from test/events, moved from its fixed clock to this run's
const frame = (e: { ts: string }) => JSON.stringify({ ...e, ts: new Date(Date.now() - (NOW - Date.parse(e.ts))).toISOString() });

it("opens on the projects as lanes, waiting first, with waiting and working as text", async () => {
  await open(world());
  expect((await screen.findAllByText("billing")).length).toBeGreaterThan(0);
  expect(screen.getByText("Projects")).toBeTruthy();
  expect(screen.getByText("4 projects · ◐ 1 waiting on you · ● 2 working")).toBeTruthy();
  expect(screen.getByText("Across your projects, last 2 hours")).toBeTruthy();

  expect(lanes().map((l) => within(l).getAllByText(/./)[0]!.props.children)).toEqual(["billing", "api", MARKUP, "docs"]);
  const billing = laneNamed("billing");
  expect(within(billing).getByText("2 sessions")).toBeTruthy();
  expect(within(billing).getByText("◐ 1 waiting")).toBeTruthy();
  expect(within(billing).getByText("● 1 working")).toBeTruthy();
  expect(within(billing).getByRole("image").props.accessibilityLabel).toMatch(/^billing: /);
  expect(within(laneNamed("api")).getByText("● 1 working")).toBeTruthy();
  const quiet = laneNamed(MARKUP);
  expect(within(quiet).getByText("No agent has worked here yet.")).toBeTruthy();
  expect(within(quiet).queryByRole("image")).toBeNull();
  expect(within(quiet).queryByText(/waiting|working/)).toBeNull();
});

it("a lane opens its project", async () => {
  await open(world());
  await fireEvent.press(await screen.findByText("api"));
  expect(await screen.findByText("/w/api")).toBeTruthy();
});

it("waiting for you answers the first two approvals across projects, names each project, then the inbox", async () => {
  const n = world();
  n.world.approvals = [ask("p1", "s2", "a1"), ask("p3", "s1", "w1"), ask("p4", "s3", "a1"), ask("p2", "s9", null)];
  await open(n);
  const region = await screen.findByLabelText("Waiting for you");
  expect(within(region).getAllByText("Approve")).toHaveLength(2);
  expect(within(region).getByText("billing")).toBeTruthy();
  expect(within(region).getByText("api")).toBeTruthy();
  expect(within(region).getByText("1 more waiting.")).toBeTruthy();
  await fireEvent.press(within(region).getAllByText("Approve")[0]!);
  await waitFor(() => expect(n.calls.filter((c) => c.url.endsWith("/approvals/p1/reply"))).toHaveLength(1));
  await fireEvent.press(within(region).getByText("Approvals inbox"));
  await waitFor(() => expect(screen.queryByText("Across your projects, last 2 hours")).toBeNull());
});

it("with nothing pending the home says so quietly, and nothing waited", async () => {
  const n = world();
  n.world.approvals = [];
  await open(n);
  expect(await screen.findByText("Nothing is waiting.")).toBeTruthy();
  expect(screen.queryByLabelText("Waiting for you")).toBeNull();
  expect(screen.getByText("Nothing waited on you.")).toBeTruthy();
  expect(screen.getByText("4 projects · ● 2 working")).toBeTruthy(); // no waiting: left out
});

it("working now lists busy sessions that are not waiting, with how long, and opens them", async () => {
  const { sockets } = await open(world());
  await screen.findAllByText("billing");
  await act(async () => sockets[0]!.message(frame(statusAt(5, 12, "busy", "s1"))));
  const region = screen.getByLabelText("Working now");
  const rows = within(region).getAllByTestId("working-row");
  expect(rows).toHaveLength(2); // s1 and s3; s2 waits
  expect(within(rows[0]!).getByText("api · Claude")).toBeTruthy();
  expect(within(rows[0]!).getByText("● 12 min")).toBeTruthy();
  expect(within(rows[0]!).getByText("one")).toBeTruthy();
  expect(within(rows[1]!).getByText("● Working")).toBeTruthy();
  await fireEvent.press(rows[0]!);
  expect(await screen.findByText("Send")).toBeTruthy();
});

it("nothing busy, no working now", async () => {
  const n = world();
  n.world.sessions = [sessionOf("s2", "two", "idle", "a1", "claude")];
  await open(n);
  await screen.findAllByText("billing");
  expect(screen.queryByLabelText("Working now")).toBeNull();
  expect(screen.getByText("4 projects · ◐ 1 waiting on you")).toBeTruthy(); // zero working: left out
});

it("the chronicle runs across projects, names each row's project, and filters by project", async () => {
  const { sockets } = await open(world());
  await screen.findAllByText("billing");
  await act(async () => sockets[0]!.message(frame(promptAt(5, 30, "ship it", "s1"))));
  await act(async () => sockets[0]!.message(frame(promptAt(6, 20, "fix totals", "s2"))));
  await act(async () => sockets[0]!.message(frame(promptAt(7, 10, "stray", "s4"))));
  const texts = () => screen.getAllByTestId("chron-text");
  expect(texts()).toHaveLength(2);
  expect(texts()[0]).toHaveTextContent("You asked “fix totals”");
  expect(within(screen.getAllByTestId("chron-row")[0]!).getByText("billing · Claude")).toBeTruthy();
  await fireEvent.press(screen.getByRole("button", { name: "api" }));
  expect(texts()).toHaveLength(1);
  expect(texts()[0]).toHaveTextContent("You asked “ship it”");
});

it("the lanes sum the wait across projects in words", async () => {
  const { sockets } = await open(world());
  await screen.findAllByText("billing");
  await act(async () => sockets[0]!.message(frame(askedAt(5, 0.2, "p1", {}, "s2"))));
  expect(await screen.findByText("Agents waited on you under a minute in 1 project.")).toBeTruthy();
  expect(screen.getByText("One is waiting now, in billing.")).toBeTruthy();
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
  await screen.findAllByText("billing");
  const before = n.sent("/projects").length;
  await act(async () => sockets[0]!.message(statusEvent(2, "s1", "idle")));
  await act(async () => sockets[0]!.message(statusEvent(3, "s4", "busy")));
  await waitFor(() => expect(screen.getByText("4 projects · ◐ 1 waiting on you · ● 1 working")).toBeTruthy());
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
  expect((await screen.findAllByText("billing")).length).toBeGreaterThan(0);
});

it("re-reads the projects when a sessions snapshot names a project the app does not hold", async () => {
  const n = fakeNode();
  n.world.projects = [projectOf("a1", "billing")];
  n.world.sessions = [sessionOf("s1", "one", "idle", "a1")];
  const { sockets } = await open(n);
  await screen.findAllByText("billing");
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
