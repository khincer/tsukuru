import { fireEvent, render, screen, within } from "@testing-library/react-native";
import { StyleSheet } from "react-native";

import { NOW, askedAt, promptAt, statusAt } from "../../test/events";
import { laneOf } from "./lanes";
import { storyRows } from "./chronicle";
import { Chips, ChronicleList, LaneAxis, LaneLegend, LaneTrack } from "./Thread";

const SESSIONS = [
  { id: "s1", project_id: "x", directory: "/w", title: "fix login", updated: 0, provider: "claude", project: "p1", status: "idle" as const },
];
const flat = (node: { props: { style?: unknown } }) => StyleSheet.flatten(node.props.style as never) as Record<string, unknown>;

it("a track draws work, a wait and a prompt from the right edge, with minimum widths, as one labelled image", async () => {
  const lane = laneOf(
    [promptAt(1, 60, "go"), statusAt(2, 60, "busy"), askedAt(3, 0.2, "per_w")],
    "s1",
    { now: NOW, busyNow: true, pending: new Set(["per_w"]) },
  );
  await render(<LaneTrack lane={lane} now={NOW} name="Claude, fix login" />);
  const track = screen.getByLabelText("Claude, fix login: worked 1 h, waited on you under a minute, 1 prompt in the last 2 hours.");
  expect(track.props.accessibilityRole).toBe("image");
  const work = flat(within(track).getByTestId("lane-work"));
  expect(work).toMatchObject({ right: "0%", width: "50%", minWidth: 3, position: "absolute" });
  expect(work.left).toBeUndefined();
  const wait = flat(within(track).getByTestId("lane-wait"));
  expect(wait).toMatchObject({ right: "0%", minWidth: 4 });
  expect(parseFloat(String(wait.width))).toBeLessThan(1);
  expect(flat(within(track).getByTestId("lane-tick")).left).toBe("50%");
  expect(within(track).getByTestId("lane-now")).toBeTruthy();
  expect(within(track).getAllByTestId("lane-grid").length).toBeGreaterThanOrEqual(2);
});

it("the axis labels whole hours of the reader's clock; the legend names the three marks", async () => {
  await render(
    <>
      <LaneAxis now={NOW} />
      <LaneLegend />
    </>,
  );
  // the screen's text is whitespace-normalised, and some locales put a narrow space before "p. m."
  const clock = (ms: number) => new Date(ms).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" }).replace(/\s+/g, " ");
  const hour = new Date(NOW);
  hour.setMinutes(0, 0, 0);
  // hidden from a screen reader: the track's own sentence already says when
  expect(screen.getByText(clock(hour.getTime()), { includeHiddenElements: true })).toBeTruthy();
  expect(screen.queryByText(clock(hour.getTime()))).toBeNull();
  for (const word of ["working", "waiting on you", "your prompt"]) expect(screen.getByText(word)).toBeTruthy();
});

it("chips are one selection: All, then each choice, pressed state on the chosen one", async () => {
  const picks: Array<string | null> = [];
  const { rerender } = await render(
    <Chips chips={[{ id: "a", label: "Alpha" }]} selected={null} onSelect={(id) => picks.push(id)} />,
  );
  expect(screen.getByRole("button", { name: "All" }).props.accessibilityState).toMatchObject({ selected: true });
  await fireEvent.press(screen.getByRole("button", { name: "Alpha" }));
  await rerender(<Chips chips={[{ id: "a", label: "Alpha" }]} selected="a" onSelect={(id) => picks.push(id)} />);
  expect(screen.getByRole("button", { name: "Alpha" }).props.accessibilityState).toMatchObject({ selected: true });
  await fireEvent.press(screen.getByRole("button", { name: "Alpha" }));
  expect(picks).toEqual(["a", null]);
});

it("the chronicle groups by hour, newest first, one line per row, and a row opens its session", async () => {
  const opened: string[] = [];
  const rows = storyRows([promptAt(1, 70, "first"), askedAt(2, 10, "p", { action: "Bash", resources: ["npm test"] })], {
    sessions: SESSIONS,
    pending: new Set(["p"]),
  });
  await render(<ChronicleList rows={rows} now={NOW} who={() => "Claude"} onOpen={(id) => opened.push(id)} />);
  const texts = screen.getAllByTestId("chron-text");
  expect(texts).toHaveLength(2);
  expect(texts[0]).toHaveTextContent("Claude asked to run npm test");
  expect(texts[1]).toHaveTextContent("You asked “first”");
  expect(screen.getByText("◐ Waiting")).toBeTruthy();
  const time = within(screen.getAllByTestId("chron-row")[0]!).getByTestId("chron-time");
  expect(time.props.numberOfLines).toBe(1);
  expect(screen.getAllByRole("header").length).toBeGreaterThanOrEqual(1);
  await fireEvent.press(screen.getAllByTestId("chron-row")[0]!);
  expect(opened).toEqual(["s1"]);
});

it("the chronicle shows the latest rows and the rest on request; an empty one says so", async () => {
  const rows = storyRows(
    Array.from({ length: 15 }, (_, i) => promptAt(i + 1, 60 - i, `p${i + 1}`)),
    { sessions: SESSIONS, pending: new Set() },
  );
  const { unmount } = await render(<ChronicleList rows={rows} now={NOW} who={() => "Claude"} onOpen={() => {}} />);
  expect(screen.getAllByTestId("chron-row")).toHaveLength(12);
  await fireEvent.press(screen.getByRole("button", { name: "Show 3 earlier" }));
  expect(screen.getAllByTestId("chron-row")).toHaveLength(15);
  await unmount();
  await render(<ChronicleList rows={[]} now={NOW} who={() => ""} onOpen={() => {}} />);
  expect(screen.getByText("Nothing has happened yet.")).toBeTruthy();
});
