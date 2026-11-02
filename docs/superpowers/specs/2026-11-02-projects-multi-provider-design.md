# Projects and multiple providers — design

Date: 2026-11-02. Status: approved in conversation, awaiting written-spec review.

## Why

The installed desktop app quit on first run: with no `TSUKURU_*` variables it defaulted to
OpenCode at `127.0.0.1:4096`, nothing answered, and the Node exited. Behind that crash sit two
product problems:

- The Node runs exactly one provider, chosen by an environment variable. A user who works with
  Claude Code and OpenCode on the same repository cannot see or drive both.
- The client is session-first. A "project" is only whatever id a provider stamps on a session,
  so Claude projects show as `C--Users-Usuario-Documents-projects-tsukuru` (its transcript folder
  name) and there is no way to choose which projects matter.

## Goals

1. Every available provider runs at the same time in one Node. A project can use any of them,
   and a user switches provider by **starting a new session** on the same project (conversations
   are not carried across providers).
2. Projects are the core. The user adds them (an onboarding screen, then "Add project");
   nothing is added automatically.
3. A project is a folder. Its sessions are every provider's sessions whose working directory is
   that folder or inside it.
4. A project has a readable name, derived from the folder and editable.
5. The Node never exits because no provider is available.
6. The UI gets icons, a bento project grid, a repository summary, and loses the Activity tab.

## Non-goals

- Carrying a conversation from one provider to another (transcripts are not compatible).
- Matching Git worktrees in sibling folders (`tsukuru-worktrees\…`) to their main repository.
- Writing Git operations (fetch, commit, push) from the client.
- Codex (still omitted by the 2026-10-30 decision).
- Approval policies, budgets, cross-provider orchestration (Phase 6).

## 1. Provider router

### Availability

At startup the Node builds every provider it knows and tries to connect each one:

| Provider | Available when |
|---|---|
| Claude | `TSUKURU_CLAUDE_BIN` or `claude` on `PATH` resolves to a native executable in the supported version range (`>= 2.1.310, < 3.0.0`) |
| OpenCode | `TSUKURU_OPENCODE_URL` (default `http://127.0.0.1:4096`) answers the existing 1.x or 2.x probe |
| Fake | only when `TSUKURU_PROVIDER=fake` |

A provider that fails is **unavailable** with a fixed reason text (never an error body, header,
password or path), and is retried every 30 s; one that later connects becomes available without
a restart. A provider that drops after connecting keeps its own reconnect behaviour; while it is
down it reports unavailable.

`TSUKURU_PROVIDER` stays, with a new meaning: when set, only that provider is built (tests and
the demo depend on this). Unset means "all". The existing validation (unknown value → exit 2)
is unchanged.

The Node starts and serves even when no provider is available. The desktop app therefore never
shows the provider error dialog for a missing agent.

### `provider.Router`

A new type that implements the existing `provider.Provider` interface and holds the providers.
`commands.Service`, idempotency, the ledger and the handlers keep talking to one `Provider`.

- **Events**: the Router merges every provider's channel into one, in each provider's order, and
  sets a new `Event.Provider` field (`"claude"`, `"opencode"`, `"fake"`).
- **Ownership**: the Router keeps a session → provider map, filled from every `Sessions` listing
  and every event. Calls that name a session (`SendPrompt`, `ReplyPermission`, `Abort`,
  `Messages`, `Usage`, `SessionErrors`) go to the owner. An unknown session answers the existing
  not-found error. After a restart the map is refilled from the log (see below) before recovery.
- **Listings**: `Sessions`, `SessionStatusMap` and `UnresolvedPermissions` are the union over
  available providers. `provider.Session` gains a `Provider` field.
- **Session ids are not rewritten.** Prefixing would break the link to every session already in
  the log. Claude ids are UUIDs and OpenCode ids start with `ses_`, so they do not collide in
  practice; if two providers ever report the same id, the Router refuses to route it, logs one
  fixed line, and the session is absent from listings.
- **Capabilities**: the Router reports the union; each provider's own capabilities are exposed
  per provider through `GET /providers`.

### Recovery

Today `RunRecovery` fails when `UnresolvedPermissions` fails, so it never guesses. With several
providers a down OpenCode must not block Claude's recovery. The Router returns the union of the
available providers plus a typed `ErrProvidersUnavailable` naming the ones it could not ask.
Recovery reconciles the commands whose session belongs to an available provider and leaves the
others in `DISPATCHED`; they are reconciled on the next recovery pass after that provider comes
back. This is the one change inside `commands`.

### Log

Migration 008 adds a nullable `provider` column to `events`, written for every provider row and
command row whose session's provider is known. Old rows stay NULL; the Router treats a session
whose newest row has a NULL provider as unowned until a listing claims it.

### API

- `GET /api/v1/providers` → `[{name, status: "available"|"unavailable", reason?, version?}]`.
- `GET /api/v1/node` keeps its `provider` field during the transition, reporting the first
  available provider, and is marked deprecated in `openapi.yaml`.
