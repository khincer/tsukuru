import { act, fireEvent, screen, waitFor } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import AppLayout from "../app/(app)/_layout";
import Projects from "../app/(app)/index";
import SessionsList from "../app/(app)/sessions/index";
import RootLayout from "../app/_layout";
import Pair from "../app/pair";
import { fakeNode, sessionOf, statusEvent } from "../../test/fakenode";
import { mem, pairedSession } from "../../test/memstore";
import { stubWebSocket } from "../../test/mockws";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));
jest.mock("../stream/signals", () => ({ rnSignals: () => ({ subscribe: () => () => {} }) }));

const TITLE = "<script>alert(1)</script>";
const routes = {
  _layout: RootLayout,
  "(app)/index": Projects,
  pair: Pair,
  "(app)/_layout": AppLayout,
  "(app)/approvals": () => null,
  "(app)/sessions/index": SessionsList,
};

beforeEach(() => mem.clear());

async function open(url: string, n = fakeNode(), streamed = true) {
  pairedSession();
  const sockets = stubWebSocket();
  global.fetch = n.fetchImpl as unknown as typeof fetch;
  await renderRouter(routes, { initialUrl: url });
  if (streamed) {
    await waitFor(() => expect(sockets).toHaveLength(1));
    await act(async () => sockets[0]!.open());
  }
  return { n, sockets };
}

it("lists sessions with title and directory as text, a status word with a glyph, and the pending count", async () => {
  const n = fakeNode();
  n.world.sessions = [sessionOf("s1", "billing work", "busy"), sessionOf("s2", TITLE)];
  n.world.approvals = [1, 2].map((i) => ({ permission_id: "p" + i, session_id: "s1", asked_seq: i, raw: {} }));
  await open("/sessions", n);

  expect(await screen.findByText("billing work")).toBeTruthy();
  expect(screen.getByText("/work/s1")).toBeTruthy();
  expect(screen.getByText("● Busy")).toBeTruthy();
  expect(screen.getByText("○ Idle")).toBeTruthy();
  expect(screen.getByText("2 pending")).toBeTruthy();
  expect(screen.getAllByText("0 pending")).toHaveLength(1);
  expect(screen.getByText(TITLE)).toBeTruthy(); // markup stays a literal string
});

it("follows the stream: a status event flips the badge without a refetch of the list", async () => {
  const n = fakeNode();
  n.world.sessions = [sessionOf("s1", "billing work")];
  const { sockets } = await open("/sessions", n);
  expect(await screen.findByText("○ Idle")).toBeTruthy();
  const before = n.sent("/sessions").length;

  await act(async () => sockets[0]!.message(statusEvent(2, "s1", "busy")));
  expect(await screen.findByText("● Busy")).toBeTruthy();
  expect(n.sent("/sessions")).toHaveLength(before);
});

it("shows fixed empty text only after the first snapshot", async () => {
  await open("/sessions");
  expect(await screen.findByText("No sessions yet.")).toBeTruthy();
});

it("never shows the empty text before the sessions snapshot lands, even once approvals have", async () => {
  const n = fakeNode();
  let release = () => {};
  n.world.sessionsGate = new Promise<void>((r) => (release = r));
  n.world.sessions = [sessionOf("s1", "billing work")];
  await open("/sessions", n);
  await waitFor(() => expect(n.sent("/approvals?state=pending")).toHaveLength(1));
  await act(async () => {}); // let the approvals snapshot settle

  expect(screen.getByText("Loading sessions...")).toBeTruthy();
  expect(screen.queryByText("No sessions yet.")).toBeNull();
  await act(async () => release());
  expect(await screen.findByText("billing work")).toBeTruthy();
});

it("is reachable from the projects as All sessions", async () => {
  await open("/", fakeNode(), false);
  await fireEvent.press(await screen.findByText("All sessions"));
  expect(await screen.findByText("No sessions yet.")).toBeTruthy();
});

it("a failed sessions snapshot says so instead of loading forever, and Retry fetches it again", async () => {
  const n = fakeNode();
  n.world.sessionsFailures = 1;
  n.world.sessions = [sessionOf("s1", "billing work")];
  await open("/sessions", n);

  expect(await screen.findByText("Could not load the sessions.")).toBeTruthy();
  expect(screen.queryByText("Loading sessions...")).toBeNull();
  expect(screen.queryByText("No sessions yet.")).toBeNull();
  expect(screen.queryByText(/boom/)).toBeNull(); // the Node's text is never shown

  fireEvent.press(screen.getByText("Retry"));
  expect(await screen.findByText("billing work")).toBeTruthy();
  expect(n.sent("/sessions")).toHaveLength(2);
});
