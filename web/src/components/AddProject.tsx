import { useEffect, useId, useState, type FormEvent } from 'react'
import { api, ApiError, type DirsResponse, type Suggestion } from '../api/client'
import type { components } from '../api/schema'
import { projectHref } from '../route'
import { FolderIcon, GitIcon, ProviderBadge } from './icons'
import { errorText } from './ui'

type Project = components['schemas']['Project']

const NAME_MAX = 80

// Fixed words for every refusal on this screen. No message from the Node is shown, and no path is
// ever put into an error: the folder browser's errors never echo one either.
const ALREADY = 'That folder is already a project.'
const REFUSED = 'That folder cannot be added.'
const GONE = 'That folder is no longer there.'
const BUSY = 'The disk is busy. Try again in a moment.'

function addError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 409) return ALREADY
    if (e.status === 400) return REFUSED
    if (e.code === 'unknown_folder') return GONE
  }
  return errorText(e)
}

function readError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === 'unknown_folder' || e.status === 404) return GONE
    if (e.code === 'folder_busy' || e.status === 503) return BUSY
    if (e.status === 400) return REFUSED
  }
  return errorText(e)
}

const isWindows = (path: string) => /^[A-Za-z]:/.test(path) || path.includes('\\')

// The trail of a listed folder, root first. A Windows path splits on "\" with its drive as the root
// ("C:\"), a POSIX path on "/" with "/" as the root.
export function crumbs(path: string): Array<{ label: string; path: string }> {
  if (isWindows(path)) {
    const parts = path.split('\\').filter((p) => p !== '')
    const drive = `${parts[0] ?? ''}\\`
    const out = [{ label: drive, path: drive }]
    let at = drive
    for (const part of parts.slice(1)) {
      at = at.endsWith('\\') ? at + part : `${at}\\${part}`
      out.push({ label: part, path: at })
    }
    return out
  }
  const out = [{ label: '/', path: '/' }]
  let at = ''
  for (const part of path.split('/').filter((p) => p !== '')) {
    at = `${at}/${part}`
    out.push({ label: part, path: at })
  }
  return out
}

// The name the Node would give the folder (spec 2026-11-02 section 2): its last segment, dashes and
// underscores as spaces, each word capitalised. Shown so the operator can change it before adding.
export function defaultName(path: string): string {
  const last = path.split(/[\\/]/).filter((p) => p !== '').at(-1) ?? path
  return last
    .replace(/[-_]+/g, ' ')
    .trim()
    .split(/\s+/)
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
    .join(' ')
}

// The welcome screen and the Add project screen are one screen: with no project yet it says so in its
// heading. Left, the folders agents already worked in; right, a browser over the Node's disk.
export function AddProject({ first, onAdded }: { first: boolean; onAdded: (project: Project) => void | Promise<void> }) {
  const [chosen, setChosen] = useState<string | null>(null)
  return (
    <section className="add-project">
      <div className="project-head">
        <div>
          <h2 className="page-title">{first ? 'Add your first project' : 'Add project'}</h2>
          <p className="lede">
            A project is a folder. Its sessions are every agent’s sessions in that folder or inside it.
          </p>
        </div>
      </div>
      <div className="add-grid">
        <Suggestions onAdded={onAdded} />
        <Browser onChoose={setChosen} />
      </div>
      {chosen !== null ? (
        <NewProjectForm key={chosen} path={chosen} onCancel={() => setChosen(null)} onAdded={onAdded} />
      ) : null}
    </section>
  )
}

