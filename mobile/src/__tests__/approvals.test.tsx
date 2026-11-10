import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react-native";

import ApprovalsScreen from "../app/(app)/approvals";
import { InboxProvider } from "../approvals/InboxProvider";
import { SessionProvider } from "../session/SessionProvider";
import { mem, pairedSession } from "../../test/memstore";
import { stubWebSocket, type MockWebSocket } from "../../test/mockws";

jest.mock("expo-secure-store", () => require("../../test/memstore"));
jest.mock("expo-crypto", () => {
  let n = 0;
  return { randomUUID: () => `key-${++n}` };
});
jest.mock("../stream/signals", () => ({ rnSignals: () => ({ subscribe: () => () => {} }) }));

const MARKUP = "<img src=x onerror=alert(1)>";
const TITLE = "<script>alert(2)</script>";

// Every element type in the rendered tree: markup-shaped text must not have become an element.
const types = (node: unknown): string[] => {
  if (Array.isArray(node)) return node.flatMap(types);
  if (typeof node !== "object" || node === null) return [];
  const n = node as { type: string; children?: unknown };
  return [n.type, ...types(n.children ?? [])];
};
const noMarkupElements = () => {
  const seen = types(screen.toJSON());
  expect(seen).toContain("Text");
  expect(seen).not.toContain("img");
  expect(seen).not.toContain("script");
  expect(seen).not.toContain("b");
};
const approval = (id: string, raw: Record<string, unknown> = {}, session = "s1", project: string | null = "a1") => ({
  permission_id: id,
  session_id: session,
  asked_seq: 1,
  raw,
  project,
});
// project_id is the provider's stamp: it names a held project on purpose, and must never place a card
const sessionOf = (id: string, title: string, project: string | null = "a1") => ({
  id,
  project_id: "b1",
  directory: "/work/" + id,
  title,
  updated: 1,
  provider: "claude",
  status: "idle",
  project,
});
const projectOf = (id: string, name: string) => ({ id, name, path: "/w/" + id, created_at: "2026-01-01T00:00:00Z", sessions: {}, waiting: 0, busy: 0 });
const reply = (state: string, reason?: string) => ({ command_id: "c1", state, ...(reason ? { reason } : {}) });
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
const event = (seq: number, type: string, extra: object = {}) =>
  JSON.stringify({ seq, ts: "2026-01-01T00:00:00Z", type, session_id: "s1", payload: {}, ...extra });

type Call = { url: string; method: string; headers: Record<string, string>; body?: string };

// A Node the test steers: what the snapshots say, and how a reply is answered.
function node() {
  const calls: Call[] = [];
  const world = {
    asOf: 5,
    approvals: [] as unknown[],
    sessions: [sessionOf("s1", "billing work"), sessionOf("s2", TITLE)] as unknown[],
    projects: [projectOf("a1", "billing"), projectOf("b1", "docs")] as unknown[],
    reply: async (): Promise<Response> => json(200, reply("ACKNOWLEDGED")),
  };
  const fetchImpl = jest.fn(async (url: string, init: RequestInit = {}) => {
    calls.push({ url, method: init.method ?? "GET", headers: (init.headers ?? {}) as Record<string, string>, body: init.body as string });
    if (url.endsWith("/approvals?state=pending")) return json(200, { as_of_seq: world.asOf, approvals: world.approvals });
    if (url.endsWith("/sessions")) return json(200, { as_of_seq: world.asOf, sessions: world.sessions });
    if (url.endsWith("/reply")) return world.reply();
    if (url.endsWith("/projects")) return json(200, { as_of_seq: world.asOf, projects: world.projects });
    throw new Error("unexpected " + url);
  });
  const count = (suffix: string) => calls.filter((c) => c.url.endsWith(suffix)).length;
  return { world, fetchImpl, calls, count };
}

async function open(n: ReturnType<typeof node>): Promise<MockWebSocket[]> {
  pairedSession();
  const sockets = stubWebSocket();
  await render(
    <SessionProvider fetchImpl={n.fetchImpl as unknown as typeof fetch}>
      <InboxProvider>
        <ApprovalsScreen />
      </InboxProvider>
    </SessionProvider>,
  );
  await waitFor(() => expect(sockets).toHaveLength(1));
  await act(async () => sockets[0]!.open());
  return sockets;
}

beforeEach(() => mem.clear());

