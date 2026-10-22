import type { Route } from '../route'

// The primary navigation: real anchors in Tab order. The current item is marked with aria-current and
// styled by weight and underline, never by colour alone. The count is part of the link's text, so the
// accessible name equals what is shown ("Approvals (2)").
export function Nav({ route, pending }: { route: Route; pending: number }) {
  const inProjects = route.name === 'projects' || route.name === 'project' || route.name === 'session'
  const here = (on: boolean) => (on ? ('page' as const) : undefined)
  return (
    <nav className="nav" aria-label="Primary">
      <ul className="nav-list">
        <li>
          <a className="nav-link" href="#/" aria-current={here(inProjects)}>
            Projects
          </a>
        </li>
        <li>
          <a className="nav-link" href="#/approvals" aria-current={here(route.name === 'approvals')}>
            {pending > 0 ? `Approvals (${pending})` : 'Approvals'}
          </a>
        </li>
        <li>
          <a className="nav-link" href="#/activity" aria-current={here(route.name === 'activity')}>
            Activity
          </a>
        </li>
        <li>
          <a className="nav-link" href="#/settings" aria-current={here(route.name === 'settings')}>
            Settings
          </a>
        </li>
      </ul>
    </nav>
  )
}
