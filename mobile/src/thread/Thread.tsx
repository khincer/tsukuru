import { useState, type ReactNode } from "react";
import { Pressable, ScrollView, StyleSheet, Text, View } from "react-native";

import { clock, hourGroups, type Part, type StoryRow } from "./chronicle";
import { at, hourMarks, laneSentence, place, type Lane } from "./lanes";
import { color, MONO } from "./theme";

// The "Thread" pieces the project screen and the home share (design.md §9), the mobile form of
// web/src/components/Thread.tsx: a time lane and the chronicle told in sentences. Presentational
// only; every value comes from lanes.ts and chronicle.ts and is rendered as Text.

const iso = (ms: number) => new Date(ms).toISOString();
const pct = (n: number) => `${n}%`;

// A label near the right edge is anchored there, so it never runs off the track.
const markStyle = (left: number) => (left > 80 ? { right: pct(Math.round((100 - left) * 1000) / 1000) } : { left: pct(left) });

export function LaneAxis({ now }: { now: number }) {
  return (
    <View style={styles.axis} importantForAccessibility="no-hide-descendants" accessibilityElementsHidden>
      {hourMarks(now).map((m) => (
        <Text key={m} style={[styles.axisMark, markStyle(at(m, now))]}>
          {clock(iso(m))}
        </Text>
      ))}
    </View>
  );
}

// One image to a screen reader, named by the sentence that says what it shows. A bar is placed from
// its right edge, so its minimum width (wait 4, work 3) grows back in time and never passes now.
export function LaneTrack({ lane, now, name }: { lane: Lane; now: number; name: string }) {
  return (
    <View accessible accessibilityRole="image" accessibilityLabel={laneSentence(name, lane)} style={styles.track}>
      {hourMarks(now).map((m) => (
        <View key={m} testID="lane-grid" style={[styles.grid, { left: pct(at(m, now)) }]} />
      ))}
      {lane.busy.map((s) => {
        const p = place(s, now);
        return <View key={`b${s.start}`} testID="lane-work" style={[styles.work, { right: pct(p.right), width: pct(p.width) }]} />;
      })}
      {lane.waiting.map((s) => {
        const p = place(s, now);
        return <View key={`w${s.start}`} testID="lane-wait" style={[styles.wait, { right: pct(p.right), width: pct(p.width) }]} />;
      })}
      {lane.prompts.map((t, i) => (
        <View key={`p${t}-${i}`} testID="lane-tick" style={[styles.tick, { left: pct(at(t, now)) }]} />
      ))}
      <View testID="lane-now" style={styles.now} />
    </View>
  );
}

export function LaneLegend() {
  return (
    <View style={styles.legend}>
      <View style={styles.legendItem}>
        <View style={[styles.key, styles.keyWork]} />
        <Text style={styles.small}>working</Text>
      </View>
      <View style={styles.legendItem}>
        <View style={[styles.key, styles.keyWait]} />
        <Text style={styles.small}>waiting on you</Text>
      </View>
      <View style={styles.legendItem}>
        <View style={[styles.key, styles.keyTick]} />
        <Text style={styles.small}>your prompt</Text>
      </View>
    </View>
  );
}

export type Chip = { id: string; label: string };

// One selection for the chips and the lanes: null is All.
export function Chips({ chips, selected, onSelect }: { chips: Chip[]; selected: string | null; onSelect: (id: string | null) => void }) {
  const chip = (id: string | null, label: string) => {
    const on = selected === id;
    return (
      <Pressable
        key={id ?? ""}
        accessibilityRole="button"
        accessibilityState={{ selected: on }}
        onPress={() => onSelect(id === null || on ? null : id)}
        style={[styles.chip, on ? styles.chipOn : null]}
      >
        <Text style={on ? styles.chipTextOn : styles.chipText}>{label}</Text>
      </Pressable>
    );
  };
  return (
    <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.chips}>
      {chip(null, "All")}
      {chips.map((c) => chip(c.id, c.label))}
    </ScrollView>
  );
}

export function Sentence({ parts }: { parts: Part[] }) {
  return (
    <>
      {parts.map((p, i) => (
        <Text key={i} style={p.kind === "who" ? styles.who : p.kind === "code" ? styles.code : undefined}>
          {p.text}
        </Text>
      ))}
    </>
  );
}

// How much of the chronicle shows before the operator asks for more.
export const LATEST = 12;

