import { AppState } from "react-native";
import { rnSignals } from "./signals";

type NetState = { isConnected: boolean | null };
const mockNet = { listeners: [] as ((s: NetState) => void)[], unsub: jest.fn() };
jest.mock("@react-native-community/netinfo", () => ({
  __esModule: true,
  default: {
    addEventListener: (fn: (s: NetState) => void) => {
      mockNet.listeners.push(fn);
      return mockNet.unsub;
    },
  },
}));

function setup() {
  mockNet.listeners.length = 0;
  let appListener: (s: string) => void = () => {};
  const remove = jest.fn();
  jest.spyOn(AppState, "addEventListener").mockImplementation(((_: string, fn: (s: string) => void) => {
    appListener = fn;
    return { remove };
  }) as never);
  const resumed = jest.fn();
  const unsubscribe = rnSignals().subscribe(resumed);
  return { resumed, unsubscribe, remove, app: (s: string) => appListener(s), net: (c: boolean | null) => mockNet.listeners[0]({ isConnected: c }) };
}

afterEach(() => jest.restoreAllMocks());

describe("rnSignals", () => {
  it("fires when the app becomes active, not for background or inactive", () => {
    const s = setup();
    s.app("background");
    s.app("inactive");
    expect(s.resumed).not.toHaveBeenCalled();
    s.app("active");
    expect(s.resumed).toHaveBeenCalledTimes(1);
  });

  it("fires when the network comes back, not on the first report or while it stays up", () => {
    const s = setup();
    s.net(true);
    s.net(true);
    expect(s.resumed).not.toHaveBeenCalled();
    s.net(false);
    s.net(true);
    expect(s.resumed).toHaveBeenCalledTimes(1);
  });

  it("treats an unknown reachability as offline", () => {
    const s = setup();
    s.net(false);
    s.net(null);
    s.net(true);
    expect(s.resumed).toHaveBeenCalledTimes(1);
  });

  it("removes both listeners on unsubscribe", () => {
    const s = setup();
    s.unsubscribe();
    expect(s.remove).toHaveBeenCalledTimes(1);
    expect(mockNet.unsub).toHaveBeenCalledTimes(1);
  });
});
