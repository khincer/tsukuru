import { useState } from 'react'
import type { components } from '../api/schema'
import { addHref, projectHref, sessionHref } from '../route'
import { duration, laneOf, merge, total, unionLanes, type Lane } from '../state/lanes'
import { storyRows, type StoryRow } from './chronicleModel'
import { PlusIcon, providerLabel } from './icons'
import { plural, projectViews, type ProjectView, type Status } from './projectModel'
import { NOTHING_WAITED, waitingNow, WaitingRail } from './ProjectScreens'
import { Approvals, clock } from './SessionScreen'
import { Chips, ChronicleList, LaneAxis, LaneLegend, LaneTrack, type Chip } from './Thread'

type Session = components['schemas']['Session']
type Approval = components['schemas']['Approval']
type Event = components['schemas']['Event']
type ProjectSummary = components['schemas']['ProjectSummary']

// How many approvals the home answers in place: enough to clear the common case without leaving the
// screen, never the inbox itself.
const SHOWN = 2

const RANK = { large: 0, wide: 1, small: 2 } as const

// Session.updated is the provider's clock: milliseconds, or seconds when small enough (projectModel.age).
const updatedMs = (s: Session) => (s.updated < 1e11 ? s.updated * 1000 : s.updated)

// design.md 9: the home is the same thread as a project screen, one level up. One lane per registered
// project (the union of its sessions), the chronicle across projects, and a rail with what waits on
// the operator and what is working now. The DOM order is the one-column order, waiting first.
export function ProjectsHome({
  projects,
  sessions,
  status,
  approvals,
  events,
  refetch,
  now = Date.now(),
}: {
  projects: ProjectSummary[]
  sessions: Session[]
  status: Status
  approvals: Approval[]
  events: Event[]
  /** Re-read the pending snapshot after a reply. */
  refetch: () => void
  /** The end of the lanes' window. */
  now?: number
}) {
  const [selected, setSelected] = useState<string | null>(null)
  const known = new Map(projects.map((p) => [p.id, p]))
  const isBusy = (s: Session) => (status[s.id]?.value ?? s.status) === 'busy'
  const pendingOf = new Map<string, Set<string>>()
  for (const a of approvals) pendingOf.set(a.session_id, (pendingOf.get(a.session_id) ?? new Set()).add(a.permission_id))

  const sessionLanes = new Map<string, Lane>()
  for (const s of sessions) {
    if (s.project && known.has(s.project)) {
      sessionLanes.set(s.id, laneOf(events, s.id, { now, busyNow: isBusy(s), pending: pendingOf.get(s.id) ?? new Set() }))
    }
  }
  const members = sessions.filter((s) => sessionLanes.has(s.id))
  const member = new Map(members.map((s) => [s.id, s]))
  const story = storyRows(events, { sessions: members, pending: new Set(approvals.map((a) => a.permission_id)) })

  // The latest thing the client saw of a project: its last chronicle row, else its sessions' own clock.
  const latest = new Map<string, number>()
  for (const r of story) {
    const p = member.get(r.sessionId)?.project
    const t = Date.parse(r.ts)
    if (p && !Number.isNaN(t)) latest.set(p, Math.max(latest.get(p) ?? 0, t))
  }
  const recency = (v: ProjectView) =>
    Math.max(latest.get(v.project.id) ?? 0, ...v.sessions.map(updatedMs))
  const views = projectViews(projects, sessions, status, approvals).sort(
    (a, b) => RANK[a.size] - RANK[b.size] || recency(b) - recency(a),
  )

  const mine = approvals.filter((a) => a.project !== null && known.has(a.project))
  const waitingSessions = new Set(mine.map((a) => a.session_id))
  // a session with a pending approval is waiting on the operator, not working
  const working = members.filter((s) => isBusy(s) && !pendingOf.has(s.id))
  const lanes = views.map((v) => ({
    view: v,
    lane: unionLanes(v.sessions.flatMap((s) => (sessionLanes.has(s.id) ? [sessionLanes.get(s.id)!] : []))),
  }))
  const waitedBy = lanes.map((l) =>
    l.view.sessions.reduce((n, s) => n + total(merge(sessionLanes.get(s.id)?.waiting ?? [])), 0),
  )
  const waited = waitedBy.reduce((n, m) => n + m, 0)
  const waitedIn = waitedBy.filter((m) => m > 0).length
  const firstWaiting = views.find((v) => v.approvals.length > 0)?.project.name

  const withRows = new Set(story.map((r) => member.get(r.sessionId)?.project))
  const chips: Chip[] = projects.filter((p) => withRows.has(p.id)).map((p) => ({ id: p.id, label: p.name }))
  const projectOf = (r: StoryRow) => known.get(member.get(r.sessionId)?.project ?? '')
  const shown = selected === null ? story : story.filter((r) => projectOf(r)?.id === selected)
  const pick = (id: string | null) => setSelected((cur) => (id === null || cur === id ? null : id))

  // The first approvals that have a loaded session get a card; every member session stays mounted so a
  // reply's note outlives the card the refetch removes.
  const held = new Set(members.map((s) => s.id))
  const answerable = mine.filter((a) => held.has(a.session_id)).slice(0, SHOWN)
  const more = mine.length - answerable.length

  return (
    <section className="home">
      <div className="project-head">
        <div>
          <h2 className="page-title serif thread-title">Projects</h2>
          <p className="project-summary">
            <span>{plural(projects.length, 'project', 'projects')}</span>
            {waitingSessions.size > 0 ? (
              <>
                {' · '}
                <span className="count">{`◐ ${waitingSessions.size} waiting on you`}</span>
              </>
            ) : null}
            {working.length > 0 ? (
              <>
                {' · '}
                <span>{`● ${working.length} working`}</span>
              </>
            ) : null}
          </p>
        </div>
        <a className="button button--filled" href={addHref}>
          <PlusIcon />
          <span>Add project</span>
        </a>
      </div>
      <div className="thread">
        <WaitingRail
          live={mine.length > 0}
          orphans={0}
          rail={
            <>
              {members.map((s) => {
                const p = known.get(s.project ?? '')!
                return (
                  <Approvals
                    key={s.id}
                    rows={answerable.filter((a) => a.session_id === s.id)}
                    session={s}
                    events={events}
                    refetch={refetch}
                    projectName={p.name}
                    title={
                      <>
                        <a className="link" href={projectHref(p.id)}>
                          {p.name}
                        </a>
                        <span aria-hidden="true"> · </span>
                        <a className="link" href={sessionHref(s.id)}>
                          {s.title || s.id}
                        </a>
                      </>
                    }
                  />
                )
              })}
              {mine.length > 0 ? (
                <p className="meta">
                  {more > 0 ? `${more} more waiting. ` : null}
                  <a className="link" href="#/approvals">
                    Approvals inbox
                  </a>
                </p>
              ) : null}
            </>
          }
        />
        <div className="thread-main">
          <section className="region lanes" aria-label="Across your projects, last 2 hours">
            <h3 className="region-title">Across your projects, last 2 hours</h3>
            <p className="lanes-summary">
              <span>
                {waited > 0
                  ? `Agents waited on you ${duration(waited)} in ${plural(waitedIn, 'project', 'projects')}.`
                  : NOTHING_WAITED}
              </span>
              {waitingSessions.size === 1 && firstWaiting !== undefined ? (
                <span className="lanes-now">{`One is waiting now, in ${firstWaiting}.`}</span>
              ) : waitingSessions.size > 0 ? (
                <span className="lanes-now">{waitingNow(waitingSessions.size)}</span>
              ) : null}
            </p>
            <LaneAxis now={now} />
            <ul className="lane-list">
              {lanes.map(({ view, lane }) => (
                <li key={view.project.id}>
                  <ProjectLane
                    view={view}
                    lane={lane}
                    now={now}
                    working={view.sessions.filter((s) => isBusy(s) && !view.waitingIds.has(s.id)).length}
                  />
                </li>
              ))}
            </ul>
            <LaneLegend />
          </section>
          <section className="chronicle" aria-label="Chronicle">
            <div className="chronicle-head">
              <h3 className="region-title">Chronicle</h3>
              {chips.length > 0 ? <Chips chips={chips} selected={selected} onSelect={pick} /> : null}
            </div>
            <ChronicleList
              key={selected ?? ''}
              rows={shown}
              now={now}
              who={(r) => providerLabel(member.get(r.sessionId)?.provider ?? '')}
              above={(r) => {
                const p = projectOf(r)
                return p ? <a href={projectHref(p.id)}>{p.name}</a> : null
              }}
            />
          </section>
        </div>
        <div className="thread-rail">
          {working.length > 0 ? (
            <section className="working-now" aria-label="Working now">
              <h3 className="region-title">Working now</h3>
              <ul className="working-list">
                {working.map((s) => {
                  const since = sessionLanes.get(s.id)?.busySince
                  return (
                    <li key={s.id}>
                      <a className="working-row" href={sessionHref(s.id)}>
                        <span className="working-meta">
                          <span>{`${known.get(s.project ?? '')?.name ?? ''} · ${providerLabel(s.provider)}`}</span>
                          <span className="working-for">
                            {since === undefined ? '● Working' : `● ${duration(now - since)}`}
                          </span>
                        </span>
                        {/* text, never markup: the title is whatever the provider put there */}
                        <span className="working-title">{s.title || s.id}</span>
                      </a>
                    </li>
                  )
                })}
              </ul>
            </section>
          ) : null}
        </div>
      </div>
    </section>
  )
}

