// The native push modules do not exist under jest: inert stand-ins for every test. A test that
// exercises them replaces these with its own jest.mock.
jest.mock("expo-notifications", () => ({
  DEFAULT_ACTION_IDENTIFIER: "default",
  AndroidImportance: { HIGH: 4 },
  setNotificationHandler: jest.fn(),
  getLastNotificationResponse: jest.fn(() => null),
  clearLastNotificationResponse: jest.fn(),
  addNotificationResponseReceivedListener: jest.fn(() => ({ remove: jest.fn() })),
  addPushTokenListener: jest.fn(() => ({ remove: jest.fn() })),
}));
jest.mock("expo-device", () => ({ isDevice: false }));
// The camera is native too: an inert stand-in that never grants. pairScan.test.tsx replaces it.
jest.mock("expo-camera", () => ({
  CameraView: () => null,
  useCameraPermissions: () => [null, async () => ({ granted: false, status: "denied", canAskAgain: true, expires: "never" })],
}));
