import type { components } from "../api/schema";
import { projectHref, sessionHref } from "../route";
import { FolderIcon } from "./icons";
import { Approvals } from "./SessionScreen";

type Session = components["schemas"]["Session"];
type Event = components["schemas"]["Event"];
type Approval = components["schemas"]["Approval"];
type ProjectSummary = components["schemas"]["ProjectSummary"];

const OTHER = "Other folders";

// The inbox: every pending approval of the snapshot the Shell holds, grouped by the Tsukuru project
// the Node put it in (Approval.project), in the Node's project order, then "Other folders" for an
// approval in no project or in one this client does not hold. Nothing is ever hidden: an agent waiting
// with no sign is the one failure this screen exists to prevent. Inside a group each held session
// mounts the session screen's own Approvals, so the reply flow, the in-flight lock (per session group)
// and the notes that outlive a refetched card are that one implementation, not a second one.
export function ApprovalsScreen({
  projects,
  sessions,
  approvals,
  events,
  refetch,
}: {
  projects: ProjectSummary[];
  sessions: Session[];
  approvals: Approval[];
  events: Event[];
  refetch: () => void;
}) {
  const known = new Set(projects.map((p) => p.id));
  const groupOf = (project: string | null | undefined) =>
    project && known.has(project) ? project : null;
  const groups: Array<{ id: string | null; name: string }> = [
    ...projects.map((p) => ({ id: p.id as string | null, name: p.name })),
    { id: null, name: OTHER },
  ];
  return (
    <section className="approvals-screen">
      <h2 className="page-title">Approvals</h2>
      {approvals.length === 0 ? (
        <p className="meta">No pending approvals</p>
      ) : null}
      {groups.map((g) => {
        const rows = approvals.filter((a) => groupOf(a.project) === g.id);
        // The group's own sessions (so their notes outlive a refetch), plus any loaded session one of the
        // group's approvals names: an approval is placed by its own project and never left without a card.
        const held = sessions.filter(
          (s) => groupOf(s.project) === g.id || rows.some((a) => a.session_id === s.id),
        );
        // A pending approval whose session has not landed yet cannot get a card (the card needs the
        // session's directory), so it is counted in a line instead of being hidden or guessed at.
        const orphans = rows.filter(
          (a) => !sessions.some((s) => s.id === a.session_id),
        ).length;
        const cards = held.map((s) => (
          <Approvals
            key={s.id}
            rows={rows.filter((a) => a.session_id === s.id)}
            session={s}
            events={events}
            refetch={refetch}
            projectName={g.id ? g.name : undefined}
            title={
              <a className="link" href={sessionHref(s.id)}>
                {s.title || s.id}
              </a>
            }
          />
        ));
        // Nothing pending here: no name and no heading, but the same element with the session groups
        // still mounted, because a reply's note ("sent, awaiting the result") must outlive the card the
        // refetch just removed.
        const live = rows.length > 0;
        return (
          <section
            className="inbox-group"
            key={g.id ?? ""}
            aria-label={live ? g.name : undefined}
          >
            {live ? (
              <h3 className="inbox-project">
                <FolderIcon />
                {g.id ? (
                  <a className="link" href={projectHref(g.id)}>
                    {g.name}
                  </a>
                ) : (
                  <span>{g.name}</span>
                )}
              </h3>
            ) : null}
            {cards}
            {orphans > 0 ? (
              <p className="meta">
                {orphans} pending for a session not loaded yet
              </p>
            ) : null}
          </section>
        );
      })}
    </section>
  );
}
