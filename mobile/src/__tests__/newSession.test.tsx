import { act, fireEvent, screen, waitFor } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import AppLayout from "../app/(app)/_layout";
import Project from "../app/(app)/projects/[id]/index";
import NewSession from "../app/(app)/projects/[id]/new";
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
  "(app)/index": () => null,
  "(app)/approvals": () => null,
  "(app)/projects/[id]/index": Project,
  "(app)/projects/[id]/new": NewSession,
  "(app)/sessions/[id]": Detail,
};

beforeEach(() => mem.clear());

function world() {
  const n = fakeNode();
  n.world.projects = [projectOf("a1", "billing", "/w/billing")];
  n.world.providers = [
    { name: "claude", status: "available" },
    { name: "opencode", status: "unavailable", reason: "not reachable" },
  ];
  return n;
}

async function open(n = world(), url = "/projects/a1/new") {
  pairedSession();
  const sockets = stubWebSocket();
  global.fetch = n.fetchImpl as unknown as typeof fetch;
  await renderRouter(routes, { initialUrl: url });
  await waitFor(() => expect(sockets).toHaveLength(1));
  await act(async () => sockets[0]!.open());
  return { n, sockets };
}

const creates = (n: ReturnType<typeof fakeNode>) => n.calls.filter((c) => /\/projects\/a1\/sessions$/.test(c.url));
const radio = (name: RegExp) => screen.getByRole("radio", { name });

it("opens from the project screen", async () => {
  await open(world(), "/projects/a1");
  await fireEvent.press(await screen.findByText("New session"));
  expect(await screen.findByText("Start")).toBeTruthy();
});

it("lists providers, an unavailable one disabled with its reason", async () => {
  await open();
  await screen.findByText("Claude");
  expect(radio(/^Claude/).props.accessibilityState).toMatchObject({ checked: true, disabled: false });
  expect(radio(/^OpenCode/).props.accessibilityState).toMatchObject({ checked: false, disabled: true });
  expect(screen.getByText("Unavailable: not reachable")).toBeTruthy();
});

it("needs a prompt: Start with an empty prompt sends nothing", async () => {
  const { n } = await open();
  await screen.findByText("Claude");
  await fireEvent.changeText(screen.getByPlaceholderText("What should the agent do first?"), "   ");
  await fireEvent.press(screen.getByText("Start"));
  expect(await screen.findByText("Write a first prompt for the agent.")).toBeTruthy();
  expect(creates(n)).toHaveLength(0);
});

it("Start sends one request with an Idempotency-Key and opens the session once the sessions list holds it", async () => {
  const n = world();
  let release!: () => void;
  n.world.create = () =>
    new Promise<Response>((resolve) => {
      release = () => resolve(json(202, { session_id: "s-new" }));
    });
  const { sockets } = await open(n);
  await screen.findByText("Claude");
  await fireEvent.changeText(screen.getByPlaceholderText("What should the agent do first?"), "  fix the totals  ");
  await fireEvent.press(screen.getByText("Start"));
  await waitFor(() => expect(creates(n)).toHaveLength(1));
  await fireEvent.press(screen.getByText("Starting..."));
  expect(creates(n)).toHaveLength(1); // a second press while in flight is ignored

  const [call] = creates(n);
  expect(call!.method).toBe("POST");
  expect(JSON.parse(call!.body!)).toEqual({ provider: "claude", prompt: "fix the totals" });
  expect(call!.headers["Idempotency-Key"]).toMatch(/^key-\d+$/);

  const reads = n.sent("/sessions").length;
  await act(async () => release());
  await waitFor(() => expect(n.sent("/sessions").length).toBe(reads + 1)); // re-read after the 202
  expect(await screen.findByText("Waiting for the new session to appear...")).toBeTruthy();

  n.world.sessions = [sessionOf("s-new", "the new one", "busy", "a1")];
  await act(async () => sockets[0]!.message(statusEvent(2, "s-new", "busy"))); // unknown session: re-read
  expect(await screen.findByText("the new one")).toBeTruthy();
  expect(screen.getByText("Send")).toBeTruthy(); // the session screen
});

it.each([
  ["provider_unavailable", 503, "That provider is not available right now. Choose another or try again later."],
  ["unknown_project", 404, "This project is no longer registered."],
  ["bad_request", 400, "The session was refused: write a first prompt for the agent."],
  ["idempotency_key_reused", 409, "That start was already used for a different request. Press Start again."],
  ["provider_error", 502, "The provider could not start the session. Try again."],
  ["something_else", 500, "The session could not be started."],
])("%s reads as fixed text, never the Node's message, and Start works again", async (code, status, text) => {
  const n = world();
  n.world.create = async () => json(status, { error: { code, message: "NODE-SECRET-TEXT" } });
  await open(n);
  await screen.findByText("Claude");
  await fireEvent.changeText(screen.getByPlaceholderText("What should the agent do first?"), "go");
  await fireEvent.press(screen.getByText("Start"));
  expect(await screen.findByText(text)).toBeTruthy();
  expect(screen.queryByText(/NODE-SECRET-TEXT/)).toBeNull();
  await fireEvent.press(screen.getByText("Start"));
  await waitFor(() => expect(creates(n)).toHaveLength(2));
  expect(creates(n)[0]!.headers["Idempotency-Key"]).not.toBe(creates(n)[1]!.headers["Idempotency-Key"]);
});

it("an unreachable Node is fixed text", async () => {
  const n = world();
  n.world.create = async () => {
    throw new TypeError("SECRET-NET");
  };
  await open(n);
  await screen.findByText("Claude");
  await fireEvent.changeText(screen.getByPlaceholderText("What should the agent do first?"), "go");
  await fireEvent.press(screen.getByText("Start"));
  expect(await screen.findByText("Could not reach the Node. Try again.")).toBeTruthy();
});

it("with no provider available, says so and Start sends nothing", async () => {
  const n = world();
  n.world.providers = [{ name: "opencode", status: "unavailable", reason: "not reachable" }];
  await open(n);
  expect(await screen.findByText("No provider is available right now.")).toBeTruthy();
  await fireEvent.changeText(screen.getByPlaceholderText("What should the agent do first?"), "go");
  await fireEvent.press(screen.getByText("Start"));
  expect(creates(n)).toHaveLength(0);
});

it("a failed providers read is fixed text with Retry", async () => {
  const n = world();
  const real = n.fetchImpl.getMockImplementation()!;
  let fail = true;
  n.fetchImpl.mockImplementation(async (url: string, init?: RequestInit) =>
    fail && url.endsWith("/providers") ? json(500, { error: { code: "internal", message: "SECRET-P" } }) : real(url, init),
  );
  await open(n);
  expect(await screen.findByText("Could not load the providers.")).toBeTruthy();
  expect(screen.queryByText(/SECRET-P/)).toBeNull();
  fail = false;
  await fireEvent.press(screen.getByText("Retry"));
  expect(await screen.findByText("Claude")).toBeTruthy();
});
