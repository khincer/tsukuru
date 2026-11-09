# Repository Summary (slice 5) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A paired device can read a registered project's repository summary (origin, branch, base, ahead/behind, identity, GitHub user, stashes, newest tag, last commit) without the Node ever writing to the repository, fetching, or letting a credential out.

**Architecture:** `GET /api/v1/projects/{project_id}/repo` looks the project up in the store (404 `unknown_project`), then runs one bounded, read-only `git` call per field in the project's path, reusing `gitCmd` (pager off, global and system config blanked, no terminal prompt, stderr discarded) with a per-call timeout, a `WaitDelay` and a stdout cap. Each field is filled only when its own call succeeds: **a failing sub-call leaves its field absent and never fails the response**. The `origin` URL passes through `cleanOrigin`, which keeps only scheme, host, port and path (scp-style becomes `host/path`) and answers nothing when it cannot parse the value. `github_user` comes from `gh api user --jq .login`, run only when `gh` resolves on `PATH`, under its own timeout, and kept only when the output is a valid GitHub login. A folder that is not a work tree is `{"git": false}`.

**Tech Stack:** Go 1.27 (`node/`, module `tsukuru/node`), real `git` in temp repositories, a fake `gh` script, OpenAPI in `protocol/openapi.yaml` with generated types in `web/` and `mobile/`.

**Spec:** `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`, section 4 "Repository summary (`GET /projects/{id}/repo`)", section 5 and delivery slice 5.

## Global Constraints

- Strict TDD: a failing test first, keep its real failing output, then code. Never leave the tree red; commit per task.
- Workdir `node`: `go build ./...`, `go test -count=1 ./...`, `go vet ./...`, `gofmt -l .` prints nothing, `GOOS=linux go vet ./...` passes.
- After the API change: `npm run gen:types` in `web/` and `mobile/`, committed with the change; `npm run typecheck` and `npm test` stay green in both.
- All files LF. Conventional commits, no AI attribution. Never push.
- Tests use temp git repositories and a fake `gh`; never the real `gh`, never the network. A test-only `init` points `ghProgram` at a name that does not exist, so no test can reach a real `gh` by accident.
- Read-only: no `fetch`, no write, no config change. No value from git or `gh` in a log line or an error message.
- Security invariants in `AGENTS.md` are unchanged.

## Review Focus

1. **No credential leaves the Node**: `origin` drops userinfo, query and fragment; scp-style `user@host:path` drops the user; anything unparsable is absent, never the raw value. Pinned in Task 1 (`TestCleanOrigin`, `TestCleanOriginSentinel`) and Task 2 (`TestRepoSummaryOriginSentinel`: neither the body nor the log carries the sentinel).
2. **Fields fail independently**: no upstream, no commit, no tag, no identity, a detached HEAD each drop only their fields. Pinned in Task 2 (`TestRepoSummaryEmptyRepo`, `TestRepoSummaryDetachedHead`, `TestRepoSummaryNoUpstream`).
3. **`gh` is optional and bounded**: absent, signed out, hanging or printing something that is not a login all leave `github_user` absent with a 200. Pinned in Task 3.
4. **Read-only and bounded**: every call has a timeout and an output cap; nothing fetches. Pinned by `TestRepoSummaryAheadBehind` (counts from the last fetch) and `TestGhHangIsBounded`.

---

### Task 1: Strip credentials from a remote URL

**Files:**
- Create: `node/internal/api/repo.go`, `node/internal/api/repo_test.go`

**Interfaces:**
- Produces: `func cleanOrigin(raw string) (string, bool)`.
  - `scheme://[userinfo@]host[:port]/path[?q][#f]` → `scheme://host[:port]/path`.
  - scp-style `[user[:pw]@]host:path` → `host/path`.
  - A local path (`/srv/x.git`, `C:\x`, `C:/x`, `./x`, `../x`) is kept as is.
  - Empty, unparsable, no host, or a control character → `"", false`.

