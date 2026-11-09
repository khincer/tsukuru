import type { Route } from '../route'
import { InboxIcon, ProjectsIcon, SettingsIcon } from './icons'

// The primary navigation: real anchors in Tab order. The current item is marked with aria-current and
// styled by weight and underline, never by colour alone. The count is part of the link's text, so the
// accessible name equals what is shown ("Approvals (2)"); the icon beside it is hidden.
// Projects are the home: a project, a session inside one and the add screen all sit under it.
export function Nav({ route, pending }: { route: Route; pending: number }) {
  const inProjects =
    route.name === 'projects' || route.name === 'project' || route.name === 'session' || route.name === 'add'
  const here = (on: boolean) => (on ? ('page' as const) : undefined)
  return (
    <nav className="nav" aria-label="Primary">
      <ul className="nav-list">
        <li>
          <a className="nav-link" href="#/" aria-current={here(inProjects)}>
            <ProjectsIcon />
            <span>Projects</span>
          </a>
        </li>
        <li>
          <a className="nav-link" href="#/approvals" aria-current={here(route.name === 'approvals')}>
            <InboxIcon />
            <span>{pending > 0 ? `Approvals (${pending})` : 'Approvals'}</span>
          </a>
        </li>
        <li>
          <a className="nav-link" href="#/settings" aria-current={here(route.name === 'settings')}>
            <SettingsIcon />
            <span>Settings</span>
          </a>
        </li>
      </ul>
    </nav>
  )
}
