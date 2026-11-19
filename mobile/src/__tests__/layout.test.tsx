import { fireEvent, screen, waitFor } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import AppLayout from "../app/(app)/_layout";
import Approvals from "../app/(app)/approvals";
import Projects from "../app/(app)/index";
import Settings from "../app/(app)/settings";
import RootLayout from "../app/_layout";
import Pair from "../app/pair";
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
  "(app)/approvals": Approvals,
};

beforeEach(() => {
  mem.clear();
  global.fetch = jest.fn(async () => new Response(null, { status: 204 })) as unknown as typeof fetch;
});

it("shows the pairing screen, not the home screen, while this device is unpaired", async () => {
  await renderRouter(routes, { initialUrl: "/" });
  expect(await screen.findByPlaceholderText("Paste the pairing link")).toBeTruthy();
  expect(screen.queryByText("Sign out")).toBeNull();
});

it("shows the projects when paired, and signing out from Settings returns to pairing", async () => {
  pairedSession();
  await renderRouter(routes, { initialUrl: "/" });
  expect(await screen.findByText("Projects")).toBeTruthy();
  await fireEvent.press(await screen.findByText("Settings"));
  await fireEvent.press(await screen.findByText("Sign out"));
  expect(await screen.findByPlaceholderText("Paste the pairing link")).toBeTruthy();
  await waitFor(() => expect(mem.size).toBe(0));
  const calls = (global.fetch as jest.Mock).mock.calls as [string, RequestInit | undefined][];
  expect(calls.filter(([, init]) => init?.method === "DELETE").map(([url]) => url)).toEqual(["https://node.example/api/v1/auth/devices/dev-1"]);
});

it("opens the approvals inbox from the projects, fed by the snapshot and the event stream", async () => {
  pairedSession();
  const sockets = stubWebSocket();
  global.fetch = jest.fn(async (url: string) => {
    if (url.endsWith("/approvals?state=pending")) {
      const approvals = [{ permission_id: "per_1", session_id: "s1", asked_seq: 1, raw: { command: "ls" } }];
      return new Response(JSON.stringify({ as_of_seq: 1, approvals }), { status: 200 });
    }
    if (url.endsWith("/projects")) return new Response(JSON.stringify({ as_of_seq: 1, projects: [] }), { status: 200 });
    return new Response(JSON.stringify({ as_of_seq: 1, sessions: [] }), { status: 200 });
  }) as unknown as typeof fetch;
  await renderRouter(routes, { initialUrl: "/" });
  await fireEvent.press(await screen.findByText("Approvals (1)"));
  expect(await screen.findByText("ls")).toBeTruthy();
  expect(sockets[0]!.protocols).toEqual(["tsukuru.v1", "bearer.tok-SECRET_123"]); // the stream is open for the paired session
});

it("the inbox is not reachable while this device is unpaired", async () => {
  await renderRouter(routes, { initialUrl: "/approvals" });
  expect(await screen.findByPlaceholderText("Paste the pairing link")).toBeTruthy();
  expect(screen.queryByText("No approvals are waiting.")).toBeNull();
});
