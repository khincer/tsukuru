import { fireEvent, render, screen, waitFor } from "@testing-library/react-native";

import Settings from "../app/(app)/settings";
import { SessionProvider } from "../session/SessionProvider";
import { mem, pairedSession } from "../../test/memstore";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));

it("signs out: the device is revoked and the stored credential cleared", async () => {
  pairedSession();
  const fetchImpl = jest.fn(async () => new Response(null, { status: 204 }));
  await render(
    <SessionProvider fetchImpl={fetchImpl as unknown as typeof fetch}>
      <Settings />
    </SessionProvider>,
  );
  await fireEvent.press(await screen.findByText("Sign out"));
  await waitFor(() => expect(mem.size).toBe(0));
  expect(fetchImpl).toHaveBeenCalledTimes(1); // the revoke of this device
});
