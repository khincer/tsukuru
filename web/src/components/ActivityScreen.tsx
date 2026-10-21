import type { components } from '../api/schema'
import { sessionHref } from '../route'
import { chronicle, Feed } from './SessionScreen'

type Session = components['schemas']['Session']
type Event = components['schemas']['Event']

// The whole folded log, all sessions, oldest first. It adds no fetch and no state: the Shell already
// holds the events, and the session screen's own chronicle does the dedupe and the ordering. A row links
// to its session only when the client holds it; otherwise the label is plain text.
export function ActivityScreen({ sessions, events }: { sessions: Session[]; events: Event[] }) {
  const source = (e: Event) => {
    const s = sessions.find((x) => x.id === e.session_id)
    return s ? (
      <a className="link" href={sessionHref(s.id)}>
        {s.title || s.id}
      </a>
    ) : (
      'Node'
    )
  }
  return (
    <section className="activity-screen">
      <h2 className="project-name">Activity</h2>
      <Feed rows={chronicle(events)} source={source} />
    </section>
  )
}