- [x] **Step 1: Write the failing tests** `TestCleanOrigin` (table), `TestCleanOriginSentinel` (every credential shape with a sentinel; the sentinel never survives).
- [x] **Step 2: Run** `go test -count=1 ./internal/api/ -run CleanOrigin` — expect FAIL: `undefined: cleanOrigin`.
- [x] **Step 3: Implement**.
- [x] **Step 4: Run** — expect PASS.
- [x] **Step 5: Commit** `feat(api): strip credentials from a remote url`.

---

### Task 2: `GET /projects/{id}/repo` (git fields)

**Files:**
- Modify: `node/internal/api/repo.go`, `node/internal/api/repo_test.go`, `node/internal/api/handlers.go` (route), `protocol/openapi.yaml`, generated `web/src/api/schema.d.ts`, `mobile/src/api/schema.d.ts`

**Interfaces:**
- Consumes: `Store.Project`, `gitCmd`, `cleanOrigin` (Task 1).
- Produces: `GET /api/v1/projects/{project_id}/repo` → 200 `RepoSummary`:
  - `git` (required): false when `git rev-parse --git-dir` fails; nothing else is then present.
  - `origin`: `git remote get-url origin` through `cleanOrigin`.
  - `branch`: `git symbolic-ref --quiet --short HEAD` (also names an unborn branch; absent on a detached HEAD).
  - `base`: the upstream (`git rev-parse --abbrev-ref --symbolic-full-name @{u}`), else `git config --get init.defaultBranch`.
  - `ahead`, `behind`: `git rev-list --left-right --count @{u}...HEAD`; absent without an upstream. No fetch.
  - `identity` `{name?, email?}`: `git config --get user.name` / `user.email`; absent when both are.
  - `stashes`: `git rev-list --walk-reflogs --count refs/stash`; 0 when `git reflog exists refs/stash` says there is none.
  - `tags`: `git describe --tags --abbrev=0` (the newest tag reachable from HEAD).
  - `last_commit` `{hash, subject, author, time}`: `git log -1 --format=%h%x00%s%x00%an%x00%aI`, `time` RFC 3339 UTC.
  - Text fields pass through `h.label` (scrubbed of the Node's secrets, at most 256 bytes).
  - 404 `unknown_project`; 503 `git_unavailable` when `git` is not on PATH (as `/git/status`).
  - `git config` reads (identity, `init.defaultBranch`) see the user's global and system config; every other call blanks them like `gitCmd`.
- `github_user` is in the schema from this task (optional) and filled in Task 3.

- [x] **Step 1: Write the failing tests** `TestRepoSummary` (upstream, ahead 1 / behind 1, identity, stash, tag, last commit, schema-valid), `TestRepoSummaryNoUpstream` (base from `init.defaultBranch`, no ahead/behind), `TestRepoSummaryEmptyRepo`, `TestRepoSummaryDetachedHead`, `TestRepoSummaryNotARepo`, `TestRepoSummaryUnknownProject`, `TestRepoSummaryWithoutGitIs503`, `TestRepoSummaryOriginSentinel`, `TestRepoSummaryNeedsTheToken`.
- [x] **Step 2: Run** `go test -count=1 ./internal/api/ -run RepoSummary` — expect FAIL: 404/405 (no route).
- [x] **Step 3: Implement**, update `openapi.yaml`, regenerate types.
- [x] **Step 4: Run** `go test -count=1 ./...` — expect PASS.
- [x] **Step 5: Commit** `feat(api): summarize a project's repository`.

---

### Task 3: `github_user` from `gh`

**Files:**
- Modify: `node/internal/api/repo.go`, `node/internal/api/repo_test.go`

**Interfaces:**
- Produces:
  - `var ghProgram = "gh"`, `var ghTimeout = 5 * time.Second` (tests replace them).
  - `github_user` = the output of `gh api user --jq .login` in the project folder, only when `exec.LookPath(ghProgram)` succeeds, the exit status is 0 and the trimmed output is a GitHub login (`[A-Za-z0-9-]{1,39}`). Runs concurrently with the git calls, with `GH_PROMPT_DISABLED=1`, `GH_NO_UPDATE_NOTIFIER=1`, `NO_COLOR=1` added; no token is passed, stderr is discarded.

- [x] **Step 1: Write the failing tests** `TestGhUser` (fake prints a login; args are exactly `api user --jq .login`), `TestGhAbsent`, `TestGhSignedOut` (exit 1), `TestGhNotALogin` (prints a sentinel token: absent, not in body or log), `TestGhHangIsBounded`.
- [x] **Step 2: Run** `go test -count=1 ./internal/api/ -run Gh` — expect FAIL.
- [x] **Step 3: Implement**.
- [x] **Step 4: Run** every gate in Global Constraints plus `desktop/` (`go vet -tags stubweb ./...`, `go test -count=1 -tags stubweb ./...`), `web/` (`npm run typecheck`, `npm test`, `npm run build`), `mobile/` (`npm run typecheck`, `npm test`) and the LF check — expect PASS.
- [x] **Step 5: Commit** `feat(api): report the signed-in GitHub user`.

---

## Deviations

- **Process limits**: `/git/status` has no per-call timeout or output cap of its own (only the request context and the diff cap). The summary reuses `gitCmd` (the same env hardening and discarded stderr) and adds, per call, a 5 s timeout, a 1 s `WaitDelay` and a 16 KiB stdout cap (`bounded`); an over-long output drops its field. `gh` gets its own 5 s timeout under the same `bounded`.
- **Global config for `git config` reads**: `gitCmd` blanks the global and system config, which would hide the user's identity and `init.defaultBranch`. Only the three `git config --get` reads keep them (a file read: no helper, pager or hook runs); every other call is blanked as before.
- **`branch`**: `git symbolic-ref --quiet --short HEAD` instead of `git rev-parse --abbrev-ref HEAD`. Same answer on a branch, but it also names an unborn branch (empty repository) and fails on a detached HEAD, where `branch` is then absent instead of the literal `HEAD`.
- **`base`**: the upstream's short name as git prints it (`origin/main`); without an upstream, `init.defaultBranch` (also when it equals `branch`).
- **`stashes`**: counted with `git rev-list --walk-reflogs --count refs/stash` (0 when `git reflog exists refs/stash` exits 1) rather than by listing `git stash list`, so the output stays one number whatever the stash size.
- **`tags`**: a single string, the nearest tag from `git describe --tags --abbrev=0`, keeping the spec's field name.
- **`last_commit.time`**: the author time converted to RFC 3339 UTC, as every other time the API serves.
- **Text fields** (`origin`, `branch`, `base`, identity, `tags`, commit hash, subject, author) pass through `h.label`: scrubbed of the Node's own secrets and cut at 256 bytes.
- **`origin` local paths**: a path on disk (`/srv/x.git`, `C:\x`, `../x`) is shown as is; `file://` URLs keep their path. Anything unparsable is absent, never raw.
- **git absent**: 503 `git_unavailable`, as on `/git/status`, rather than `{"git": false}`.
- **`gh`**: run only when `exec.LookPath` resolves it, in the project folder, with `GH_PROMPT_DISABLED`, `GH_NO_UPDATE_NOTIFIER` and `NO_COLOR` added; the output is kept only when it is a valid login (`[A-Za-z0-9][A-Za-z0-9-]{0,38}`), so a token or an error can never come through. It runs concurrently with the git calls.
- **Fake `gh`**: the first plan was a batch/shell script; a hanging batch left its `ping` grandchild alive and holding the temp folder on Windows. The package's new `TestMain` lets the test binary itself act as `gh` (a copy named `gh`, mode from `TSUKURU_FAKE_GH`), so the hanging fake is the direct child the timeout kills. `TestMain` also points `ghProgram` at a name that does not exist, so no test can reach a real `gh`.
- **First failing runs**: Task 1 failed to compile (`undefined: cleanOrigin`); Task 2 failed on 404 `no such route`; Task 3 first failed to compile (`undefined: ghProgram`), then, with the variables added, on `github_user <nil>, want octocat`.

## Out of this slice

The Repository cell of the project screen (slice 6) and the mobile screens (slice 7). The web and mobile clients change only by regenerating `schema.d.ts`.
