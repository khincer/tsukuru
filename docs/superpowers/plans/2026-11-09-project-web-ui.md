# Project Web UI (slice 6) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The web client (and the desktop app that embeds it) is project-first: projects are the home and the core of navigation, a project opens on a bento overview of everything its agents are doing, a new session starts from a project, and a folder becomes a project from a welcome screen.

**Architecture:** `Shell` keeps owning every snapshot: next to the coalesced sessions and approvals loaders it gets a coalesced `projects` loader (`GET /projects`), read on boot and after every project mutation. Membership is the Node's: a session belongs to the Tsukuru project named by `Session.project`, an approval by `Approval.project` (never `Session.project_id`, which is the provider's own stamp). The home and the project screen derive their counts live from the held sessions, statuses and approvals, so a stream event moves a cell without a refetch. Per-project reads that are not in the stream (`/projects/{id}/repo`, the Changes cell's `/git/status`, `/providers`, `/projects/suggestions`, `/fs/dirs`) are fetched by the screen that shows them. Icons are inline SVG React components. Hash routes: `#/` (home, or the welcome screen with no projects), `#/projects/{id}`, `#/add`, `#/sessions/{id}`, `#/approvals`, `#/settings`; `#/activity` lands on the home.

**Tech Stack:** React 19, Vite 8, TypeScript, Vitest + Testing Library + jsdom. Types from `web/src/api/schema.d.ts` (generated, not edited).

**Spec:** `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`, section 4 "UI" and delivery slice 6.

## Global Constraints

- Strict TDD: a failing test first, keep its real failing output, then code. Never leave the tree red; one commit per task.
- Workdir `web`: `npm run typecheck`, `npm test`, `npm run build`, `npm run test:dist`. `node/` and `desktop/` (`-tags stubweb`) tests and `mobile/` typecheck + test stay green.
- All files LF. Conventional commits, no AI attribution. Never push, no PR, no `git stash`, no `git checkout -- <file>`.
- `design.md`: tokens only, bento by flow (§6.1, no `grid-template-areas`), cells in §9 order which is the §20 collapse order, quiet cells (no shadow, no per-cell colour), the accent only for a working agent and a waiting approval, §11 glyph beside the word, §18 line icons.
- Security invariants in `AGENTS.md`: no `console.*`, no `innerHTML`/`dangerouslySetInnerHTML`, everything rendered as text, the token only in the `Authorization` header. A folder path may ride the `/fs/dirs` query, never a log.

## Review Focus

1. **Membership is the Node's**: a session is in a project only when `Session.project` names it; `project_id` is never read for that. Pinned in Task 3 and Task 4.
2. **Approvals are never hidden**: the inbox groups by `Approval.project`, `null` (or a project the client does not hold) under "Other folders", and a pending approval whose session is not loaded yet is still counted. Pinned in Task 7.
3. **Starting a session is one action**: one `Idempotency-Key` per Start, a disabled Start while in flight, fixed text per error code (never the Node's message), and the new session opens only after the sessions snapshot holds it. Pinned in Task 5.
4. **The welcome screen never guesses**: "added" folders link to their project, a 409 says "already added", `unknown_folder` and `folder_busy` have fixed text, a truncated listing says so. Pinned in Task 6.
5. **Cell size follows attention**: thresholds below, pinned in Task 3.

## Bento thresholds

Decided from the real `GET /projects` payload (`ProjectSummary`: `sessions` per provider, `waiting`, `busy`), evaluated live from the held snapshot:

| Project state | Cell | Content |
|---|---|---|
| `waiting ≥ 1` (a pending approval of a member session) | `cell--large`: two tracks wide, two rows tall | name, path, provider badges, "N waiting · M working", the three most urgent sessions (waiting first, then working, then newest) |
| `waiting = 0`, `busy ≥ 1` | `cell--wide`: two tracks | name, path, provider badges, "M working" |
| quiet | `cell` | name, path, provider badges |

The grid order is waiting, then working, then quiet; inside each group the projects keep the Node's order (oldest first), so the grid does not reshuffle on a refetch. The dashed **Add project** cell is always last. One column on narrow screens keeps the same order (the DOM order). On the project screen the Sessions cell is the large one (`cell--large`) whenever it holds a session, Repository is full width (`cell--full`), Recent activity is wide.

---

### Task 1: Navigation and icons

**Files:**
- Create: `web/src/components/icons.tsx`, `web/src/components/icons.test.tsx`
- Modify: `web/src/components/Nav.tsx`, `web/src/components/Nav.test.tsx`, `web/src/route.ts`, `web/src/route.test.ts`, `web/src/components/App.tsx`, `web/src/components/App.test.tsx`, `web/src/styles.css`, `design.md` §8, `PLAN.md`
- Delete: `web/src/components/ActivityScreen.tsx`, `web/src/components/ActivityScreen.test.tsx`

**Interfaces:**
- Produces: `Icon` components (`FolderIcon`, `PlusIcon`, `BackIcon`, `PencilIcon`, `TrashIcon`, `GitIcon`, `ProjectsIcon`, `InboxIcon`, `SettingsIcon`, `SparkIcon`, `TerminalIcon`, `BoxIcon`), each an `<svg>` with `aria-hidden="true"`, `focusable="false"`, `stroke="currentColor"`, `stroke-width` 1.75, no fill; `ProviderBadge({ name, count? })` (icon + the provider's label as text).
- `Route` loses `activity` and gains `add`; `parseRoute('#/activity')` is `projects`; `#/add` is `add`.
- `Nav`: Projects, Approvals (count), Settings, each with its icon.

- [x] **Step 1: Write the failing tests**: icons are hidden, stroked and drawn without markup strings; provider icons; Nav lists three items; `#/activity` → projects; `#/add`.
- [x] **Step 2: Run** `npm test` — expect FAIL.
- [x] **Step 3: Implement**, update `design.md` §8 and `PLAN.md`.
- [x] **Step 4: Run** — expect PASS.
- [x] **Step 5: Commit** `feat(web): project-first navigation with line icons`.

---

### Task 2: Client calls and the test side channel

**Files:**
- Modify: `web/src/api/client.ts`, `web/src/api/client.test.ts`, `web/src/test/fetch.ts`, `web/src/test/harness.tsx`

**Interfaces:**
- Produces on `api`: `providers()`, `projects()`, `createProject(path, name?)`, `renameProject(id, name)`, `deleteProject(id)`, `suggestions()`, `dirs(path?)`, `repo(id)`, `createSession(projectId, provider, prompt)` (idempotent, POST, 202 body `{session_id}`).
- Test harness: the project reads (`GET /projects`, `/providers`, `/projects/suggestions`, `/fs/dirs`, `/projects/{id}/repo`, `/git/status`) are answered apart from the queue, like usage, with defaults (one project `p1`) and a `stubSide` to script them; the fixture `one()` defaults `project: 'p1'`.

- [x] Steps 1–5 as above. Commit `feat(web): client calls for projects, providers and folders`.

---

### Task 3: Projects home

**Files:**
- Create: `web/src/components/ProjectsHome.tsx`, `web/src/components/ProjectsHome.test.tsx`
- Modify: `web/src/components/App.tsx`, `web/src/components/App.test.tsx`, `web/src/styles.css`, `web/src/styles.test.ts`

**Interfaces:**
- `ProjectsHome({ projects, sessions, status, approvals })`: header "Projects", summary "N projects · W waiting · K working" (W and K count projects), **Add project** link to `#/add`; the bento above; a dashed Add project cell last.
- `Shell` loads `GET /projects` with the other snapshots; the route waits for it; a failure is the shell's notice with Retry.

- [x] Steps 1–5. Commit `feat(web): the projects home is a bento of projects`.

---

### Task 4: Project screen

**Files:**
- Modify: `web/src/components/ProjectScreens.tsx`, `web/src/components/ProjectScreens.test.tsx`, `web/src/components/SessionScreen.tsx`, `web/src/components/App.tsx`, `web/src/components/App.test.tsx`, `web/src/styles.css`

**Interfaces:**
- `ProjectScreen({ project, sessions, status, approvals, events, refetch, onChanged, onRemoved, onNewSession?, children })`.
- Header: back link, folder icon, name, Rename (inline form, `PATCH`), New session, Remove (inline confirm, `DELETE`), the path, then branch and "N sessions · W waiting · K working" (sessions).
- Cells in §9 order: Attention (the project's pending approvals, reusing `Approvals` per session), Sessions (subfolder relative to the project path, provider badge, status, age, link to the session screen), Changes (`/git/status` of a member session: files, `+a −r`, staged and unstaged, and the existing diff disclosure), Repository (full width, from `/projects/{id}/repo`, "Not a Git repository" when `git:false`), Recent activity (top of the project's chronicle). The command trace stays below the grid.
- The session screen's way back uses `Session.project`.

- [x] Steps 1–5. Commit `feat(web): the project screen`.

---

### Task 5: New session sheet

**Files:**
- Create: `web/src/components/NewSession.tsx`, `web/src/components/NewSession.test.tsx`
- Modify: `web/src/components/ProjectScreens.tsx`, `web/src/components/App.tsx`, `web/src/components/App.test.tsx`, `web/src/styles.css`

**Interfaces:**
- `NewSessionSheet({ projectId, onCancel, onStarted })`: a labelled dialog region; providers from `GET /providers` as radios, unavailable ones disabled with their reason; a required prompt; Cancel and Start. Start sends one `POST /projects/{id}/sessions` with an `Idempotency-Key`; on 202 `onStarted(session_id)`, which refetches the sessions snapshot and then opens `#/sessions/{id}`.
- Error text by code: `provider_unavailable`, `unknown_project`, `bad_request`, `idempotency_key_reused`, `provider_error`; anything else through `errorText`.

- [x] Steps 1–5. Commit `feat(web): start a session from a project`.

---

### Task 6: Welcome and Add project

**Files:**
- Create: `web/src/components/AddProject.tsx`, `web/src/components/AddProject.test.tsx`
- Modify: `web/src/components/App.tsx`, `web/src/components/App.test.tsx`, `web/src/styles.css`

**Interfaces:**
- `AddProject({ first, onAdded })`: heading "Add your first project" (no projects) or "Add project". Left: suggestions with one-click **Add**. Right: the folder browser (`/fs/dirs`), breadcrumbs from the listed path, Up from `parent`, a Git marker, "added" linking to the existing project, the truncated notice, fixed text for `unknown_folder` and `folder_busy`. **Use this folder** shows the editable name and the fixed path, then **Add project** (`POST /projects`; 409 → "That folder is already a project.").
- `#/` with no projects renders it with `first`; `#/add` renders it; a successful add reloads projects and sessions and opens the new project.

- [x] Steps 1–5. Commit `feat(web): add a project from a suggestion or a folder`.

---

### Task 7: Approvals grouped by project

**Files:**
- Modify: `web/src/components/ApprovalsScreen.tsx`, `web/src/components/ApprovalsScreen.test.tsx`, `web/src/components/App.tsx`

**Interfaces:**
- `ApprovalsScreen({ projects, sessions, approvals, events, refetch })`: one group per project with a pending approval (project order), then "Other folders" for `project: null` or a project the client does not hold. Inside a group, one `Approvals` per session; a pending approval whose session is not loaded is counted in its group.

- [x] Steps 1–5. Commit `feat(web): group the approvals inbox by project`.

---

## Deviations

- **Navigation** (spec-approved): Projects, Approvals, Settings; Activity and `ActivityScreen` are removed, `#/activity` lands on Projects; `design.md` §8 and `PLAN.md` record it.
- **Home summary counts projects**: "4 projects · 1 waiting · 2 working" counts projects with a pending approval and projects with a busy session. The project header counts sessions ("3 sessions · 1 waiting · 1 working": sessions with a pending approval, busy sessions).
- **Counts are live, not from `ProjectSummary`**: the home and the project screen derive sessions, waiting and working from the held snapshot and stream (`Session.project`, `Approval.project`, `state.status`), so a status event moves a cell without a refetch. `GET /projects` supplies id, name and path; it is re-read on boot, Retry and every add, rename or remove (with sessions and approvals, whose membership it decides).
- **No single-project skip**: the old index skipped to the only project; the home is always the bento, so the shape of the grid is the same with one project or ten.
- **Changes cell**: the Node has no project-level git status, so the cell reads `/git/status` of a member session (the one at the project folder, else the first) and says "Changes show once an agent works here." when there is none. A `/git/status?project_id=` would close that gap; not built (Node out of scope, and the session read already covers every project an agent works in).
- **Attention cell** goes wide while it holds approval cards; the Sessions cell is the large one whenever the project has a session.
- **New session sheet** is an inline labelled `role="dialog"` region under the header, not a modal: the project stays in view and jsdom has no `showModal`. Escape and Cancel close it and return focus to New session. The new session opens only after the coalesced sessions read that follows the 202.
- **Approval card "Project"** now shows the Tsukuru project's name ("Not in a project" otherwise) instead of the provider stamp `project_id`.
- **Inbox placement**: an approval goes in the group of its own `Approval.project` (null, or a project the client does not hold, is "Other folders"); a loaded session named by it gets a card there even when the session's own project differs, so no approval is ever left without one.
- **Remove** is an inline confirm ("Remove project" / Cancel) stating that the folder, sessions and history stay; a 404 counts as removed.
- **Test harness**: the project-screen reads are answered apart from the fetch queue (`stubSide`, defaults: one project `p1`), `/git/status` only while a project route is shown; `one()` and `approvalsFor()` default `project: 'p1'`.
- **First failing runs**: Task 1 `#/activity` parsed as `activity` and Nav listed four items; Tasks 3, 5 and 6 failed to resolve their new module (`./ProjectsHome`, `./NewSession`, `./AddProject`); Task 4 failed all 17 rows on the old `ProjectScreen` props; Task 7 failed on the grouping rows and the card's Project fact.

## Out of this slice

Mobile (slice 7). Node changes unless a real API gap is found.
