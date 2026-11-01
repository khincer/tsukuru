import { fireEvent, screen, waitFor } from "@testing-library/react-native";
import { renderRouter } from "expo-router/testing-library";

import Home from "../app/index";
import RootLayout from "../app/_layout";
import Pair from "../app/pair";
import { mem, pairedSession } from "../../test/memstore";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));

const routes = { _layout: RootLayout, index: Home, pair: Pair };

beforeEach(() => {
  mem.clear();
  global.fetch = jest.fn(async () => new Response(null, { status: 204 })) as unknown as typeof fetch;
});

it("shows the pairing screen, not the home screen, while this device is unpaired", async () => {
  await renderRouter(routes, { initialUrl: "/" });
  expect(await screen.findByPlaceholderText("Paste the pairing link")).toBeTruthy();
  expect(screen.queryByText("Sign out")).toBeNull();
});

it("shows the home screen when paired, and signing out returns to pairing", async () => {
  pairedSession();
  await renderRouter(routes, { initialUrl: "/" });
  await fireEvent.press(await screen.findByText("Sign out"));
  expect(await screen.findByPlaceholderText("Paste the pairing link")).toBeTruthy();
  await waitFor(() => expect(mem.size).toBe(0));
  expect((global.fetch as jest.Mock).mock.calls[0][0]).toBe("https://node.example/api/v1/auth/devices/dev-1");
});
