import { waitFor } from "@testing-library/react-native";
import * as Device from "expo-device";
import * as Notifications from "expo-notifications";

import { registerPush, startPush, unregisterPush } from "./register";

const mockConfig: { extra: { eas: { projectId?: string } } } = { extra: { eas: { projectId: "proj-1" } } };
jest.mock("expo-constants", () => ({ __esModule: true, default: { get expoConfig() { return mockConfig; } } }));
jest.mock("expo-device", () => ({ isDevice: true }));
jest.mock("expo-notifications", () => ({
  AndroidImportance: { HIGH: 4 },
  getPermissionsAsync: jest.fn(),
  requestPermissionsAsync: jest.fn(),
  getExpoPushTokenAsync: jest.fn(),
  setNotificationChannelAsync: jest.fn(),
  addPushTokenListener: jest.fn(),
}));

const N = jest.mocked(Notifications);
const PUSH = "ExponentPushToken[SENTINEL-PUSH]";
const client = () => ({ putPushToken: jest.fn(async (_t: string) => {}), deletePushToken: jest.fn(async () => {}) });

beforeEach(() => {
  jest.clearAllMocks();
  mockConfig.extra.eas.projectId = "proj-1";
  Object.assign(Device, { isDevice: true });
  N.getPermissionsAsync.mockResolvedValue({ granted: true } as never);
  N.requestPermissionsAsync.mockResolvedValue({ granted: true } as never);
  N.getExpoPushTokenAsync.mockResolvedValue({ type: "expo", data: PUSH });
  N.addPushTokenListener.mockReturnValue({ remove: jest.fn() });
});

describe("registerPush", () => {
  it("registers the Expo token for the EAS project once permission is granted", async () => {
    const c = client();
    await registerPush(c);
    expect(N.getExpoPushTokenAsync).toHaveBeenCalledWith({ projectId: "proj-1" });
    expect(N.requestPermissionsAsync).not.toHaveBeenCalled();
    expect(c.putPushToken).toHaveBeenCalledWith(PUSH);
  });

  it("asks for permission when it is not granted yet, and stops quietly when it is refused", async () => {
    N.getPermissionsAsync.mockResolvedValue({ granted: false } as never);
    N.requestPermissionsAsync.mockResolvedValue({ granted: false } as never);
    const c = client();
    await registerPush(c);
    expect(N.requestPermissionsAsync).toHaveBeenCalledTimes(1);
    expect(N.getExpoPushTokenAsync).not.toHaveBeenCalled();
    expect(c.putPushToken).not.toHaveBeenCalled();
  });

  it("is off without an EAS project id or off a real device: no prompt, no token, no call", async () => {
    const c = client();
    delete mockConfig.extra.eas.projectId;
    await registerPush(c);
    mockConfig.extra.eas.projectId = "";
    await registerPush(c);
    mockConfig.extra.eas.projectId = "proj-1";
    Object.assign(Device, { isDevice: false });
    await registerPush(c);
    expect(N.getPermissionsAsync).not.toHaveBeenCalled();
    expect(N.getExpoPushTokenAsync).not.toHaveBeenCalled();
    expect(c.putPushToken).not.toHaveBeenCalled();
  });

  it("never throws: a token failure, a refused PUT or a missing module call leaves the app usable", async () => {
    const c = client();
    N.getExpoPushTokenAsync.mockRejectedValue(new Error(`no ${PUSH}`));
    await expect(registerPush(c)).resolves.toBeUndefined();
    expect(c.putPushToken).not.toHaveBeenCalled();

    N.getExpoPushTokenAsync.mockResolvedValue({ type: "expo", data: PUSH });
    c.putPushToken.mockRejectedValue(new Error("offline"));
    await expect(registerPush(c)).resolves.toBeUndefined();
    N.getPermissionsAsync.mockImplementation(() => { throw new Error("native"); });
    await expect(registerPush(c)).resolves.toBeUndefined();
  });
});

describe("startPush", () => {
  it("registers now and again when the device token changes, and stops listening on cleanup", async () => {
    const remove = jest.fn();
    let onChange = () => {};
    N.addPushTokenListener.mockImplementation(((cb: () => void) => ((onChange = cb), { remove })) as never);
    const c = client();
    const stop = startPush(c);
    await waitFor(() => expect(c.putPushToken).toHaveBeenCalledTimes(1));
    onChange();
    await waitFor(() => expect(c.putPushToken).toHaveBeenCalledTimes(2));
    stop();
    expect(remove).toHaveBeenCalledTimes(1);
  });

  it("does not listen when push is off", () => {
    mockConfig.extra.eas.projectId = undefined;
    startPush(client())();
    expect(N.addPushTokenListener).not.toHaveBeenCalled();
  });
});

describe("unregisterPush", () => {
  it("deletes the token and swallows a failure so sign-out always completes", async () => {
    const c = client();
    await unregisterPush(c);
    expect(c.deletePushToken).toHaveBeenCalledTimes(1);
    c.deletePushToken.mockRejectedValue(new Error("offline"));
    await expect(unregisterPush(c)).resolves.toBeUndefined();
  });

  it("makes no call when push is off", async () => {
    mockConfig.extra.eas.projectId = undefined;
    const c = client();
    await unregisterPush(c);
    expect(c.deletePushToken).not.toHaveBeenCalled();
  });
});
