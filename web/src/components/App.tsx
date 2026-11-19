import { useEffect, useReducer, useRef, useState, useSyncExternalStore } from 'react'
import { api, ApiError, type ProjectSummary } from '../api/client'
import type { components } from '../api/schema'
import { coalesce } from '../state/coalesce'
import { initialState, isReset, needsApprovals, reducer, type State } from '../state/reducer'
import { projectHref, useRoute, sessionHref, type Route } from '../route'
import { commandTraces } from '../state/trace'
import { useEventStream } from '../stream/useEventStream'
import { getToken, isSessionOnly, subscribe } from '../token/token'
import { ProjectScreen, type Project } from './ProjectScreens'
import { ProjectsHome } from './ProjectsHome'
import { AddProject } from './AddProject'
import { SettingsIcon, SignOutIcon } from './icons'
import { ApprovalsScreen } from './ApprovalsScreen'
import { Nav } from './Nav'
import { SettingsScreen } from './SettingsScreen'
import { CommandTrace, SessionScreen } from './SessionScreen'
import { connect, RESTARTED, SESSION_ONLY, signOut } from './session'
import { TokenPrompt } from './TokenPrompt'
import { errorText, NotFound, pillText } from './ui'

type Event = components['schemas']['Event']

export function App({ pairing }: { pairing?: Promise<string | null> | null }) {
  // The held value is state, not a prop: a device credential or a pasted token both live in storage and
  // are read through the store, so a 401 anywhere in the client drops the whole shell without any
  // component knowing about it.
  const token = useSyncExternalStore(subscribe, getToken)
  const [notice, setNotice] = useState<string | null>(null)
  const [settling, setSettling] = useState(pairing != null)
  const hadToken = useRef(false)
  // What a deliberate sign-out wants said, written before the store clears. null = nobody pressed the
  // button, so whatever emptied the store (a 401, a 1008) gets RESTARTED. A string = the button, and
  // '' is a real answer meaning "revoked cleanly, nothing to add": folding it onto RESTARTED with ||
  // would blame the operator for a session that died on its own, so the empty case must survive.
  const signedOut = useRef<string | null>(null)

  // The pairing promise is made outside React (main.tsx, before createRoot), so StrictMode's second
  // effect can only re-subscribe to the one request instead of sending another. A lost race is dropped.
  useEffect(() => {
    if (!pairing) return
    let live = true
    void pairing.then((msg) => {
      if (!live) return
      setSettling(false)
      if (msg) setNotice(msg)
    })
    return () => {
      live = false
    }
  }, [pairing])

  useEffect(() => {
    if (token === null) {
      // client.ts cleared the store on a 401, so the store swap alone tore the shell down.
      if (hadToken.current) {
        setNotice(signedOut.current !== null ? signedOut.current : RESTARTED)
      }
      return
    }
    hadToken.current = true
    setNotice(null)
  }, [token])

  // signOut hands over its message before it clears, so the ref is written while this shell still
  // exists: the swap that empties the store is also what unmounts the button that asked for it.
  // The ref is claimed before the revoke goes out: revoking closes this device's socket and its probe
  // 401s, which can empty the store first — that is this sign-out, not a restart. The final message
  // is then set again, because the early swap already showed the provisional one.
  const signOutNow = async (): Promise<void> => {
    signedOut.current = ''
    await signOut((msg) => {
      signedOut.current = msg
    })
    setNotice(signedOut.current)
  }

  // A stored session outranks the pairing state: a stale link must never tear down a working shell,
  // so Pairing only ever stands in for the prompt.
  if (token === null) {
    return settling ? (
      <p className="meta" role="status">
        Pairing…
      </p>
    ) : (
      <TokenPrompt
        notice={notice ?? undefined}
        onSubmit={async (raw) => setNotice(await connect(raw))}
      />
    )
  }
  return <Shell token={token} onSignOut={signOutNow} />
}

