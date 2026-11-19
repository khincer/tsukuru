import { act, fireEvent, screen, waitFor } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import AppLayout from "../app/(app)/_layout";
import SessionsList from "../app/(app)/sessions/index";
import Detail from "../app/(app)/sessions/[id]";
import RootLayout from "../app/_layout";
import { fakeNode, json, sessionOf, statusEvent } from "../../test/fakenode";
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
  "(app)/index": () => null,
  pair: () => null,
  "(app)/_layout": AppLayout,
  "(app)/approvals": () => null,
  "(app)/sessions/index": SessionsList,
  "(app)/sessions/[id]": Detail,
};

beforeEach(() => mem.clear());

async function open(url = "/sessions/s1", status = "idle") {
  const n = fakeNode();
  n.world.sessions = [sessionOf("s1", "<b>billing</b>", status)];
  pairedSession();
  const sockets = stubWebSocket();
  global.fetch = n.fetchImpl as unknown as typeof fetch;
  await renderRouter(routes, { initialUrl: url });
  await waitFor(() => expect(sockets).toHaveLength(1));
  await act(async () => sockets[0]!.open());
  return { n, sockets };
}

const typeAndSend = async (text: string) => {
  await fireEvent.changeText(await screen.findByPlaceholderText("Write a prompt"), text);
  await fireEvent.press(screen.getByText("Send"));
};

it("opens from the list and shows the session with its live status", async () => {
  const { sockets } = await open("/sessions");
  await fireEvent.press(await screen.findByText("<b>billing</b>"));
  expect(await screen.findByPlaceholderText("Write a prompt")).toBeTruthy();
  expect(screen.getByText("/work/s1")).toBeTruthy();
  expect(screen.getByText("○ Idle")).toBeTruthy();
  await act(async () => sockets[0]!.message(statusEvent(2, "s1", "busy")));
  expect(await screen.findByText("● Busy")).toBeTruthy();
});

it("sends a prompt once with an Idempotency-Key and clears the field", async () => {
  const { n } = await open();
  await typeAndSend("run the tests");
  expect(await screen.findByText("Prompt sent.")).toBeTruthy();
  const [call, ...rest] = n.sent("/sessions/s1/prompt");
  expect(rest).toHaveLength(0);
  expect(call!.method).toBe("POST");
  expect(call!.headers["Idempotency-Key"]).toBe("key-1");
  expect(JSON.parse(call!.body!)).toEqual({ text: "run the tests" });
  expect(screen.getByPlaceholderText("Write a prompt").props.value).toBe("");
});

it("does not send an empty prompt", async () => {
  const { n } = await open();
  await typeAndSend("   ");
  expect(n.sent("/prompt")).toHaveLength(0);
});

it("locks while a request is in flight, so a second press sends nothing", async () => {
  const { n } = await open();
  const releases: (() => void)[] = [];
  n.world.control = () => new Promise((r) => void releases.push(() => r(new Response(null, { status: 202 }))));
  await typeAndSend("go");
  await fireEvent.press(screen.getByText("Sending..."));
  await fireEvent.press(screen.getByText("Abort"));
  expect(n.sent("/prompt")).toHaveLength(1);
  expect(n.sent("/abort")).toHaveLength(1); // abort is its own control
  await act(async () => releases.forEach((r) => r()));
  expect(await screen.findByText("Prompt sent.")).toBeTruthy();
});

it("shows fixed errors, never the Node's text or the credential, and keeps the prompt", async () => {
  const { n } = await open();
  n.world.control = async () => json(409, { error: { code: "conflict", message: "SERVER-TEXT-409" } });
  await typeAndSend("go");
  expect(await screen.findByText("The session changed state. Try again.")).toBeTruthy();
  expect(screen.queryByText(/SERVER-TEXT-409/)).toBeNull();
  expect(screen.getByPlaceholderText("Write a prompt").props.value).toBe("go");

  n.world.control = async () => {
    throw new TypeError("offline tok-SECRET_123");
  };
  await fireEvent.press(screen.getByText("Send"));
  expect(await screen.findByText("Could not reach the Node. Try again.")).toBeTruthy();
  expect(screen.queryByText(/tok-SECRET_123/)).toBeNull();
});

it("aborts with an Idempotency-Key, one call, fixed result text", async () => {
  const { n } = await open("/sessions/s1", "busy");
  await fireEvent.press(await screen.findByText("Abort"));
  expect(await screen.findByText("Abort requested.")).toBeTruthy();
  const calls = n.sent("/sessions/s1/abort");
  expect(calls).toHaveLength(1);
  expect(calls[0]!.headers["Idempotency-Key"]).toMatch(/^key-\d+$/);

  n.world.control = async () => json(500, { error: { code: "internal", message: "SERVER-TEXT-500" } });
  await fireEvent.press(screen.getByText("Abort"));
  expect(await screen.findByText("The request could not be sent.")).toBeTruthy();
  expect(screen.queryByText(/SERVER-TEXT-500/)).toBeNull();
});

it("says so when the session is unknown", async () => {
  await open("/sessions/nope");
  expect(await screen.findByText("Session not found.")).toBeTruthy();
});