function Suggestions({ onAdded }: { onAdded: (project: Project) => void | Promise<void> }) {
  const [rows, setRows] = useState<Suggestion[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [notes, setNotes] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState<string | null>(null)

  useEffect(() => {
    let stale = false
    api
      .suggestions()
      .then((res) => {
        if (!stale) setRows(res.suggestions)
      })
      .catch((reason: unknown) => {
        if (!stale) setError(readError(reason))
      })
    return () => {
      stale = true
    }
  }, [])

  async function add(s: Suggestion): Promise<void> {
    if (busy !== null) return
    setBusy(s.path)
    setNotes((n) => ({ ...n, [s.path]: '' }))
    try {
      await onAdded(await api.createProject(s.path, s.name))
    } catch (reason) {
      setNotes((n) => ({ ...n, [s.path]: addError(reason) }))
    } finally {
      setBusy(null)
    }
  }

  return (
    <section className="cell" aria-label="Suggestions">
      <h3 className="cell-name">Suggestions</h3>
      {rows === null && error === null ? <p className="meta">Reading where agents worked…</p> : null}
      {error ? (
        <p className="notice" role="alert">
          {error}
        </p>
      ) : null}
      {rows?.length === 0 ? <p className="meta">No suggestions: no agent has worked outside your projects.</p> : null}
      {rows && rows.length > 0 ? (
        <ul className="list">
          {rows.map((s) => (
            <li className="row" key={s.path}>
              <div className="row-link">
                <span className="row-title">{s.name}</span>
                <span className="row-dir">{s.path}</span>
                <span className="cell-facts">
                  {Object.entries(s.sessions).map(([name, n]) => (
                    <ProviderBadge key={name} name={name} count={n} />
                  ))}
                  {s.git ? <GitMark /> : null}
                </span>
                {notes[s.path] ? <span className="meta">{notes[s.path]}</span> : null}
              </div>
              <button
                type="button"
                className="button"
                aria-label={`Add ${s.name}`}
                disabled={busy !== null}
                onClick={() => void add(s)}
              >
                Add
              </button>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  )
}

const GitMark = () => (
  <span className="provider">
    <GitIcon size={14} />
    <span>Git</span>
  </span>
)

function Browser({ onChoose }: { onChoose: (path: string) => void }) {
  // null = the roots: the home folder and the local drives
  const [path, setPath] = useState<string | null>(null)
  const [nonce, setNonce] = useState(0)
  const [listing, setListing] = useState<DirsResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  // the registered project at the listed folder itself, when the operator reached it from an entry
  const [here, setHere] = useState<string | null>(null)

  useEffect(() => {
    let stale = false
    setListing(null)
    setError(null)
    api
      .dirs(path ?? undefined)
      .then((res) => {
        if (!stale) setListing(res)
      })
      .catch((reason: unknown) => {
        if (!stale) setError(readError(reason))
      })
    return () => {
      stale = true
    }
  }, [path, nonce])

  const go = (next: string | null, project: string | null = null) => {
    setHere(project)
    setPath(next)
  }
  const trail = listing?.path ? crumbs(listing.path) : []

  return (
    <section className="cell cell--wide" aria-label="Browse">
      <h3 className="cell-name">Browse</h3>
      <nav className="crumbs" aria-label="Folder path">
        <ol>
          <li>
            {path === null ? (
              <span aria-current="location">This computer</span>
            ) : (
              <button type="button" className="crumb" onClick={() => go(null)}>
                This computer
              </button>
            )}
          </li>
          {trail.map((c, i) => (
            <li key={c.path}>
              {i === trail.length - 1 ? (
                <span aria-current="location">{c.label}</span>
              ) : (
                <button type="button" className="crumb" onClick={() => go(c.path)}>
                  {c.label}
                </button>
              )}
            </li>
          ))}
        </ol>
      </nav>
      {listing === null && error === null ? <p className="meta">Reading the folder…</p> : null}
      {error ? (
        <div className="notice" role="alert">
          <span>{error}</span>
          {error === BUSY ? (
            <button type="button" className="button" onClick={() => setNonce((n) => n + 1)}>
              Try again
            </button>
          ) : (
            <button type="button" className="button" onClick={() => go(null)}>
              Back to this computer
            </button>
          )}
        </div>
      ) : null}
      {listing?.path ? (
        here ? (
          <p className="meta">
            This folder is already a project.{' '}
            <a className="link" href={projectHref(here)}>
              Open it
            </a>
          </p>
        ) : (
          <button type="button" className="action" onClick={() => onChoose(listing.path!)}>
            Use this folder
          </button>
        )
      ) : null}
      {listing && listing.entries.length === 0 && listing.path !== null ? (
        <p className="meta">No folders inside this one.</p>
      ) : null}
      {listing && listing.entries.length > 0 ? (
        <ul className="list">
          {listing.entries.map((e) => (
            <li className="row" key={e.path}>
              <button type="button" className="folder" onClick={() => go(e.path, e.project_id)}>
                <FolderIcon />
                {/* text, never markup: a folder can be named like anything */}
                <span>{e.name}</span>
              </button>
              {e.git ? <GitMark /> : null}
              {e.project_id ? (
                <a className="link meta" href={projectHref(e.project_id)}>
                  added
                </a>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
      {listing?.truncated ? <p className="meta">Showing the first 500 folders.</p> : null}
    </section>
  )
}

function NewProjectForm({
  path,
  onCancel,
  onAdded,
}: {
  path: string
  onCancel: () => void
  onAdded: (project: Project) => void | Promise<void>
}) {
  const id = useId()
  const [name, setName] = useState(() => defaultName(path))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const trimmed = name.trim()
  const ok = trimmed !== '' && trimmed.length <= NAME_MAX

  async function submit(e: FormEvent): Promise<void> {
    e.preventDefault()
    if (busy || !ok) return
    setBusy(true)
    setError(null)
    try {
      await onAdded(await api.createProject(path, trimmed))
    } catch (reason) {
      setError(addError(reason))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="inline-form" aria-label="New project" onSubmit={(e) => void submit(e)}>
      <label className="label" htmlFor={`${id}-name`}>
        Name
      </label>
      <input
        id={`${id}-name`}
        className="input"
        value={name}
        onChange={(e) => setName(e.target.value)}
        autoFocus
      />
      <p className="label">Folder</p>
      <p className="row-dir">{path}</p>
      {error ? (
        <p className="notice" role="alert">
          {error}
        </p>
      ) : null}
      <div className="inline-actions">
        <button type="button" className="button" onClick={onCancel}>
          Cancel
        </button>
        <button type="submit" className="action" disabled={busy || !ok}>
          Add project
        </button>
      </div>
    </form>
  )
}