it("groups pending approvals by session and shows provider text literally", async () => {
  const n = node();
  n.world.approvals = [
    approval("per_1", { command: MARKUP, reason: "<b>because</b>", cwd: "/work/s1", files: ["a.txt"] }),
    approval("per_2", { command: "rm -rf build" }, "s2"),
  ];
  await open(n);

  expect(await screen.findByText(MARKUP)).toBeTruthy(); // the action of per_1, as a string
  expect(screen.getByText("<b>because</b>")).toBeTruthy();
  expect(screen.getByText("Touches: /work/s1 a.txt")).toBeTruthy();
  expect(screen.getByText("Risk: routine")).toBeTruthy();
  expect(screen.getByText("billing work")).toBeTruthy(); // group heading from the sessions snapshot
  expect(screen.getByText("rm -rf build")).toBeTruthy();
  expect(screen.getByText("Risk: high (rm -rf)")).toBeTruthy(); // the risk marker, as words
  noMarkupElements(); // nothing was parsed as markup
});

it("a session title that looks like markup is a heading string too", async () => {
  const n = node();
  n.world.approvals = [approval("per_2", { command: "ls" }, "s2")];
  await open(n);
  expect(await screen.findByText(TITLE)).toBeTruthy(); // the title of s2
  noMarkupElements();
});

it("shows an empty state once the snapshot says nothing is waiting, not before", async () => {
  const n = node();
  await open(n);
  expect(await screen.findByText("No approvals are waiting.")).toBeTruthy();
});

it("Approve sends once with an Idempotency-Key; Reject sends reject with its own key", async () => {
  const n = node();
  n.world.approvals = [approval("per_1", { command: "ls" }), approval("per_2", { command: "pwd" })];
  await open(n);
  await fireEvent.press((await screen.findAllByText("Approve"))[0]!);
  await screen.findByText("Sent, awaiting the result.");
  await fireEvent.press(screen.getAllByText("Reject")[1]!);
  await waitFor(() => expect(n.count("/reply")).toBe(2));

  const [one, two] = n.calls.filter((c) => c.url.endsWith("/reply"));
  expect(one!.url).toBe("https://node.example/api/v1/approvals/per_1/reply");
  expect(one!.method).toBe("POST");
  expect(JSON.parse(one!.body!)).toEqual({ reply: "once" });
  expect(two!.url).toBe("https://node.example/api/v1/approvals/per_2/reply");
  expect(JSON.parse(two!.body!)).toEqual({ reply: "reject" });
  expect(one!.headers["Idempotency-Key"]).toMatch(/^key-\d+$/);
  expect(two!.headers["Idempotency-Key"]).toMatch(/^key-\d+$/);
  expect(one!.headers["Idempotency-Key"]).not.toBe(two!.headers["Idempotency-Key"]);
});

it("locks only the row being answered while its reply is in flight", async () => {
  const n = node();
  n.world.approvals = [approval("per_1", { command: "ls" }), approval("per_2", { command: "pwd" })];
  let release!: () => void;
  n.world.reply = () =>
    new Promise<Response>((resolve) => {
      release = () => resolve(json(200, reply("ACKNOWLEDGED")));
    });
  await open(n);
  await fireEvent.press((await screen.findAllByText("Approve"))[0]!);
  await waitFor(() => expect(n.count("/reply")).toBe(1));

  await fireEvent.press(screen.getAllByText("Approve")[0]!); // the same row again: ignored
  await fireEvent.press(screen.getAllByText("Reject")[0]!);
  expect(n.count("/reply")).toBe(1);

  await fireEvent.press(screen.getAllByText("Reject")[1]!); // the other row is free
  await waitFor(() => expect(n.count("/reply")).toBe(2));
  await act(async () => release());
});

it("the item leaves on the resolving event, which refetches only for the events that matter", async () => {
  const n = node();
  n.world.approvals = [approval("per_1", { command: "ls" })];
  const sockets = await open(n);
  await screen.findByText("ls");
  const baseline = n.count("/approvals?state=pending");

  await act(async () => sockets[0]!.message(event(6, "provider.session.status")));
  expect(n.count("/approvals?state=pending")).toBe(baseline); // a status frame cannot change the list

  n.world.approvals = [];
  n.world.asOf = 7;
  await act(async () => sockets[0]!.message(event(7, "provider.permission.replied", { payload: { permission_id: "per_1" } })));
  await waitFor(() => expect(screen.queryByText("ls")).toBeNull());
  expect(n.count("/approvals?state=pending")).toBe(baseline + 1);
  expect(screen.getByText("No approvals are waiting.")).toBeTruthy();
});