- Every session object gains `provider`.

## 2. Projects

### Storage

Migration 008 also creates:

```sql
CREATE TABLE projects (
  id         TEXT PRIMARY KEY,           -- "prj-" + random hex
  path       TEXT NOT NULL,              -- absolute, cleaned, as the user chose it
  path_key   TEXT NOT NULL UNIQUE,       -- comparison key (lowercased on Windows)
  name       TEXT NOT NULL,
  created_at TEXT NOT NULL
);
```

- The path is made absolute and cleaned when the project is added and never changes.
- Uniqueness and matching compare `path_key`, so on Windows `C:\Users\…\Tsukuru` and
  `c:\users\…\tsukuru` are the same project.
- The default name comes from the folder name: dashes and underscores become spaces and each
  word is capitalised (`champions-draw` → "Champions Draw", `tsukuru` → "Tsukuru"). The user
  can rename at any time; renaming never touches the path. A name is 1–80 characters after
  trimming.

### Session membership

Computed when a list is read, never stored:

- A session belongs to a project when its working directory equals the project path or is
  inside it. The test is on path segments: `projects\tsukuru-worktrees` is not inside
  `projects\tsukuru`.
- The deepest matching project wins, so every session belongs to at most one project.
- Adding, renaming or removing a project re-sorts sessions immediately; nothing migrates.
- Sessions in no project appear in no project list.

**Approvals are never hidden.** A pending approval whose session belongs to no project still
appears in the Approvals inbox, grouped under "Other folders". Hiding it would leave that agent
waiting with no sign.

### Removing a project

`DELETE` removes the registration only. The folder, the provider's sessions and the event log
are untouched.

### History

Old log rows keep the `project_id` the provider stamped. Project-scoped history is found through
the project's sessions, so `GET /projects/{id}/commands` now takes a Tsukuru project id and
returns the commands of its sessions (same shape, same 1000 cap).

### API

| Method and path | Purpose |
|---|---|
| `GET /projects` | every project: id, name, path, session counts per provider, waiting approvals, busy sessions |
| `POST /projects` `{path, name?}` | add; 400 when the folder does not exist or is not a directory, 409 when already added |
| `PATCH /projects/{id}` `{name}` | rename |
| `DELETE /projects/{id}` | unregister (204) |
| `GET /projects/{id}/sessions` | the project's sessions from every provider, with status and provider |
| `GET /projects/{id}/commands` | as today, scoped by membership |
| `GET /projects/{id}/repo` | the repository summary (section 4) |

## 3. New sessions and adding projects

### Starting a session

`POST /api/v1/projects/{id}/sessions` `{provider, prompt}` → 202 `{session_id}`, with the
existing `Idempotency-Key` support.

- The prompt is required: Claude writes no transcript until the first message, and a project
  should not fill with empty sessions.
- The folder is always the project path. The Node refuses to start a session anywhere that is
  not a registered project: a paired device can start agents only in folders the user added.
- An unavailable provider is 409 with a fixed text.
- A new `Provider` method, `CreateSession(ctx, dir, prompt) (sessionID, error)`, and a
  `CreateSession` capability:
  - **Claude**: spawn `claude` with its working directory set to `dir` and no `--resume`, inside
    the existing Job Object; the session id is taken from the first `system`/`init` message.
    Everything after that is the existing per-session process.
  - **OpenCode 1.x and 2.x**: create a session bound to `dir`, then send the prompt. The exact
    calls (directory parameter, 2.x route) are **unverified** and need a read-only live check
    before the slice that builds them.
  - **Fake**: adds a session with that directory.

### Suggestions

`GET /api/v1/projects/suggestions` → folders where any available provider has sessions,
excluding folders already added. A session's directory is lifted to its Git repository root
(the nearest ancestor holding `.git`, stopping at the drive root), so sessions in
`tsukuru\web` suggest `tsukuru`. Each suggestion carries `path`, default `name`, session counts
per provider and `git: true|false`.

### Folder browser

`GET /api/v1/fs/dirs?path=` → the subfolders of one folder.

- With no `path`: the user's home folder and the drive roots.
- Folders only, never file names; nothing inside a folder is read except to test for `.git`.
- At most 500 entries per level, sorted by name; `truncated` when cut.
- Each entry: `name`, `path`, `git`, `project_id` (when that exact folder is already a project).
- Read-only and authenticated like every API route. A path that does not exist or is not a
  directory is 404 with a fixed text (the path is not echoed).
- Symbolic links and junctions are listed by name but not followed when testing for `.git`.

## 4. UI

Applies to web and desktop; the mobile app follows in its own slice (section 6).

### Navigation and icons

- Primary navigation: **Projects**, **Approvals** (with a count), **Settings**. The Activity tab
  is removed. **This deviates from `design.md` §8**, which lists Activity on desktop and mobile;
  §8 is updated in the same change and the deviation is recorded in `PLAN.md`.
