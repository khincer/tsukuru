import { act, screen } from "@testing-library/react-native";
import * as Notifications from "expo-notifications";
import { Slot } from "expo-router";
import { renderRouter } from "expo-router/testing-library";
import { Text } from "react-native";

import RootLayout from "../app/_layout";
import Pair from "../app/pair";
import { mem, pairedSession } from "../../test/memstore";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));
jest.mock("expo-notifications", () => ({
  DEFAULT_ACTION_IDENTIFIER: "default",
  setNotificationHandler: jest.fn(),
  getLastNotificationResponse: jest.fn(() => null),
  clearLastNotificationResponse: jest.fn(),
  addNotificationResponseReceivedListener: jest.fn(() => ({ remove: jest.fn() })),
}));

const N = jest.mocked(Notifications);
const tap = (data: unknown) => ({ actionIdentifier: "default", notification: { request: { content: { data } } } }) as never;
const routes = {
  _layout: RootLayout,
  "(app)/index": () => <Text>Home screen</Text>,
  pair: Pair,
  "(app)/_layout": () => <Slot />,
  "(app)/approvals": () => <Text>Approvals screen</Text>,
};

beforeEach(() => {
  mem.clear();
  jest.clearAllMocks();
  N.getLastNotificationResponse.mockReturnValue(null);
});

it("opens the approvals inbox when the app was started by a tap (cold start) and clears that response", async () => {
  pairedSession();
  N.getLastNotificationResponse.mockReturnValue(tap({ kind: "approvals" }));
  await renderRouter(routes, { initialUrl: "/" });
  expect(await screen.findByText("Approvals screen")).toBeTruthy();
  expect(N.clearLastNotificationResponse).toHaveBeenCalledTimes(1);
});

it("opens the inbox on a tap while the app is running (warm), and not for other payloads", async () => {
  pairedSession();
  await renderRouter(routes, { initialUrl: "/" });
  expect(await screen.findByText("Home screen")).toBeTruthy();
  const onTap = N.addNotificationResponseReceivedListener.mock.calls[0]![0];

  await act(async () => onTap(tap({ kind: "other" })));
  expect(screen.queryByText("Approvals screen")).toBeNull();
  await act(async () => onTap(tap({ kind: "approvals" })));
  expect(await screen.findByText("Approvals screen")).toBeTruthy();
});

it("holds a cold-start tap while the device is unpaired: pairing shows, nothing is cleared", async () => {
  N.getLastNotificationResponse.mockReturnValue(tap({ kind: "approvals" }));
  await renderRouter(routes, { initialUrl: "/" });
  expect(await screen.findByPlaceholderText("Paste the pairing link")).toBeTruthy();
  expect(screen.queryByText("Approvals screen")).toBeNull();
  expect(N.clearLastNotificationResponse).not.toHaveBeenCalled();
  expect(N.addNotificationResponseReceivedListener).not.toHaveBeenCalled();
});
