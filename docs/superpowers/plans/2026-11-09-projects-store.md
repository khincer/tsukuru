# Projects Store and API (slice 2) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The user registers folders as projects; every provider's sessions are sorted into them at read time, and the API serves projects, their sessions, their commands and the project of every pending approval.

**Architecture:** A pure `projects` package owns the path rules (clean, comparison key, default name, name validation) and membership (path-segment containment, deepest project wins). The `projects` table lives in the existing SQLite file (migration 009), next to `credential` and `push_token`, and is not part of the event log. The API reads the registered projects and the Router's session listing on every request and computes membership there; nothing about membership is stored, so adding, renaming or removing a project re-sorts sessions immediately.

**Tech Stack:** Go 1.27 (`node/`, module `tsukuru/node`), SQLite via the existing `events.Store`, OpenAPI in `protocol/openapi.yaml` with generated types in `web/` and `mobile/`.

**Spec:** `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`, section 2 and delivery slice 2.

## Global Constraints

- Strict TDD: a failing test first, keep its real failing output, then code. Never leave the tree red; commit per task.
- Workdir `node`: `go test -count=1 ./...`, `go vet ./...`, `gofmt -l .` prints nothing, `GOOS=linux go vet ./...` passes.
- After each API change: `npm run gen:types` in `web/` and `mobile/`, committed with the change; `npm run typecheck` and `npm test` stay green in both.
- All files LF. Conventional commits, no AI attribution, no "claude" in branch names. Never push.
- `provider.Session.Directory` already exists and is filled by every adapter (Claude: the transcript `cwd`; OpenCode 1.x `directory`, 2.x `location.directory`; Fake: whatever a test seeds). No adapter changes.
- No refused path, name or provider text in an error body or a log line: errors are fixed text, logs are fixed lines.
- Project ids are `"prj-"` + 16 lowercase hex characters from `crypto/rand`.
- Security invariants in `AGENTS.md` are unchanged.

## Review Focus

