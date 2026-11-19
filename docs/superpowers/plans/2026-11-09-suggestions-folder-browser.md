# Suggestions and Folder Browser (slice 3) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Add project screen can offer the folders where agents already worked (lifted to their Git repository root) and let the user browse the Node's disk folder by folder, without ever learning a file name.

**Architecture:** A new `folders` package owns every disk read of this slice: listing the subfolders of one folder, testing a folder for `.git`, lifting a folder to its repository root, the top-level roots (home and drive roots) and a `Gate` that bounds how long and how many of these reads may run. It reuses the path rules of `projects` (`Clean`, `Key`, `DefaultName`) and stores nothing. The API adds `GET /projects/suggestions` (provider listing → distinct session folders → repository roots → minus registered projects) and `GET /fs/dirs` (one level of one folder), both running their disk work through one shared `Gate`.

**Tech Stack:** Go 1.27 (`node/`, module `tsukuru/node`), `golang.org/x/sys/windows` (already a direct dependency) for the drive list and drive types, OpenAPI in `protocol/openapi.yaml` with generated types in `web/` and `mobile/`.

**Spec:** `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`, section 3 ("Suggestions", "Folder browser"), section 5 and delivery slice 3.

## Global Constraints

- Strict TDD: a failing test first, keep its real failing output, then code. Never leave the tree red; commit per task.
- Workdir `node`: `go build ./...`, `go test -count=1 ./...`, `go vet ./...`, `gofmt -l .` prints nothing, `GOOS=linux go vet ./...` passes.
- After each API change: `npm run gen:types` in `web/` and `mobile/`, committed with the change; `npm run typecheck` and `npm test` stay green in both.
- All files LF. Conventional commits, no AI attribution, no "claude" in branch names. Never push.
- Paths reach the disk only after `projects.Clean`: absolute, cleaned, and on Windows drive-letter only (no UNC, no `\\?\`).
- No requested path in an error body or a log line: errors are fixed text, logs are fixed lines. The request log already records `r.URL.Path` only, never the query (`logReq`), so `?path=` is never logged.
- Nothing inside a listed folder is read except an `Lstat` of `<entry>\.git`; file names are read by the OS directory call but never leave the package.
- Security invariants in `AGENTS.md` are unchanged.

## Review Focus

1. **No file names, no echo**: a listing holds folders only, and a refused or missing path answers a fixed text. Pinned in Task 1 (`TestListFoldersOnly`) and Task 4 (`TestDirsRefusalEchoesNothing`).
2. **Links are not followed for `.git`**: a symlink or junction to a repository is listed with `git: false`. Pinned in Task 1 (`TestListLinkNotFollowedForGit`, `TestListJunctionNotFollowedForGit`).
3. **Bounded disk work**: at most 500 entries, a deadline and a concurrency cap; a hung drive answers 503 and pins at most the cap of goroutines. Pinned in Task 1 (`TestListCaps`) and Task 3 (`TestGateTimesOut`, `TestGateBusy`).
4. **Route collision**: `GET /projects/suggestions` wins over `/projects/{project_id}`, and `PATCH`/`DELETE /projects/suggestions` answer 405, not a rename or delete of a project with id `suggestions`. Pinned in Task 5 (`TestSuggestionsRouteDoesNotCollide`).
5. **Suggestions are lifted and de-duplicated**: `tsukuru\web` and `tsukuru` suggest `tsukuru` once, with the counts summed; an added folder is never suggested. Pinned in Task 5 (`TestSuggestionsLiftToRepoRoot`, `TestSuggestionsExcludeAdded`).

---

### Task 1: List the subfolders of one folder

**Files:**
- Create: `node/internal/folders/folders.go`, `node/internal/folders/folders_test.go`, `node/internal/folders/link_windows_test.go`

**Interfaces:**
- Produces:
  - `const MaxEntries = 500`
  - `type Entry struct{ Name, Path string; Git bool }`
  - `var ErrNotFolder = errors.New("folders: not a folder")` — the text never carries the path.
  - `func List(dir string) ([]Entry, bool, error)` — `dir` already cleaned by the caller. Reads the directory in batches, keeps folders only: a real folder is tested for `.git`; a symlink or a junction (`ModeSymlink` or `ModeIrregular`) is kept only when `os.Stat` says its target is a folder and is never tested for `.git`. Sorted by name (case-insensitive, then byte order), cut to `MaxEntries`, the bool is `truncated`. A missing path, a file, or an unreadable folder is `ErrNotFolder`.
  - `func HasGit(dir string) bool` — `os.Lstat(dir\.git)` succeeds (a folder, or the file a worktree uses).

- [ ] **Step 1: Write the failing tests** `TestListFoldersOnly` (files absent, folders present, sorted case-insensitively), `TestListMarksGit` (a `.git` folder and a `.git` file both mark), `TestListCaps` (`MaxEntries+3` folders → 500 entries, `truncated`; exactly 500 → not truncated), `TestListMissingAndFile` (`ErrNotFolder`, error text without the path), `TestListLinkNotFollowedForGit` (symlink to a repo: listed, `git: false`; skipped when the OS refuses symlinks), `TestListLinkToFileHidden`, `TestListJunctionNotFollowedForGit` (Windows: `mklink /J`).
- [ ] **Step 2: Run** `go test -count=1 ./internal/folders/` — expect FAIL: no non-test Go files / `undefined: List`.
- [ ] **Step 3: Implement** `folders.go`.
- [ ] **Step 4: Run** the same command — expect PASS.
- [ ] **Step 5: Commit** `feat(folders): list the subfolders of one folder`.

---

### Task 2: Repository roots and the top-level roots

**Files:**
- Create: `node/internal/folders/roots.go`, `node/internal/folders/roots_windows.go`, `node/internal/folders/roots_other.go`, `node/internal/folders/roots_test.go`

**Interfaces:**
- Produces:
  - `func GitRoot(dir string) (string, bool)` — the nearest of `dir` and its ancestors holding `.git` (`HasGit`), up to and including the volume root; `dir, false` when none does.
  - `func Roots() []Entry` — the user's home folder (when `os.UserHomeDir` answers and it is a folder), then the drive roots: Windows `GetLogicalDrives`, keeping fixed, removable and RAM drives (`GetDriveType`), never network drives; elsewhere `/`. Each with `Git` set.
  - `func Remote(dir string) bool` — Windows: the drive of `dir` is a network drive (`DRIVE_REMOTE`) or of unknown type; elsewhere `false`.

- [ ] **Step 1: Write the failing tests** `TestGitRootLifts` (`repo\web\src` → `repo`), `TestGitRootNearestWins` (nested repo), `TestGitRootNone` (`dir, false`), `TestGitRootWorktreeFile`, `TestRootsHasHomeAndAVolume` (home first, at least one root path, every path absolute), `TestRemoteLocalDrive` (the temp dir is not remote).
- [ ] **Step 2: Run** `go test -count=1 ./internal/folders/` — expect FAIL: `undefined: GitRoot`.
- [ ] **Step 3: Implement**.
- [ ] **Step 4: Run** the same command plus `GOOS=linux go vet ./...` — expect PASS.
- [ ] **Step 5: Commit** `feat(folders): lift folders to their repository and list the roots`.

---

### Task 3: Bound the disk work

**Files:**
- Create: `node/internal/folders/gate.go`, `node/internal/folders/gate_test.go`

**Interfaces:**
- Produces:
  - `var ErrBusy, ErrSlow` — fixed texts.
  - `func NewGate(slots int, timeout time.Duration) *Gate`
  - `func (g *Gate) Run(ctx context.Context, fn func()) error` — runs `fn` in its own goroutine holding one slot; `ErrBusy` at once when every slot is held; `ErrSlow` when `fn` has not returned by the deadline or `ctx` is done. The slot is released only when `fn` returns, so a hung drive holds at most `slots` goroutines and every later call is `ErrBusy` until it frees.

- [ ] **Step 1: Write the failing tests** `TestGateRuns`, `TestGateTimesOut`, `TestGateBusy` (a blocked `fn` holds the only slot), `TestGateFreesTheSlot` (after the blocked `fn` returns, `Run` succeeds again), `TestGateCancelled`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/folders/ -run Gate` — expect FAIL: `undefined: NewGate`.
- [ ] **Step 3: Implement**.
- [ ] **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** `feat(folders): bound how long and how many disk reads run`.

---

### Task 4: `GET /fs/dirs`

**Files:**
- Create: `node/internal/api/folders.go`, `node/internal/api/folders_test.go`
- Modify: `node/internal/api/handlers.go` (route, the shared `Gate` on `handlers`), `protocol/openapi.yaml`, `web/src/api/schema.d.ts`, `mobile/src/api/schema.d.ts` (generated)

**Interfaces:**
- Consumes: `folders.List/Roots/Remote/Gate` (Tasks 1–3), `projects.Clean/Key`, `Store.Projects`.
- Produces:
  - `GET /api/v1/fs/dirs` → 200 `DirsResponse` `{path: null, parent: null, entries, truncated: false}` with the roots.
  - `GET /api/v1/fs/dirs?path=<abs>` → 200 `DirsResponse` `{path, parent, entries: [{name, path, git, project_id}], truncated}`; `parent` is `null` at a volume root. `project_id` is the registered project whose key is exactly the entry's key, else `null`.
  - 400 `bad_request` "path must be an absolute folder path" for an empty, relative, UNC or device `path`, or a repeated `path` parameter; 404 `unknown_folder` "no such folder" for missing, a file, unreadable, or a network drive; 503 `folder_busy` "folder listing is busy or slow, try again" from the `Gate`. No message carries the path.
  - Schemas `DirsResponse`, `DirEntry`; `Error.code` gains `unknown_folder`, `folder_busy`.

- [ ] **Step 1: Write the failing tests** `TestDirsRoots` (no `path`: home listed, schema-valid), `TestDirsLists` (folders only, `git`, `parent`, sorted), `TestDirsProjectID` (the exact folder carries the id; its parent and its child do not), `TestDirsRejects` (relative, empty, UNC/`\\?\` on Windows, repeated param → 400; missing, a file → 404), `TestDirsRefusalEchoesNothing` (a sentinel in a refused or missing path appears in no body and no log line, including the request log), `TestDirsNeedTheToken`, `TestDirsBusyIs503` (a `Gate` with its only slot held).
- [ ] **Step 2: Run** `go test -count=1 ./internal/api/ -run Dirs` — expect FAIL: 404 `no such route`.
- [ ] **Step 3: Implement** the handler and route, then `openapi.yaml`; run `npm run gen:types` in `web/` and `mobile/`.
- [ ] **Step 4: Run** `go test -count=1 ./internal/api/` (including `TestPathsDefined`), `npm run typecheck` in `web/` and `mobile/` — expect PASS.
- [ ] **Step 5: Commit** `feat(api): browse the folders of the Node's disk`.

---

### Task 5: `GET /projects/suggestions`

**Files:**
- Modify: `node/internal/api/folders.go`, `node/internal/api/folders_test.go`, `node/internal/api/handlers.go` (route), `protocol/openapi.yaml`, generated `schema.d.ts` files

**Interfaces:**
- Consumes: `folders.GitRoot/Remote/Gate`, `projects.Clean/Key/DefaultName`, `h.listSessions`, `Store.Projects`.
- Produces:
  - `GET /api/v1/projects/suggestions` → 200 `SuggestionsResponse` `{suggestions: [{path, name, sessions: {<provider>: n}, git}]}`. Every session of an available provider whose directory passes `projects.Clean` and is not on a network drive is lifted with `GitRoot`; suggestions are grouped by `projects.Key`, counted per provider, dropped when the folder no longer exists or its key is a registered project's key; sorted by total sessions descending, then by key. A failed provider listing is 502 as on `GET /sessions`; a busy or slow `Gate` is 503 `folder_busy`.
  - Routing: `GET /projects/suggestions` is registered next to `/projects/{project_id}` with explicit `PATCH`, `DELETE` and `POST` handlers that answer 405 (`Allow: GET`), because a method-less fallback on that path would conflict with `PATCH /projects/{project_id}` in `ServeMux`.
  - Schemas `SuggestionsResponse`, `Suggestion`.

- [ ] **Step 1: Write the failing tests** `TestSuggestionsLiftToRepoRoot` (`repo\web` and `repo` → one suggestion `repo`, `git: true`, counts summed per provider, default name), `TestSuggestionsNonGitFolder` (`git: false`, the folder itself), `TestSuggestionsExcludeAdded` (an added folder, in another case on Windows, is not suggested), `TestSuggestionsSkipBadDirs` (empty, relative, missing folder, UNC on Windows → nothing), `TestSuggestionsOrder`, `TestSuggestionsProviderFailureIs502`, `TestSuggestionsRouteDoesNotCollide` (GET answers suggestions, `PATCH`/`DELETE` answer 405 and leave a project untouched, `GET /projects/{id}/sessions` still works), `TestSuggestionsNeedTheToken`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/api/ -run Suggestions` — expect FAIL.
- [ ] **Step 3: Implement**, update `openapi.yaml`, regenerate types.
- [ ] **Step 4: Run** every gate in Global Constraints plus `desktop/` (`go vet -tags stubweb ./...`, `go test -count=1 -tags stubweb ./...`), `web/` (`npm run typecheck`, `npm test`, `npm run build`), `mobile/` (`npm run typecheck`, `npm test`) and the LF check — expect PASS.
- [ ] **Step 5: Commit** `feat(api): suggest the folders agents already worked in`.

---

## Security review

The folder browser lets any paired device list folder names on the Node's disk (spec section 5). Each threat, the decision and the test that pins it:

| Threat | Decision | Pinned by |
|---|---|---|
| **Path traversal** (`..`, `.\`, mixed separators) | There is no "allowed root" to escape: browsing any local folder is the feature. The path is still run through `projects.Clean` (absolute, cleaned) so `..` cannot reach anything a cleaned absolute path could not, and a drive-relative `C:x` or a relative path is refused rather than resolved against the Node's working directory. | `TestDirsRejects` (relative, empty) |
| **Symlink / junction escape** | Links are listed by name only when their target is a folder; the `.git` test is never made through a link (`git: false`), so a link cannot make the Node probe or mark a folder it points at. Navigating into a link is ordinary browsing of a local folder. | `TestListLinkNotFollowedForGit`, `TestListJunctionNotFollowedForGit`, `TestListLinkToFileHidden` |
| **UNC and device paths** | `projects.Clean` refuses `\\host\share` and `\\?\…` on Windows, so a paired device cannot make the Node authenticate to a network share (NTLM leak) or bypass path cleaning. Mapped network drive letters are refused too (`folders.Remote`), and the top-level roots never list network drives. Suggestions skip session folders that fail the same rules. | `TestDirsRejects` (UNC), `TestRemoteLocalDrive`, `TestSuggestionsSkipBadDirs` |
| **Information disclosure** | Folders only, never file names; nothing inside an entry is read except `Lstat(.git)`. Errors are fixed text; a missing, unreadable and non-folder path are the same 404 so the answer does not tell a file from a forbidden folder. The request log carries `r.URL.Path` only (never the query), and the handlers log no path. | `TestListFoldersOnly`, `TestDirsRefusalEchoesNothing` |
| **DoS: huge folders** | Entries are read in batches and only folders are kept; the answer is cut to 500 (`truncated`). `.git` is tested only for the kept entries. | `TestListCaps` |
| **DoS: slow or hung drives** | Every listing and every suggestion pass runs through one `Gate`: 4 slots, a 5 s deadline. A hung read answers 503 and keeps its slot until the OS returns, so at most 4 goroutines can be stuck and every later request fails fast with 503 instead of piling up. Network drives are refused before any read. | `TestGateTimesOut`, `TestGateBusy`, `TestGateFreesTheSlot`, `TestDirsBusyIs503` |
| **Auth** | Both routes sit behind the existing `auth` middleware like every API route; there is no carve-out. | `TestDirsNeedTheToken`, `TestSuggestionsNeedTheToken`, `TestPathsDefined` |
| **Path in a URL query** | A folder path is not a credential, so the `AGENTS.md` rule on URLs does not apply, but it is still treated as private: `logReq` logs only the path component, no handler logs it, and no error echoes it. | `TestDirsRefusalEchoesNothing` (reads the request log) |

## Deviations

- **Refused path is 400, not 404**: the spec names 404 for a missing or non-folder path. A path that is not an absolute drive-letter path at all (relative, empty, UNC, device, or a repeated `path` parameter) is a malformed request and answers 400 `bad_request`; missing, a file, unreadable and network-drive paths are 404 `unknown_folder`.
- **New error codes**: `unknown_folder` (404) and `folder_busy` (503, from the `Gate`).
- **`parent` field**: `DirsResponse` carries `parent` (the folder above, `null` at a volume root and in the roots listing) so the UI can go up without parsing paths on the client.
- **Network drives**: mapped network drives are refused by the browser and skipped by suggestions; the spec only refused UNC paths. `POST /projects` still accepts a mapped drive letter (unchanged in this slice).
- **Suggestions drop missing folders**: a lifted folder that no longer exists is not suggested, since adding it would be a 400.
- **Suggestion order**: total sessions descending, then path key (the spec names no order).
- **Root names**: the home entry is named after its folder; a drive root is named `C:\` (its path).
- **First failing runs**: Tasks 4 and 5 first failed to compile (`h.fsg undefined`, `h.suggestions undefined`) because their busy tests call the handler directly, not with the 404 the plan expected; after the handler, they failed on the missing `DirsResponse` schema and the unknown error codes.
- **Symlink tests on Windows**: `TestListLinkNotFollowedForGit` and `TestListLinkToFileHidden` skip where creating a symlink needs a privilege the account lacks; they run on Linux CI. The junction test runs on Windows without a privilege.
- **Busy suggestions**: `TestDirsBusyIs503` also pins the 503 of `GET /projects/suggestions`.

## Out of this slice

`CreateSession` (slice 4), the repository summary (slice 5), the Welcome / Add project UI (slice 6) and the mobile screens (slice 7). The web and mobile clients change only by regenerating `schema.d.ts`.