- Icons follow `design.md` §18: line icons, 1.5–2 px stroke, monochrome, for recognition. They
  are inline SVG components in the web client (no icon font, no runtime fetch, no
  `innerHTML`). Provider icons are neutral symbols (a spark for Claude, a terminal for OpenCode),
  not brand logos.

### Projects home (bento)

- Header: "Projects", a summary line ("4 projects · 1 waiting · 2 working"), **Add project**.
- One cell per project: name, path, session counts with provider badges, waiting and working
  counts.
- **Cell size follows attention** (`design.md` §6.1): a project with a waiting approval gets the
  large cell and a short list of its sessions; a project with a working agent gets a wide cell;
  quiet projects are small. A dashed **Add project** cell closes the grid.
- One column on narrow screens, in that same priority order.

### Project screen

- Header: back to Projects, folder icon, the name with a rename control, **New session**, the
  fixed path, then the branch and the summary line ("3 sessions · 1 waiting · 1 working").
- Bento cells, in `design.md` §9 order:
  1. **Attention**: the waiting approvals of this project, with Approve and Reject.
  2. **Sessions** (the large cell): every provider's sessions, each with its subfolder, provider
     badge, status and age.
  3. **Changes**: files, `+a −r`, staged and unstaged counts; opens the existing diff view.
  4. **Repository** (full width): origin, branch and the branch it came from, ahead/behind its
     upstream, the commit identity, the GitHub user, stashes and tags, and the last commit
     (short hash, subject, author, time).
  5. **Recent activity**: the top of this project's chronicle (the content of the removed
     Activity tab, scoped to the project).

### New session sheet

Provider choice (unavailable providers greyed out with their reason), a required first prompt,
Cancel and Start. On success the new session opens.

### Welcome and Add project

- With no projects, the app opens on "Add your first project"; afterwards the same screen opens
  from **Add project**.
- Left: suggestions with one-click Add. Right: the folder browser with breadcrumbs, a Git marker
  per folder and "added" on existing projects. Choosing a folder shows the editable name and the
  fixed path before **Add project**.

### Repository summary (`GET /projects/{id}/repo`)

Read-only Git and `gh` calls, run in the project folder with the same process limits as the
existing `git/status` handler:

| Field | Source |
|---|---|
| `origin` | `git remote get-url origin`, **with any `user:password@` or `user@` removed** before it leaves the Node; scp-style `git@host:owner/repo` is shown as `host/owner/repo` |
| `branch`, `base` | `git rev-parse --abbrev-ref HEAD`; `base` only when an upstream or `init.defaultBranch` gives one |
| `ahead`, `behind` | `git rev-list --left-right --count @{u}...HEAD`; absent without an upstream. No fetch: counts reflect the last fetch |
| `identity` | `git config user.name`, `git config user.email` |
| `github_user` | `gh api user --jq .login`, only when `gh` is on `PATH` and signed in; otherwise absent, never an error |
| `stashes`, `tags` | `git stash list` count; newest tag reachable from `HEAD` |
| `last_commit` | `git log -1` short hash, subject, author name, author time |

A folder that is not a Git repository answers `{"git": false}` and the cell shows "Not a Git
repository". No field ever carries a token; a sentinel-secret test covers `origin`.

## 5. Security notes

- New surface: the folder browser lists directory names on the Node's disk to any paired
  device. It is read-only, directories only, capped, authenticated, and never echoes a refused
  path. This needs an explicit security review in its slice.
- Starting sessions is limited to registered project folders.
- `origin` is credential-stripped on the Node; `gh` output is reduced to the login.
- All new text renders as text (no `innerHTML`), and no new value is logged beyond fixed lines.
- The existing invariants in `AGENTS.md` are unchanged.

## 6. Delivery

Too large for one change. Proposed order, each a reviewable slice with a green boundary:

1. **Router core**: `provider.Router`, `Event.Provider`, migration 008 (`events.provider`),
   ownership map, availability and retry, recovery with `ErrProvidersUnavailable`,
   `GET /providers`, the Node starting with no provider. Fixes the desktop crash on its own.
2. **Projects store and API**: `projects` table, membership, CRUD, project-scoped sessions and
   commands, "Other folders" in approvals.
3. **Suggestions and folder browser** (with its security review).
4. **CreateSession**: interface and fake, then Claude, then OpenCode after its live check.
5. **Repository summary** endpoint.
6. **Web UI**: icons and navigation (Activity removed, `design.md` §8 updated), projects bento,
   project screen, new session sheet, welcome and add project.
7. **Mobile**: projects list and new session in the Expo app.

## Open items (need a live check or a user decision before their slice)

- OpenCode session creation for a directory, on 1.x and 2.x.
- Whether Claude's `init` message reliably arrives before any permission request on a fresh
  session (observed only on resume so far).
- The mockups used sample counts; the real `GET /projects` payload decides the bento sizing
  thresholds in slice 6.
