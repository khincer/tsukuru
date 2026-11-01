import { fireEvent, render, screen, waitFor } from "@testing-library/react-native";
import { Pressable, Text } from "react-native";

import Pair from "../app/pair";
import { SessionProvider, SIGNED_OUT_NOTICE, useSession } from "../session/SessionProvider";
import { mem, pairedSession } from "../../test/memstore";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => ({ randomUUID: () => "uuid-1" }));

const CODE = "SENTINEL-CODE-42";
const LINK = `https://node.example/#code=${CODE}`;
const PLACEHOLDER = "Paste the pairing link";

const exchangeOk = () =>
  jest.fn(async () => new Response(JSON.stringify({ id: "dev-9", name: "Phone", credential: "tok-NEW" }), { status: 200 }));

// the whole rendered tree as one string: the code must not be in it, as text or as a field value
const tree = () => JSON.stringify(screen.toJSON());

beforeEach(() => mem.clear());

it("exchanges the pasted link, clears the field at once, and never renders the code", async () => {
  const fetchImpl = exchangeOk();
  await render(
    <SessionProvider fetchImpl={fetchImpl as unknown as typeof fetch}>
      <Pair />
    </SessionProvider>,
  );
  const input = await screen.findByPlaceholderText(PLACEHOLDER);
  expect(input.props.secureTextEntry).toBe(true); // masked while typing
  await fireEvent.changeText(input, LINK);
  await fireEvent.press(screen.getByText("Pair"));

  await waitFor(() => expect(mem.get("credential")).toBe("tok-NEW"));
  expect(JSON.parse((fetchImpl.mock.calls[0] as unknown as [string, RequestInit])[1].body as string)).toEqual({ code: CODE });
  expect(screen.getByPlaceholderText(PLACEHOLDER).props.value).toBe("");
  expect(tree()).not.toContain(CODE);
});

it("shows a fixed message for a link that is not valid, without echoing it", async () => {
  const fetchImpl = exchangeOk();
  await render(
    <SessionProvider fetchImpl={fetchImpl as unknown as typeof fetch}>
      <Pair />
    </SessionProvider>,
  );
  const input = await screen.findByPlaceholderText(PLACEHOLDER);
  await fireEvent.changeText(input, `http://node.example/#code=${CODE}`);
  await fireEvent.press(screen.getByText("Pair"));

  expect(await screen.findByText("Use the https link shown by your Tsukuru Node.")).toBeTruthy();
  expect(fetchImpl).not.toHaveBeenCalled();
  expect(screen.getByPlaceholderText(PLACEHOLDER).props.value).toBe("");
  expect(tree()).not.toContain(CODE);
});

it("shows the fixed notice after the Node refuses the stored credential", async () => {
  pairedSession();
  function Expire() {
    const { expire } = useSession();
    return (
      <Pressable onPress={() => void expire()}>
        <Text>refused</Text>
      </Pressable>
    );
  }
  await render(
    <SessionProvider fetchImpl={exchangeOk() as unknown as typeof fetch}>
      <Expire />
      <Pair />
    </SessionProvider>,
  );
  expect(screen.queryByText(SIGNED_OUT_NOTICE)).toBeNull(); // paired: no notice yet
  await fireEvent.press(await screen.findByText("refused"));
  expect(await screen.findByText(SIGNED_OUT_NOTICE)).toBeTruthy();
  expect(mem.size).toBe(0);
});
