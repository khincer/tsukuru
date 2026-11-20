import { useState, type ReactNode } from 'react'
import { sessionHref } from '../route'
import { at, hourMarks, laneSentence, place, type Lane } from '../state/lanes'
import { hourGroups, type Part, type StoryRow } from './chronicleModel'
import { clock } from './SessionScreen'

// The "Thread" pieces the project screen and the home share: a time lane per agent (or per project)
// and the chronicle told in sentences. Presentational only: every value is computed by state/lanes.ts
// and chronicleModel.ts, and every string is rendered as text.

const iso = (ms: number) => new Date(ms).toISOString()

/** The hour labels above the tracks. The first column keeps the label column's width. */
export function LaneAxis({ now }: { now: number }) {
  return (
    <div className="lane-axis" aria-hidden="true">
      <span className="lane-axis-gutter" />
      <span className="lane-axis-track">
        {hourMarks(now).map((m) => (
          <span className="lane-axis-mark" key={m} style={{ left: `${at(m, now)}%` }}>
            {clock(iso(m))}
          </span>
        ))}
      </span>
    </div>
  )
}

// The track is one image to a screen reader, named by the sentence that says what it shows. The
// computed positions are the only inline styles in the client: a place on a time axis has no class to
// come from. Bars are anchored at their right edge so the stylesheet's minimum width never passes now.
export function LaneTrack({ lane, now, name }: { lane: Lane; now: number; name: string }) {
  return (
    <span className="lane-track" role="img" aria-label={laneSentence(name, lane)}>
      {hourMarks(now).map((m) => (
        <span className="lane-grid" key={m} style={{ left: `${at(m, now)}%` }} />
      ))}
      {lane.busy.map((s) => {
        const p = place(s, now)
        return <span className="lane-work" key={`b${s.start}`} style={{ right: `${p.right}%`, width: `${p.width}%` }} />
      })}
      {lane.waiting.map((s) => {
        const p = place(s, now)
        return <span className="lane-wait" key={`w${s.start}`} style={{ right: `${p.right}%`, width: `${p.width}%` }} />
      })}
      {lane.prompts.map((t, i) => (
        <span className="lane-tick" key={`p${t}-${i}`} style={{ left: `${at(t, now)}%` }} />
      ))}
      <span className="lane-now" />
    </span>
  )
}

export function LaneLegend() {
  return (
    <ul className="lane-legend" aria-label="Legend">
      <li>
        <span className="lane-key lane-key--work" aria-hidden="true" />
        working
      </li>
      <li>
        <span className="lane-key lane-key--wait" aria-hidden="true" />
        waiting on you
      </li>
      <li>
        <span className="lane-key lane-key--tick" aria-hidden="true" />
        your prompt
      </li>
    </ul>
  )
}

export interface Chip {
  id: string
  label: string
}

// One selection for the chips and the lanes: null is All.
export function Chips({
  chips,
  selected,
  onSelect,
}: {
  chips: Chip[]
  selected: string | null
  onSelect: (id: string | null) => void
}) {
  return (
    <div className="chips" role="group" aria-label="Show">
      <button type="button" className="chip" aria-pressed={selected === null} onClick={() => onSelect(null)}>
        All
      </button>
      {chips.map((c) => (
        <button
          type="button"
          className="chip"
          key={c.id}
          aria-pressed={selected === c.id}
          onClick={() => onSelect(selected === c.id ? null : c.id)}
        >
          {c.label}
        </button>
      ))}
    </div>
  )
}

export function Sentence({ parts }: { parts: Part[] }) {
  return (
    <>
      {parts.map((p, i) =>
        p.kind === 'who' ? (
          <strong key={i}>{p.text}</strong>
        ) : p.kind === 'code' ? (
          <code key={i}>{p.text}</code>
        ) : (
          <span key={i}>{p.text}</span>
        ),
      )}
    </>
  )
}

// How much of the chronicle shows before the operator asks for more: an hour or so, not the log.
export const LATEST = 12

export function ChronicleList({
  rows,
  now,
  who,
  above,
}: {
  /** Ascending, as storyRows returns them. */
  rows: StoryRow[]
  now: number
  /** The muted line naming where the row came from (the session's provider). */
  who: (row: StoryRow) => string
  /** A line above it (the home's project link). */
  above?: (row: StoryRow) => ReactNode
}) {
  const [all, setAll] = useState(false)
  if (rows.length === 0) return <p className="meta">Nothing has happened yet.</p>
  const hidden = all ? 0 : Math.max(0, rows.length - LATEST)
  const shown = rows.slice(hidden)
  return (
    <>
      {hourGroups(shown, now).map((g) => (
        <div className="chron-group" key={g.key}>
          <h4 className="chron-hour">{g.label}</h4>
          <ul className="chron-list">
            {g.rows.map((r) => (
              <li className="chron-row" key={r.key} {...(r.commandId ? { 'data-command': r.commandId } : {})}>
                <time className="chron-time" dateTime={r.ts}>
                  {clock(r.ts)}
                </time>
                <span className="chron-who">
                  {above ? <span className="chron-project">{above(r)}</span> : null}
                  <span>{who(r)}</span>
                </span>
                <a className="chron-text" href={sessionHref(r.sessionId)}>
                  <Sentence parts={r.parts} />
                </a>
                {r.outcome ? (
                  <span className="chron-outcome" {...(r.outcome.tone ? { 'data-tone': r.outcome.tone } : {})}>
                    {r.outcome.text}
                  </span>
                ) : null}
              </li>
            ))}
          </ul>
        </div>
      ))}
      {hidden > 0 ? (
        <button type="button" className="quiet chron-earlier" onClick={() => setAll(true)}>
          {`Show ${hidden} earlier`}
        </button>
      ) : null}
    </>
  )
}