function Shell({ token, onSignOut }: { token: string; onSignOut: () => Promise<void> }) {
  const [state, dispatch] = useReducer(reducer, initialState)
  const [epoch, setEpoch] = useState(0)
  const [error, setError] = useState<string | null>(null)
  const [retryable, setRetryable] = useState(false)
  // Never lifted back to false: a revoke that lands clears the store, which unmounts this shell.
  const [signingOut, setSigningOut] = useState(false)
  // Storage the browser refused leaves the credential in memory alone, so the session works but a
  // reload loses it. That is a fact about the browser, not an error, so it is a status, not an alert.
  const sessionOnly = useSyncExternalStore(subscribe, isSessionOnly)
  // Whether a sessions snapshot has landed. A route cannot answer "does this id exist" without it,
  // and it cannot tell "no sessions" from "not yet", so the two states need to be distinguishable.
  const [loaded, setLoaded] = useState(false)
  // The registered projects (GET /projects); null until the first read lands. Not part of the log, so a
  // reset leaves them alone: only a project edit or a retry reads them again.
  const [projects, setProjects] = useState<ProjectSummary[] | null>(null)
  const route = useRoute()

  // Focus follows a route change, never a data update: the key is the address, so a refetch or an
  // event leaves it alone, and the first render (and StrictMode's re-run) matches and does nothing.
  const mainRef = useRef<HTMLElement>(null)
  const key = route.name + ('id' in route ? route.id : '')
  const shown = useRef(key)
  useEffect(() => {
    if (shown.current === key) return
    shown.current = key
    const main = mainRef.current
    const target = main?.querySelector('h2') ?? main
    if (!target) return
    target.tabIndex = -1
    target.focus()
  }, [key])

  // lastSeqRef mirrors the folded log so a request can capture the point it was issued from without
  // waiting for a render.
  const lastSeqRef = useRef(initialState.lastSeq)
  useEffect(() => {
    lastSeqRef.current = state.lastSeq
  })

  function report(reason: unknown): void {
    // A 401 already cleared the token, which unmounted this shell; the prompt says why.
    if (reason instanceof ApiError && reason.status === 401) return
    setError(errorText(reason))
    setRetryable(reason instanceof ApiError && (reason.status === 0 || reason.status === 502))
  }

  // `at` is read when the request is SENT, never when it lands (S8). A snapshot whose as_of_seq is
  // behind that point means the log was reset underneath us; comparing against lastSeq on arrival
  // instead would reset on every snapshot the stream outran, which is the common case, not an error.
  const loadSessions = async (): Promise<void> => {
    const at = lastSeqRef.current
    try {
      const res = await api.sessions()
      if (isReset(res.as_of_seq, at)) {
        resetAll()
      } else {
        dispatch({ type: 'sessions', res })
        setLoaded(true)
      }
    } catch (reason) {
      report(reason)
    }
  }

  const loadApprovals = async (): Promise<void> => {
    const at = lastSeqRef.current
    try {
      const res = await api.approvals()
      isReset(res.as_of_seq, at) ? resetAll() : dispatch({ type: 'approvals', res })
    } catch (reason) {
      report(reason)
    }
  }

  const loadProjects = async (): Promise<void> => {
    try {
      setProjects((await api.projects()).projects)
    } catch (reason) {
      report(reason)
    }
  }

  // One in-flight request per resource, however many events ask for it. Built once: both loaders
  // only touch refs and stable setters, so the first render's closures stay correct and a re-render
  // never strands an in-flight request on a discarded loader.
  const [loaders] = useState(() => ({
    sessions: coalesce(loadSessions),
    approvals: coalesce(loadApprovals),
    projects: coalesce(loadProjects),
  }))

  function resetAll(): void {
    dispatch({ type: 'reset' })
    setLoaded(false) // the log we were describing is gone, so the next snapshot is what counts
    setEpoch((e) => e + 1) // the socket resumes from lastSeq, so only a new epoch reopens it at 0
  }

  const reload = (): void => {
    setError(null)
    setRetryable(false)
    void Promise.all([loaders.sessions(), loaders.approvals(), loaders.projects()])
  }

  useEffect(reload, [token, epoch, loaders])

  // The one way to sign out, shared by the bar button and the Settings screen. A second call while
  // one is in flight joins it: disabled buttons only hold once React has rendered, the ref holds now.
  const signOutRef = useRef<Promise<void> | null>(null)
  const beginSignOut = (): Promise<void> => {
    if (!signOutRef.current) {
      setSigningOut(true)
      signOutRef.current = onSignOut()
    }
    return signOutRef.current
  }

  const onEvent = (e: Event): void => {
    dispatch({ type: 'events', events: [e] })
    // Pending approvals are never derived here: the Node owns the rule, so any event that could have
    // changed them refetches the snapshot instead.
    if (needsApprovals(e)) void loaders.approvals()
    // The fake only exposes a session after its first Ask, so an event for an id we have never seen
    // means the list is stale.
    if (e.session_id && !state.sessions.some((s) => s.id === e.session_id)) void loaders.sessions()
  }

  // The stream reconnects itself from 0 after it reports a reset; only the folded state is ours to
  // clear, and the snapshots have to be taken again because they described the old log.
  const status = useEventStream(token, epoch, onEvent, () => {
    dispatch({ type: 'reset' })
    void Promise.all([loaders.sessions(), loaders.approvals()])
  })

  return (
    <div className="shell">
      <header className="bar">
        <h1 className="wordmark">Tsukuru</h1>
        <div className="bar-end">
          <span className="pill" role="status">
            {pillText(status)}
          </span>
          {/* Icon-only: the name is the aria-label, and the title shows it on hover. */}
          <a
            className="button button--icon"
            href="#/settings"
            aria-label="Settings"
            title="Settings"
            aria-current={route.name === 'settings' ? 'page' : undefined}
          >
            <SettingsIcon size={18} />
          </a>
          <button
            type="button"
            className="button button--icon"
            aria-label="Sign out"
            title="Sign out"
            disabled={signingOut}
            onClick={() => void beginSignOut()}
          >
            <SignOutIcon size={18} />
          </button>
        </div>
      </header>
      <Nav route={route} pending={state.approvals.length} />
      <main className="content" tabIndex={-1} ref={mainRef}>
        {sessionOnly ? (
          <p className="notice" role="status">
            {SESSION_ONLY}
          </p>
        ) : null}
        {error ? (
          <p className="notice" role="alert">
            {error}
            {retryable ? (
              <button className="action" onClick={reload}>
                Retry
              </button>
            ) : null}
          </p>
        ) : null}
        <Screens
          route={route}
          state={state}
          loaded={loaded}
          projects={projects}
          refetch={() => void loaders.approvals()}
          onProjects={() => void Promise.all([loaders.projects(), loaders.sessions(), loaders.approvals()])}
          onStarted={async (sid) => {
            // The session route answers from the held snapshot, so the new id must be in it before the
            // route moves there; a coalesced read queued now starts after any read already in flight.
            await loaders.sessions()
            location.hash = sessionHref(sid)
          }}
          onAdded={async (p) => {
            // membership moves with a new project, so every snapshot it decides is read again
            await Promise.all([loaders.projects(), loaders.sessions(), loaders.approvals()])
            location.hash = projectHref(p.id)
          }}          onSignOut={beginSignOut}
          signingOut={signingOut}
        />
        <p className="meta">
          sessions {state.sessions.length} · approvals {state.approvals.length} · events{' '}
          {state.events.length} · log {state.lastSeq}
        </p>
      </main>
    </div>
  )
}