it("a 409 shows a fixed message, never the Node's text, and refreshes the list", async () => {
  const n = node();
  n.world.approvals = [approval("per_1", { command: "ls" })];
  n.world.reply = async () => json(409, { error: { code: "conflict", message: "SERVER-TEXT-409" } });
  await open(n);
  await fireEvent.press((await screen.findAllByText("Approve"))[0]!);
  const before = n.count("/approvals?state=pending");

  expect(await screen.findByText("This request changed before your answer arrived. The list was refreshed.")).toBeTruthy();
  expect(screen.queryByText(/SERVER-TEXT-409/)).toBeNull();
  await waitFor(() => expect(n.count("/approvals?state=pending")).toBeGreaterThan(before - 1));
  expect(screen.getAllByText("Approve")[0]).toBeTruthy(); // the row is unlocked again
});

it("an unreachable Node reads as a fixed message and the row can be answered again", async () => {
  const n = node();
  n.world.approvals = [approval("per_1", { command: "ls" })];
  n.world.reply = async () => {
    throw new TypeError("network SECRET-DETAIL");
  };
  await open(n);
  await fireEvent.press((await screen.findAllByText("Approve"))[0]!);
  expect(await screen.findByText("Could not reach the Node. Try again.")).toBeTruthy();
  expect(screen.queryByText(/SECRET-DETAIL/)).toBeNull();
});

it("a snapshot behind the log position it was requested at resets and reopens the stream", async () => {
  const n = node();
  n.world.approvals = [approval("per_1", { command: "ls" })];
  const sockets = await open(n);
  await screen.findByText("ls");
  await act(async () => sockets[0]!.message(event(9, "provider.session.status")));

  n.world.asOf = 2; // the Node's log is behind what this client has seen
  await act(async () => sockets[0]!.message(event(10, "provider.permission.asked", { payload: { permission_id: "per_9" } })));
  await waitFor(() => expect(sockets).toHaveLength(2));
  expect(sockets[0]!.closeCodes).toEqual([1000]);
});

const heads = () => screen.getAllByTestId("project-group").map((g) => within(g).getAllByText(/./)[0]!.props.children);

it("groups by Approval.project in the Node's project order, then Other folders; never hides one", async () => {
  const n = node();
  n.world.sessions = [sessionOf("s1", "billing work"), sessionOf("s2", "docs work", "b1"), sessionOf("s3", "loose", null)];
  n.world.approvals = [
    approval("per_1", { command: "in no project" }, "s3", null),
    approval("per_2", { command: "docs ask" }, "s2", "b1"),
    approval("per_3", { command: "billing ask" }, "s1", "a1"),
    approval("per_4", { command: "gone project" }, "s3", "zz"),
  ];
  await open(n);
  expect(await screen.findByText("billing ask")).toBeTruthy();
  await waitFor(() => expect(heads()).toEqual(["billing", "docs", "Other folders"]));

  // every approval has its card, in group order
  const all = screen.getAllByText(/ask$|in no project|gone project/).map((e) => e.props.children);
  expect(all).toEqual(["billing ask", "docs ask", "in no project", "gone project"]);
});

it("an approval whose session is not loaded yet still has its card, under the session id", async () => {
  const n = node();
  n.world.approvals = [approval("per_5", { command: "unloaded session" }, "s9", "a1")];
  await open(n);
  expect(await screen.findByText("unloaded session")).toBeTruthy();
  expect(screen.getByText("s9")).toBeTruthy();
  await waitFor(() => expect(heads()).toEqual(["billing"]));
});

it("when the projects cannot be read, every approval is under Other folders", async () => {
  const n = node();
  n.world.approvals = [approval("per_3", { command: "billing ask" }, "s1", "a1")];
  const real = n.fetchImpl.getMockImplementation()!;
  n.fetchImpl.mockImplementation(async (url: string, init?: RequestInit) =>
    url.endsWith("/projects") ? json(500, { error: { code: "internal", message: "x" } }) : real(url, init),
  );
  await open(n);
  expect(await screen.findByText("billing ask")).toBeTruthy();
  expect(heads()).toEqual(["Other folders"]);
});
