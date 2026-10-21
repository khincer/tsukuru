import type { components } from '../api/schema'
import { sessionHref } from '../route'
import { Approvals } from './SessionScreen'

type Session = components['schemas']['Session']
type Event = components['schemas']['Event']
type Approval = components['schemas']['Approval']

// The inbox: every pending approval of the snapshot the Shell holds, grouped by session. It adds no
// fetch and no state of its own. Each held session mounts the session screen's own Approvals, so the
// reply flow, the in-flight lock (per session group here) and the notes that outlive a refetched card
// are that one implementation, not a second one.
export function ApprovalsScreen({
  sessions,
  approvals,
  events,
  refetch,
}: {
  sessions: Session[]
  approvals: Approval[]
  events: Event[]
  refetch: () => void
}) {
  // A pending approval whose session has not landed yet cannot get a card (the card needs the session's
  // project and directory), so it is counted in a line instead of being hidden or guessed at.
  const orphans = approvals.filter((a) => !sessions.some((s) => s.id === a.session_id)).length
  return (
    <section className="approvals-screen">
      <h2 className="project-name">Approvals</h2>
      {approvals.length === 0 ? <p className="meta">No pending approvals</p> : null}
      {sessions.map((s) => (
        <Approvals
          key={s.id}
          rows={approvals.filter((a) => a.session_id === s.id)}
          session={s}
          events={events}
          refetch={refetch}
          title={
            <a className="link" href={sessionHref(s.id)}>
              {s.title || s.id}
            </a>
          }
        />
      ))}
      {orphans > 0 ? <p className="meta">{orphans} pending for a session not loaded yet</p> : null}
    </section>
  )
}
