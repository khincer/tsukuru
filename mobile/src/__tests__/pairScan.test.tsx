import { act, fireEvent, render, screen, waitFor } from "@testing-library/react-native";

import Pair from "../app/pair";
import { SessionProvider } from "../session/SessionProvider";
import { mem } from "../../test/memstore";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));

// The camera is a stand-in: it records what the screen passed and lets a test "scan" by calling the
// handler the screen gave it, exactly as the native view would.
type ScanHandler = ((r: { type: string; data: string }) => void) | undefined;
const mockCamera: { onScan: ScanHandler; settings: unknown; granted: boolean; asked: number } = {
  onScan: undefined,
  settings: undefined,
  granted: true,
  asked: 0,
};
jest.mock("expo-camera", () => {
  const { View: RNView } = require("react-native");
  return {
    CameraView: (props: { onBarcodeScanned?: ScanHandler; barcodeScannerSettings?: unknown }) => {
      mockCamera.onScan = props.onBarcodeScanned;
      mockCamera.settings = props.barcodeScannerSettings;
      return <RNView testID="camera" />;
    },
    useCameraPermissions: () => [
      null,
      async () => {
        mockCamera.asked++;
        return { granted: mockCamera.granted, status: mockCamera.granted ? "granted" : "denied", canAskAgain: true, expires: "never" };
      },
    ],
  };
});

const CODE = "SENTINEL-SCAN-77";
const LINK = `https://node.example/#code=${CODE}`;
const PLACEHOLDER = "Paste the pairing link";
const DENIED = "Camera access is off. Paste the pairing link instead.";

const tree = () => JSON.stringify(screen.toJSON());
const exchangeOk = () =>
  jest.fn(async () => new Response(JSON.stringify({ id: "dev-9", name: "Phone", credential: "tok-NEW" }), { status: 200 }));

async function open(fetchImpl: jest.Mock) {
  await render(
    <SessionProvider fetchImpl={fetchImpl as unknown as typeof fetch}>
      <Pair />
    </SessionProvider>,
  );
  await fireEvent.press(await screen.findByText("Scan QR code"));
}

beforeEach(() => {
  mem.clear();
  mockCamera.onScan = undefined;
  mockCamera.settings = undefined;
  mockCamera.granted = true;
  mockCamera.asked = 0;
});

it("a scanned link pairs through the same exchange as a pasted one, and the code is never rendered", async () => {
  const fetchImpl = exchangeOk();
  await open(fetchImpl);
  expect(await screen.findByTestId("camera")).toBeTruthy();
  expect(mockCamera.asked).toBe(1);
  expect(mockCamera.settings).toEqual({ barcodeTypes: ["qr"] });
  await act(async () => mockCamera.onScan?.({ type: "qr", data: LINK }));

  await waitFor(() => expect(mem.get("credential")).toBe("tok-NEW"));
  const [url, init] = fetchImpl.mock.calls[0] as unknown as [string, RequestInit];
  expect(url).toBe("https://node.example/api/v1/auth/exchange");
  expect(JSON.parse(init.body as string)).toEqual({ code: CODE });
  expect(tree()).not.toContain(CODE);
});

it("an invalid scan shows the fixed notice and never the scanned text", async () => {
  const fetchImpl = exchangeOk();
  await open(fetchImpl);
  await screen.findByTestId("camera");
  await act(async () => mockCamera.onScan?.({ type: "qr", data: `http://node.example/#code=${CODE}` }));

  expect(await screen.findByText("Use the https link shown by your Tsukuru Node.")).toBeTruthy();
  expect(fetchImpl).not.toHaveBeenCalled();
  expect(screen.queryByTestId("camera")).toBeNull();
  expect(tree()).not.toContain(CODE);
  expect(tree()).not.toContain("node.example");
  // the scanned text did not land in the paste field either
  expect(screen.getByPlaceholderText(PLACEHOLDER).props.value).toBe("");
});

it("a denied camera shows fixed text and the paste field still pairs", async () => {
  mockCamera.granted = false;
  const fetchImpl = exchangeOk();
  await open(fetchImpl);
  expect(await screen.findByText(DENIED)).toBeTruthy();
  expect(screen.queryByTestId("camera")).toBeNull();

  await fireEvent.changeText(screen.getByPlaceholderText(PLACEHOLDER), LINK);
  await fireEvent.press(screen.getByText("Pair"));
  await waitFor(() => expect(mem.get("credential")).toBe("tok-NEW"));
  expect(tree()).not.toContain(CODE);
});

it("a second scan while pairing is ignored", async () => {
  let land: (r: Response) => void = () => {};
  const fetchImpl = jest.fn(() => new Promise<Response>((r) => (land = r)));
  await open(fetchImpl);
  await screen.findByTestId("camera");
  const handler = mockCamera.onScan;
  await act(async () => {
    handler?.({ type: "qr", data: LINK });
    handler?.({ type: "qr", data: LINK });
  });
  await act(async () => mockCamera.onScan?.({ type: "qr", data: LINK }));
  expect(fetchImpl).toHaveBeenCalledTimes(1);
  await act(async () => land(new Response(JSON.stringify({ id: "dev-9", name: "Phone", credential: "tok-NEW" }), { status: 200 })));
  await waitFor(() => expect(mem.get("credential")).toBe("tok-NEW"));
  expect(fetchImpl).toHaveBeenCalledTimes(1);
  expect(tree()).not.toContain(CODE);
});

it("Cancel closes the camera without pairing", async () => {
  const fetchImpl = exchangeOk();
  await open(fetchImpl);
  await screen.findByTestId("camera");
  await fireEvent.press(screen.getByText("Cancel"));
  expect(screen.queryByTestId("camera")).toBeNull();
  expect(fetchImpl).not.toHaveBeenCalled();
  expect(screen.getByText("Scan QR code")).toBeTruthy();
});