export function ChronicleList({
  rows,
  now,
  who,
  above,
  onOpen,
}: {
  /** Ascending, as storyRows returns them. */
  rows: StoryRow[];
  now: number;
  /** The muted word naming where the row came from (the session's provider). */
  who: (row: StoryRow) => string;
  /** A word before it (the home's project name). */
  above?: (row: StoryRow) => string | undefined;
  onOpen: (sessionId: string) => void;
}) {
  const [all, setAll] = useState(false);
  if (rows.length === 0) return <Text style={styles.small}>Nothing has happened yet.</Text>;
  const hidden = all ? 0 : Math.max(0, rows.length - LATEST);
  return (
    <View>
      {hourGroups(rows.slice(hidden), now).map((g) => (
        <View key={g.key} style={styles.group}>
          <Text accessibilityRole="header" style={styles.hour}>
            {g.label}
          </Text>
          {g.rows.map((r) => {
            const from = [above?.(r), who(r)].filter(Boolean).join(" · ");
            return (
              <Pressable key={r.key} testID="chron-row" accessibilityRole="link" onPress={() => onOpen(r.sessionId)} style={styles.row}>
                <View style={styles.rowHead}>
                  <Text testID="chron-time" numberOfLines={1} style={styles.time}>
                    {clock(r.ts)}
                  </Text>
                  <Text style={styles.small} numberOfLines={1}>
                    {from}
                  </Text>
                </View>
                <Text testID="chron-text" style={styles.text}>
                  <Sentence parts={r.parts} />
                </Text>
                {r.outcome ? (
                  <Text style={[styles.small, r.outcome.tone === "accent" ? styles.accent : r.outcome.tone === "rust" ? styles.rust : null]}>
                    {r.outcome.text}
                  </Text>
                ) : null}
              </Pressable>
            );
          })}
        </View>
      ))}
      {hidden > 0 ? (
        <Pressable accessibilityRole="button" onPress={() => setAll(true)} style={styles.earlier}>
          <Text style={styles.text}>{`Show ${hidden} earlier`}</Text>
        </Pressable>
      ) : null}
    </View>
  );
}

// A titled region of the thread: a heading, then what it holds. `waiting` is the one accent boundary.
export function Region({ title, waiting, boxed, children }: { title?: string; waiting?: boolean; boxed?: boolean; children: ReactNode }) {
  return (
    <View style={[styles.region, boxed ? styles.boxed : null, waiting ? styles.waiting : null]} accessibilityLabel={title}>
      {title ? (
        <Text accessibilityRole="header" style={styles.regionTitle}>
          {title}
        </Text>
      ) : null}
      {children}
    </View>
  );
}

export const styles = StyleSheet.create({
  region: { marginHorizontal: 16, marginBottom: 24, gap: 8 },
  boxed: { padding: 16, borderWidth: 1, borderColor: color.border, borderRadius: 10, backgroundColor: color.surface },
  waiting: { paddingVertical: 16, borderWidth: 1, borderColor: color.accent, borderRadius: 10, backgroundColor: color.surface },
  regionTitle: { fontSize: 15, fontWeight: "600", color: color.text },
  small: { fontSize: 12, color: color.muted },
  accent: { color: color.accent },
  rust: { color: color.delInk },
  text: { fontSize: 14, color: color.text },
  axis: { height: 16, position: "relative", marginTop: 4 },
  axisMark: { position: "absolute", top: 0, fontSize: 11, fontFamily: MONO, color: color.subtle },
  track: { height: 24, position: "relative", overflow: "hidden" },
  grid: { position: "absolute", top: 0, bottom: 0, width: 1, backgroundColor: color.border },
  now: { position: "absolute", top: 0, bottom: 0, right: 0, width: 1, backgroundColor: color.text },
  work: { position: "absolute", top: 9, height: 6, minWidth: 3, borderRadius: 3, backgroundColor: color.work },
  wait: { position: "absolute", top: 3, height: 18, minWidth: 4, borderRadius: 3, backgroundColor: color.accent },
  tick: { position: "absolute", top: 1, bottom: 1, width: 2, marginLeft: -1, backgroundColor: color.text },
  legend: { flexDirection: "row", flexWrap: "wrap", gap: 16, marginTop: 8 },
  legendItem: { flexDirection: "row", alignItems: "center", gap: 8 },
  key: { borderRadius: 3 },
  keyWork: { width: 16, height: 6, backgroundColor: color.work },
  keyWait: { width: 16, height: 12, backgroundColor: color.accent },
  keyTick: { width: 2, height: 12, borderRadius: 0, backgroundColor: color.text },
  chips: { gap: 8, paddingVertical: 4 },
  chip: { minHeight: 44, minWidth: 44, justifyContent: "center", paddingHorizontal: 12, borderWidth: 1, borderColor: color.border, borderRadius: 8 },
  chipOn: { borderColor: color.text, backgroundColor: color.surface },
  chipText: { fontSize: 13, color: color.muted },
  chipTextOn: { fontSize: 13, color: color.text },
  group: { marginTop: 12 },
  hour: { fontSize: 12, fontFamily: MONO, color: color.subtle, marginBottom: 4 },
  row: { minHeight: 44, paddingVertical: 8, gap: 2, borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: color.border },
  rowHead: { flexDirection: "row", alignItems: "baseline", gap: 12 },
  time: { fontSize: 12, fontFamily: MONO, color: color.subtle },
  who: { fontWeight: "600" },
  code: { fontFamily: MONO, fontSize: 13, backgroundColor: color.surface2 },
  earlier: { minHeight: 44, justifyContent: "center", marginTop: 8 },
});
