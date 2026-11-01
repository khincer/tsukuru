import * as Notifications from "expo-notifications";

import { installHandler, presentation, routeFor } from "./handler";

jest.mock("expo-notifications", () => ({ setNotificationHandler: jest.fn() }));

describe("presentation", () => {
  it("shows nothing while the app is open and the notification is about approvals: the inbox is already visible", () => {
    expect(presentation("active", { kind: "approvals" })).toEqual({
      shouldShowBanner: false,
      shouldShowList: false,
      shouldPlaySound: false,
      shouldSetBadge: false,
    });
  });

  it("leaves display to the OS when the app is not in the foreground", () => {
    for (const state of ["background", "inactive", "unknown"]) {
      expect(presentation(state, { kind: "approvals" })).toMatchObject({ shouldShowBanner: true, shouldShowList: true });
    }
  });

  it("does not suppress other or missing payloads while active", () => {
    for (const data of [{ kind: "other" }, {}, undefined, null]) {
      expect(presentation("active", data)).toMatchObject({ shouldShowBanner: true, shouldShowList: true });
    }
  });
});

describe("routeFor", () => {
  it("opens the approvals inbox for kind approvals", () => {
    expect(routeFor({ kind: "approvals" })).toBe("/approvals");
  });

  it("falls back to the default route for other or missing data, and never follows a path in the data", () => {
    for (const data of [{ kind: "other" }, { kind: 1 }, {}, undefined, null, "approvals", { url: "/pair" }]) {
      expect(routeFor(data)).toBe("/");
    }
    expect(routeFor({ kind: "approvals", url: "/pair", path: "/sessions" })).toBe("/approvals");
  });
});

describe("installHandler", () => {
  it("decides each notification from the current app state and its payload", async () => {
    let state = "active";
    installHandler(() => state);
    const { handleNotification } = jest.mocked(Notifications.setNotificationHandler).mock.calls[0]![0]!;
    const note = { request: { content: { data: { kind: "approvals" } } } } as never;
    expect(await handleNotification(note)).toMatchObject({ shouldShowBanner: false });
    state = "background";
    expect(await handleNotification(note)).toMatchObject({ shouldShowBanner: true });
  });
});
