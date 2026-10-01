import { useEffect, useReducer, useRef, useState, useSyncExternalStore } from 'react'
import { api, ApiError } from '../api/client'
import type { components } from '../api/schema'
import { coalesce } from '../state/coalesce'
import { initialState, isReset, needsApprovals, reducer, type State } from '../state/reducer'
import { useRoute, type Route } from '../route'
import { useEventStream } from '../stream/useEventStream'
import { getToken, setToken, subscribe } from '../token/token'
import { groupProjects, ProjectScreen, ProjectsScreen } from './ProjectScreens'
import { SessionScreen } from './SessionScreen'
import { TokenPrompt } from './TokenPrompt'
import { errorText, NotFound, pillText } from './ui'

type Event = components['schemas']['Event']

// client.ts clears the stored token on every 401, so the shell can never outlive its credentials:
// the store swap alone tears it down, and the prompt explains why.
const RESTARTED =
  'That token is no longer accepted — the Node was probably restarted with a new one. Paste the new token.'

export function App() {
  // The token is state, not a prop: it lives in sessionStorage and is read through the store, so a
  // 401 anywhere in the client drops the whole shell without any component knowing about it.
  const token = useSyncExternalStore(subscribe, getToken)
  const [notice, setNotice] = useState<string | null>(null)
  const hadToken = useRef(false)

  useEffect(() => {
    if (token === null) {
      if (hadToken.current) setNotice(RESTARTED)
      return
    }
    hadToken.current = true
    setNotice(null)
  }, [token])

  // Verify before storing: the Node is the only thing that can say whether a value is a token, and a
  // 401 here never touches the stored one because the call carries the value explicitly.
  async function verify(raw: string): Promise<void> {
    const trimmed = raw.trim()
    setNotice(null)
    try {
      await api.sessions(trimmed)
    } catch (reason) {
      setNotice(
        reason instanceof ApiError && reason.status === 401
          ? 'Token rejected: that is not the token this Node printed.'
          : errorText(reason),
      )
      return
    }
    setToken(trimmed)
  }

  if (token === null) return <TokenPrompt notice={notice ?? undefined} onSubmit={verify} />
  return <Shell token={token} />
}

function Shell({ token }: { token: string }) {
  const [state, dispatch] = useReducer(reducer, initialState)
  const [epoch, setEpoch] = useState(0)
  const [error, setError] = useState<string | null>(null)
  const [retryable, setRetryable] = useState(false)
  // Whether a sessions snapshot has landed. A route cannot answer "does this id exist" without it,
  // and it cannot tell "no sessions" from "not yet", so the two states need to be distinguishable.
  const [loaded, setLoaded] = useState(false)
  const route = useRoute()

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

  // One in-flight request per resource, however many events ask for it. Built once: both loaders
  // only touch refs and stable setters, so the first render's closures stay correct and a re-render
  // never strands an in-flight request on a discarded loader.
  const [loaders] = useState(() => ({
    sessions: coalesce(loadSessions),
    approvals: coalesce(loadApprovals),
  }))

  function resetAll(): void {
    dispatch({ type: 'reset' })
    setLoaded(false) // the log we were describing is gone, so the next snapshot is what counts
    setEpoch((e) => e + 1) // the socket resumes from lastSeq, so only a new epoch reopens it at 0
  }

  const reload = (): void => {
    setError(null)
    setRetryable(false)
    void Promise.all([loaders.sessions(), loaders.approvals()])
  }

  useEffect(reload, [token, epoch, loaders])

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
        <span className="pill" role="status">
          {pillText(status)}
        </span>
      </header>
      <main className="content">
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
        <Screens route={route} state={state} loaded={loaded} refetch={() => void loaders.approvals()} />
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
  refetch,
}: {
  route: Route
  state: State
  loaded: boolean
  refetch: () => void
}) {
  // Nothing here can be answered before the sessions land, not even "not found": saying so early
  // would be a guess that a real session may contradict a tick later.
  if (!loaded) return <p className="meta">Loading</p>

  const projects = groupProjects(state.sessions)
  const only = projects.at(0)

  switch (route.name) {
    case 'notfound':
      return <NotFound />
    case 'projects':
      // One project is the whole world. An operator with a single checkout should not click through
      // an index of one, so the skip is the point of the route, not a shortcut in it.
      if (only && projects.length === 1) {
        return <ProjectScreen project={only} status={state.status} approvals={state.approvals} />
      }
      if (only) return <ProjectsScreen projects={projects} />
      return <p className="meta">No sessions yet</p>
    case 'project': {
      const project = projects.find((p) => p.id === route.id)
      return project ? (
        <ProjectScreen project={project} status={state.status} approvals={state.approvals} showRoot />
      ) : (
        <NotFound />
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
        />
      )
    }
  }
}