1. **Segment containment**: `C:\p\tsukuru-worktrees` is not inside `C:\p\tsukuru`, and a drive root project (`C:\`) contains everything on that drive. Pinned in Task 1 (`TestMatchIsBySegment`, `TestMatchDriveRoot`).
2. **Windows case folding** applies to the key only; the stored `path` keeps the user's spelling. Pinned in Task 1 (`TestKeyFoldsCaseOnWindows`) and Task 2 (`TestCreateProjectDuplicateKey`).
3. **Approvals are never hidden**: an approval whose session is in no project, or whose session the provider does not list, is still returned with `project: null`. Pinned in Task 4 (`TestApprovalsCarryProject`).
4. **No echo**: a refused `path` never appears in the 400 body, and no log line carries it. Pinned in Task 3 (`TestCreateProjectRefusalEchoesNothing`).
5. **History scope**: `GET /projects/{id}/commands` selects by the project's current member sessions, not by the provider-stamped `project_id` of old rows. Pinned in Task 5 (`TestProjectCommandsByMembership`).

---

### Task 1: Path rules and membership

**Files:**
- Create: `node/internal/projects/projects.go`, `node/internal/projects/projects_test.go`

**Interfaces:**
- Produces:
  - `func Clean(p string) (string, error)` — `filepath.Clean` of an absolute path; a relative or empty path is `ErrNotAbsolute`.
  - `func Key(p string) string` — the comparison key: `filepath.Clean`, trailing separator dropped except on a root, lowercased when `runtime.GOOS == "windows"` (the fold is `keyFor(goos, p)` so both branches are tested on every OS).
  - `func DefaultName(p string) string` — the last path element, `-` and `_` become spaces, runs of spaces collapse, each word's first rune upper-cased, cut to 80 runes; a root (no element) is `"Project"`.
  - `func ValidName(s string) (string, bool)` — trimmed, 1–80 runes.
  - `type Root struct{ ID, Key string }`; `func Match(roots []Root, dir string) (string, bool)` — the id of the deepest root whose key equals `Key(dir)` or is a path-segment prefix of it; a relative `dir` matches nothing.

- [ ] **Step 1: Write the failing tests** `TestCleanRejectsRelative`, `TestCleanCleans`, `TestKeyFoldsCaseOnWindows` (`keyFor("windows", "C:\\Users\\X") == keyFor("windows", "c:\\users\\x")`, `keyFor("linux", "/A") != keyFor("linux", "/a")`), `TestDefaultName` (`champions-draw` → `Champions Draw`, `tsukuru` → `Tsukuru`, `my__app-v2` → `My App V2`, 100-char name → 80 runes, root → `Project`), `TestValidName` (`"  x  "` → `"x"`; `""`, `"   "`, 81 runes refused; 80 runes accepted), `TestMatchIsBySegment`, `TestMatchDeepestWins`, `TestMatchDriveRoot`, `TestMatchRelativeDirNever`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/projects/` — expect FAIL: package has no non-test Go files / `undefined: Clean`.
- [ ] **Step 3: Implement** `projects.go`.
- [ ] **Step 4: Run** the same command — expect PASS.
- [ ] **Step 5: Commit** `feat(projects): add path rules and session membership`.

---

### Task 2: The projects table

**Files:**
- Create: `node/internal/events/migrations/009_projects.sql`, `node/internal/events/projects.go`, `node/internal/events/projects_test.go`
- Modify: any schema test that pins the migration count (`node/internal/events/schema_test.go`)

**Interfaces:**
- Produces:
  - `type Project struct { ID, Path, Key, Name string; CreatedAt time.Time }`
  - `var ErrProjectExists = errors.New("events: project already added")`
  - `func (s *Store) CreateProject(ctx, path, key, name string) (Project, error)` — `ErrProjectExists` when `key` is taken.
  - `func (s *Store) Projects(ctx) ([]Project, error)` — oldest first, never nil.
  - `func (s *Store) Project(ctx, id string) (Project, bool, error)`
  - `func (s *Store) RenameProject(ctx, id, name string) (Project, bool, error)`
  - `func (s *Store) DeleteProject(ctx, id string) (bool, error)`

Migration body:

```sql
CREATE TABLE projects (
  id         TEXT PRIMARY KEY,
  path       TEXT NOT NULL,
  path_key   TEXT NOT NULL UNIQUE,
  name       TEXT NOT NULL,
  created_at TEXT NOT NULL
);
```

- [ ] **Step 1: Write the failing tests** `TestCreateProjectRoundTrip` (id shape `^prj-[0-9a-f]{16}$`, read back by `Project` and `Projects`), `TestCreateProjectDuplicateKey` (`errors.Is(err, ErrProjectExists)`, first row unchanged), `TestProjectsOldestFirst`, `TestRenameProject` (name changes, path and key do not; unknown id → `false`), `TestDeleteProject` (gone; unknown → `false`; no event row appended), `TestMigration009OnExistingLog`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/events/ -run Project` — expect FAIL: `undefined: ErrProjectExists`.
- [ ] **Step 3: Implement** the migration and `projects.go` (plain SQL on `s.db`, no `Changed` wake-up, like `credentials.go`).
- [ ] **Step 4: Run** `go test -count=1 ./internal/events/` — expect PASS.
- [ ] **Step 5: Commit** `feat(events): store registered projects`.

---

### Task 3: Project CRUD endpoints

**Files:**
- Create: `node/internal/api/projects.go`, `node/internal/api/projects_test.go`
- Modify: `node/internal/api/handlers.go` (routes), `protocol/openapi.yaml`, `web/src/api/schema.d.ts`, `mobile/src/api/schema.d.ts` (generated)

**Interfaces:**
- Consumes: `projects.Clean/Key/DefaultName/ValidName/Match` (Task 1), the store methods (Task 2), `provider.Provider.Sessions`, `Store.SessionStatus`, `Store.Pending`.
- Produces:
  - `GET /api/v1/projects` → 200 `{as_of_seq, projects: [{id, name, path, created_at, sessions: {<provider>: n}, waiting, busy}]}`, oldest first. `sessions` counts member sessions per provider (only providers with at least one); `waiting` counts pending approvals whose session is a member; `busy` counts member sessions whose latest status is `busy`. A failed provider listing is 502 as on `GET /sessions`.
  - `POST /api/v1/projects` `{path, name?}` → 201 `Project` (`{id, name, path, created_at}`); 400 `bad_request` "path must be an existing folder" for an empty, relative, missing or non-directory path; 400 "name must be 1 to 80 characters"; 409 `project_exists` "project already added".
  - `PATCH /api/v1/projects/{project_id}` `{name}` → 200 `Project`; 400 for a bad name; 404 `unknown_project` "no such project".
  - `DELETE /api/v1/projects/{project_id}` → 204; 404 `unknown_project`.
  - Schemas `Project`, `ProjectSummary`, `ProjectsResponse`, `CreateProjectRequest`, `RenameProjectRequest`.

- [ ] **Step 1: Write the failing tests** `TestCreateProject` (201, schema `Project`, default name from the folder), `TestCreateProjectWithName`, `TestCreateProjectRejects` (missing field, empty, relative, missing folder, a file, bad name → 400), `TestCreateProjectRefusalEchoesNothing` (a refused path containing a sentinel never appears in the body or the log), `TestCreateProjectDuplicateIs409` (same folder in another case on Windows, same spelling everywhere), `TestRenameProject`, `TestDeleteProject` (204, then 404; the folder still exists), `TestListProjectsCounts` (two projects, fake sessions in each with directories and providers, one busy, one pending approval, one session outside every project → counts exact), `TestProjectsNeedTheToken`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/api/ -run Project` — expect FAIL: 404 `no such route`.
- [ ] **Step 3: Implement** the handlers and routes, then the `openapi.yaml` paths and schemas; run `npm run gen:types` in `web/` and `mobile/`.
- [ ] **Step 4: Run** `go test -count=1 ./internal/api/` (including `TestPathsDefined`), `npm run typecheck` in `web/` and `mobile/` — expect PASS.
- [ ] **Step 5: Commit** `feat(api): register, list, rename and remove projects`.

---

### Task 4: Project sessions and the project of every session and approval

**Files:**
- Modify: `node/internal/api/projects.go`, `node/internal/api/handlers.go` (`sessions`, `approvals`), `protocol/openapi.yaml`, generated `schema.d.ts` files, web and mobile test fixtures that build a `Session` or an `Approval`
- Test: `node/internal/api/projects_test.go`

**Interfaces:**
- Produces:
  - `GET /api/v1/projects/{project_id}/sessions` → 200 `SessionsResponse` with only the project's member sessions, every provider, each with `status` and `provider`; 404 `unknown_project`.
  - Every `Session` object (`GET /sessions` and the project list) gains `project`: the Tsukuru project id it belongs to, or `null`.
  - Every `Approval` (`GET /approvals`) gains `project`: the Tsukuru project id of its session, or `null` when the session is in no project or the provider does not list it ("Other folders"). A failed provider listing does not fail `GET /approvals`: every `project` is then `null` and one fixed line is logged.

- [ ] **Step 1: Write the failing tests** `TestProjectSessions` (only members, deepest project wins between a parent and a child project), `TestProjectSessionsUnknownIs404`, `TestSessionsCarryProject` (member → id, non-member → `null`, schema-valid), `TestApprovalsCarryProject` (member → id; outside every project → `null`; unlisted session → `null`; listing failure → 200 with `null`).
- [ ] **Step 2: Run** `go test -count=1 ./internal/api/ -run 'ProjectSessions|CarryProject'` — expect FAIL.
- [ ] **Step 3: Implement**, update `openapi.yaml` (`Session.project`, `Approval.project`, both required and nullable), regenerate types, add `project: null` to the web and mobile fixtures the type change breaks.
- [ ] **Step 4: Run** `go test -count=1 ./internal/api/`; `npm run typecheck && npm test` in `web/` and `mobile/` — expect PASS.
- [ ] **Step 5: Commit** `feat(api): sort sessions and approvals into projects`.

---

### Task 5: Project commands by membership

**Files:**
- Modify: `node/internal/api/handlers.go` (`projectCommands`), `node/internal/events/store.go` (replace `ProjectTransitions`/`ProjectKnown` with `SessionsTransitions`), `protocol/openapi.yaml` (description), tests in `node/internal/api/handlers_test.go` and `node/internal/events/store_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) SessionsTransitions(ctx, sessionIDs []string) ([]Event, error)` — every `command.transitioned` row of any of those sessions, ascending by seq, never nil; the ids travel as one JSON parameter (`json_each`), so there is no variable limit.
  - `GET /api/v1/projects/{project_id}/commands` takes a Tsukuru project id: 404 `unknown_project` when it is not registered; otherwise the commands of its current member sessions, same envelope and same 1000 cap.
  - `Store.ProjectTransitions` and `Store.ProjectKnown` are removed (their only caller is gone).

- [ ] **Step 1: Write the failing tests** `TestSessionsTransitions` (store), and rewrite the `TestProjectCommands*` family over a registered project with fake sessions: `TestProjectCommandsByMembership` (rows stamped with a provider project id but whose session is outside the project are excluded; rows of a member session with no stamp are included), `TestProjectCommandsCreatedAtIsTheFirstRow`, `TestProjectCommandsOrderIsStable`, `TestProjectCommandsKnownButEmpty`, `TestProjectCommandsUnknownProjectIs404`, `TestProjectCommandsNeedsTheToken`, `TestProjectCommandsCap`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/api/ ./internal/events/ -run 'ProjectCommands|SessionsTransitions'` — expect FAIL.
- [ ] **Step 3: Implement**; update the `listProjectCommands` description.
- [ ] **Step 4: Run** every gate in Global Constraints plus `desktop/` (`go vet -tags stubweb ./...`, `go test -count=1 -tags stubweb ./...`), `web/` (`npm run build`) and the LF check — expect PASS.
- [ ] **Step 5: Commit** `feat(api): scope project commands by membership`.

---

## Deviations

- **Migration number**: the spec puts the `projects` table in migration 008. Slice 1 shipped 008 with `events.provider` only, so the table is migration 009.
- **Relative paths**: the spec says the path "is made absolute". The Node refuses a relative path (400) instead of resolving it against its own working directory, which a remote client cannot know.
- **Field name**: the Tsukuru project of a session or an approval is `project` (id or `null`), because `Session.project_id` already carries the provider's own project stamp and keeps that meaning.
- **Root folder name**: a project at a drive or filesystem root has no folder name; its default name is `"Project"`.
- **UNC and device paths**: on Windows `POST /projects` accepts only drive-letter paths; `\\host\share` and `\\?\` paths are 400 (`projects.Clean`), so a paired device cannot make the Node open a network share. Added in Task 3 (`TestCleanRefusesUNCOnWindows`, `TestCreateProjectRefusesUNCOnWindows`).
- **Error codes**: the new 404 is `unknown_project` and the 409 is `project_exists` (both added to the `Error.code` enum), following `unknown_command`.
- **Project commands need the listing**: `GET /projects/{id}/commands` reads membership from the provider listing, so a failed listing is 502 (as on `GET /sessions`) where it used to read the log only.
- **Approvals with an unknown session**: when the provider does not list a pending approval's session (or the listing fails), its `project` is `null`, so it groups under "Other folders" rather than being hidden.

## Out of this slice

Suggestions and the folder browser (slice 3), `CreateSession` (slice 4), the repository summary (slice 5), the UI redesign (slice 6) and the mobile screens (slice 7). The web and mobile clients change only where the generated types require it.