// The route decides, the folded state supplies. No router and no route data: the fragment is the
// whole route and every id is looked up in the sessions we already hold. refetch is handed in
// because the coalesced loaders belong to Shell; a screen must never take its own second snapshot.
function Screens({
  route,
  state,
  loaded,
  projects,
  refetch,
  onProjects,
  onStarted,
  onAdded,
  onSignOut,
  signingOut,
}: {
  route: Route
  state: State
  loaded: boolean
  projects: ProjectSummary[] | null
  refetch: () => void
  /** A project was added, renamed or removed: re-read the list and the membership it decides. */
  onProjects: () => void
  /** A session was started: open it once the snapshot holds it. */
  onStarted: (sessionId: string) => Promise<void>
  /** A project was added: open it once the list holds it. */
  onAdded: (project: { id: string }) => Promise<void>
  onSignOut: () => Promise<void>
  signingOut: boolean
}) {
  // Settings reads its own data (devices and node info are not in the event stream), so it must not
  // wait on the sessions gate below.
  if (route.name === 'settings') return <SettingsScreen onSignOut={onSignOut} signingOut={signingOut} />
  // Nothing here can be answered before the sessions land, not even "not found": saying so early
  // would be a guess that a real session may contradict a tick later.
  // The projects gate the same way: the home cannot say "no projects" before the list has landed.
  if (!loaded || projects === null) return <p className="meta">Loading</p>

  // A project screen holds the sessions the Node put in it (Session.project), never the provider's
  // own project_id stamp.
  const held = (p: ProjectSummary): Project => ({
    id: p.id,
    name: p.name,
    sessions: state.sessions.filter((s) => s.project === p.id),
  })
  // A project is its held sessions, so its commands are the ones of those sessions: the envelope
  // project_id is optional and often empty.
  const commands = (p: Project) => (
    <>
      <h3 className="trace-head">Commands</h3>
      <CommandTrace
        rows={commandTraces(state.events, new Set(p.sessions.map((s) => s.id)))}
        source={(t) => (
          <a className="link" href={sessionHref(t.sessionId)}>
            {p.sessions.find((s) => s.id === t.sessionId)?.title || t.sessionId}
          </a>
        )}
      />
    </>
  )

  switch (route.name) {
    case 'notfound':
      return <NotFound />
    case 'approvals':
      return (
        <ApprovalsScreen
          projects={projects}
          sessions={state.sessions}
          approvals={state.approvals}
          events={state.events}
          refetch={refetch}
        />
      )
    case 'add':
      return <AddProject first={projects.length === 0} onAdded={onAdded} />
    case 'projects':
      // With no project yet the app opens on the welcome screen: it is the same Add project screen.
      if (projects.length === 0) return <AddProject first onAdded={onAdded} />
      return (
        <ProjectsHome projects={projects} sessions={state.sessions} status={state.status} approvals={state.approvals} />
      )
    case 'project': {
      const found = projects.find((p) => p.id === route.id)
      if (!found) return <NotFound />
      const project = held(found)
      return (
        <ProjectScreen
          key={found.id}
          project={found}
          sessions={project.sessions}
          status={state.status}
          approvals={state.approvals}
          events={state.events}
          refetch={refetch}
          onChanged={onProjects}
          onRemoved={() => {
            location.hash = '#/'
            onProjects()
          }}
          onStarted={onStarted}
        >
          {commands(project)}
        </ProjectScreen>
      )
    }
    case 'session': {
      const session = state.sessions.find((s) => s.id === route.id)
      if (!session) return <NotFound />
      return (
        <SessionScreen
          session={session}
          events={state.events}
          status={state.status}
          commands={state.commands}
          approvals={state.approvals}
          refetch={refetch}
          projectName={projects.find((p) => p.id === session.project)?.name}
        />
      )
    }
  }
}

