import type { components } from '../api/schema'
import { addHref, projectHref, sessionHref } from '../route'
import { FolderIcon, PlusIcon, ProviderBadge } from './icons'
import { plural, projectViews, urgent, type ProjectView, type Status } from './projectModel'
import { StatusBadge } from './ProjectScreens'

type Session = components['schemas']['Session']
type Approval = components['schemas']['Approval']
type ProjectSummary = components['schemas']['ProjectSummary']

// How many sessions a waiting project's cell lists: enough to see which agent is asking, never the
// whole project (that is the project screen).
const SHORT_LIST = 3

const SIZE = { large: 'cell cell--large', wide: 'cell cell--wide', small: 'cell' } as const

// design.md 6, 9: the home is a bento of projects, and a project's cell is as big as the attention it
// needs. The DOM order is the priority order (waiting, working, quiet), so the one-column collapse
// reads the same way, and the dashed Add project cell always closes the grid.
export function ProjectsHome({
  projects,
  sessions,
  status,
  approvals,
}: {
  projects: ProjectSummary[]
  sessions: Session[]
  status: Status
  approvals: Approval[]
}) {
  const views = projectViews(projects, sessions, status, approvals)
  const waiting = views.filter((v) => v.size === 'large').length
  const working = views.filter((v) => v.working > 0).length
  return (
    <section className="home">
      <div className="project-head">
        <div>
          <h2 className="page-title">Projects</h2>
          <p className="project-summary">
            {`${plural(projects.length, 'project', 'projects')} · ${waiting} waiting · ${working} working`}
          </p>
        </div>
        <a className="button" href={addHref}>
          <PlusIcon />
          <span>Add project</span>
        </a>
      </div>
      <div className="bento">
        {views.map((v) => (
          <ProjectCell key={v.project.id} view={v} status={status} />
        ))}
        <section className="cell cell--add" aria-label="Add project">
          <a className="add-link" href={addHref}>
            <PlusIcon />
            <span>Add project</span>
          </a>
        </section>
      </div>
    </section>
  )
}

function ProjectCell({ view, status }: { view: ProjectView; status: Status }) {
  const { project } = view
  const asks = view.approvals.length
  return (
    <section
      className={SIZE[view.size]}
      aria-label={project.name}
      {...(asks > 0 ? { 'data-attention': 'true' } : {})}
    >
      <a className="cell-title" href={projectHref(project.id)}>
        <FolderIcon />
        {/* text, never markup: the name is the operator's and the path is the disk's */}
        <span>{project.name}</span>
      </a>
      <p className="row-dir">{project.path}</p>
      <p className="cell-facts">
        <span className="meta">{plural(view.sessions.length, 'session', 'sessions')}</span>
        {view.providers.map(([name, n]) => (
          <ProviderBadge key={name} name={name} count={n} />
        ))}
      </p>
      {asks > 0 || view.working > 0 ? (
        <p className="cell-facts">
          {asks > 0 ? <span className="count">{`${view.waitingIds.size} waiting`}</span> : null}
          {view.working > 0 ? <span className="badge" data-state="busy">{`${view.working} working`}</span> : null}
        </p>
      ) : null}
      {view.size === 'large' && view.sessions.length > 0 ? (
        <ul className="list">
          {urgent(view, status)
            .slice(0, SHORT_LIST)
            .map((s) => (
              <li className="row" key={s.id}>
                <a className="row-link" href={sessionHref(s.id)}>
                  <span className="row-title">{s.title || s.id}</span>
                </a>
                <ProviderBadge name={s.provider} />
                {view.waitingIds.has(s.id) ? (
                  <span className="count">waiting</span>
                ) : (
                  <StatusBadge value={status[s.id]?.value ?? s.status} />
                )}
              </li>
            ))}
        </ul>
      ) : null}
    </section>
  )
}