function ProjectLane({ view, lane, now, working }: { view: ProjectView; lane: Lane; now: number; working: number }) {
  const { project } = view
  const words: Array<{ text: string; live: boolean }> = []
  if (view.waitingIds.size > 0) words.push({ text: `◐ ${view.waitingIds.size} waiting`, live: true })
  if (working > 0) words.push({ text: `● ${working} working`, live: true })
  if (words.length === 0) {
    words.push({ text: lane.idleSince === undefined ? '○ idle' : `○ idle since ${clock(new Date(lane.idleSince).toISOString())}`, live: false })
  }
  return (
    <a className="lane" href={projectHref(project.id)}>
      <span className="lane-label">
        {/* text, never markup: the name is the operator's */}
        <span className="lane-title lane-title--project">{project.name}</span>
        <span className="lane-meta">
          <span>{plural(view.sessions.length, 'session', 'sessions')}</span>
          {words.map((w) => (
            <span className="lane-state" key={w.text} {...(w.live ? { 'data-live': 'true' } : {})}>
              {w.text}
            </span>
          ))}
        </span>
      </span>
      {view.sessions.length === 0 ? (
        <span className="lane-empty">No agent has worked here yet.</span>
      ) : (
        <LaneTrack lane={lane} now={now} name={project.name} />
      )}
    </a>
  )
}
