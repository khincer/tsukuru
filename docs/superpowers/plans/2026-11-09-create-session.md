# Create Session (slice 4) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A paired device can start a new agent session in a registered project, with a first prompt, on the provider it names, and nowhere else.

**Architecture:** `Provider` gains `CreateSession(ctx, dir, prompt) (sessionID, error)`; the existing `start_session` capability says a member implements it. The `Router` adds `CreateSessionOn(ctx, name, dir, prompt)`, which calls the named member only when it is available and has the capability, and claims the new id for it. The `commands.Service` adds `CreateSessionKeyed`, which replays an `Idempotency-Key` like `PromptKeyed`, calls the Router under `mu` and records the first prompt as a `node.prompt` row of the new session (marked with the Tsukuru project it was created in). The API adds `POST /projects/{id}/sessions`; the folder is always the registered project's path, so no request can name a folder. Each adapter implements creation: the fake adds a session; Claude spawns `claude` without `--resume` in the folder, writes the prompt and takes the id from the first `system`/`init`; OpenCode 2.x creates with `location.directory` and sends the prompt with the existing route; OpenCode 1.x uses `POST /session?directory=` and `prompt_async` (unverified).

**Tech Stack:** Go 1.27 (`node/`, module `tsukuru/node`), the `ccstub` and `ocstub` test servers, OpenAPI in `protocol/openapi.yaml` with generated types in `web/` and `mobile/`.

**Spec:** `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`, section 3 ("Starting a session") and delivery slice 4. OpenCode 2.x shapes: the read-only live check of 2026-11-09 against opencode v2.0.29 (`POST /api/session` takes `location: {directory}`; there are no query parameters).

## Global Constraints

- Strict TDD: a failing test first, keep its real failing output, then code. Never leave the tree red; commit per task.
- Workdir `node`: `go build ./...`, `go test -count=1 ./...`, `go vet ./...`, `gofmt -l .` prints nothing, `GOOS=linux go vet ./...` passes.
- After each API change: `npm run gen:types` in `web/` and `mobile/`, committed with the change; `npm run typecheck` and `npm test` stay green in both.
- All files LF. Conventional commits, no AI attribution. Never push.
- Never run the real `claude` CLI or a real OpenCode server: `ccstub` and `ocstub` only.
- No prompt text, path or provider body in an error message or a log line: every creation error is fixed text. The OpenCode 1.x directory travels in a query string, so the 1.x error never carries the request path.
- Security invariants in `AGENTS.md` are unchanged.

## Review Focus

1. **Only registered folders**: the request carries a project id, never a folder; an unknown id is 404 and the provider is never called. Pinned in Task 5 (`TestCreateSessionUnknownProject`, `TestCreateSessionUsesProjectPath`).
2. **Idempotency**: a repeated key with the same project, provider and prompt answers the first id without a second creation; another body is 422; a failure before any id exists consumes no key. Pinned in Task 2 (`TestCreateSessionKeyedReplay`, `TestCreateSessionKeyedConflict`, `TestCreateSessionFailureConsumesNoKey`) and Task 5 (`TestCreateSessionIdempotent`).
3. **Claude init wait**: bounded, and a permission request that arrives before `init` is kept and delivered once the id is known; one with no `init` after it fails cleanly (child killed, fixed error, no event). Pinned in Task 3 (`TestCreateSessionAskBeforeInit`, `TestCreateSessionInitTimeout`, `TestStubCreateSessionAskBeforeInit`, `TestStubCreateSessionAskWithoutInit`).
4. **No echo**: errors and logs carry no prompt, folder or provider body. Pinned in Task 3 (`TestCreateSessionErrorsAreFixed`), Task 4 (`TestCreateSessionV1ErrorHidesDirectory`) and Task 5 (`TestCreateSessionEchoesNothing`).
5. **Ownership**: the Router claims the new id for the member that created it, so the next prompt routes there before any listing. Pinned in Task 1 (`TestRouterCreateSessionOnClaims`).

---

### Task 1: The contract, the Router and the fake

**Files:**
- Modify: `node/internal/provider/provider.go`, `node/internal/provider/router.go`, `node/internal/provider/router_test.go`, `node/internal/provider/fake/fake.go`, `node/internal/provider/fake/fake_test.go`, `node/internal/provider/claude/adapter.go`, `node/internal/provider/opencode/adapter.go` (placeholders), tests that pin the fake's capabilities

**Interfaces:**
- Produces:
  - `Provider.CreateSession(ctx, dir, prompt string) (sessionID string, err error)` — creates a session working in `dir` and sends `prompt` as its first message. A non-empty id with an error means the session exists but the prompt failed. Errors are fixed text.
  - `Capabilities.StartSession` (`start_session`) now means "implements CreateSession".
  - `func (r *Router) CreateSessionOn(ctx, name, dir, prompt string) (string, error)` — `ErrUnavailable` (wrapped, the name not in the text) when `name` is not a configured member, is down or lacks `StartSession`; otherwise the member's answer, with any returned id claimed for `name`.
  - `func (r *Router) CreateSession(ctx, dir, prompt)` — the sole configured member, else `ErrUnavailable`.
  - Fake: `StartSession: true`; `CreateSession` records `Call{Method: "CreateSession", Dir, Text}`, lists a new session `fake-ses-N` with `Directory: dir`, then runs `OnPrompt` like `SendPrompt`; `CreateSessionErr` fails it before anything is added.
  - Claude and OpenCode: `CreateSession` answers `errors.ErrUnsupported` until Tasks 3 and 4; their capability stays false.

- [x] **Step 1: Write the failing tests** `TestRouterCreateSessionOnClaims` (the id routes a later `SendPrompt` to the creator), `TestRouterCreateSessionOnRefuses` (unknown, down, no capability → `ErrUnavailable`, member not called), `TestRouterCreateSessionPartialClaims` (id + error still claimed), `TestFakeCreateSession`, `TestFakeCreateSessionErr`.
- [x] **Step 2: Run** `go test -count=1 ./internal/provider/...` — expect FAIL: `CreateSessionOn undefined`.
- [x] **Step 3: Implement**; update the capability expectations (`node_test.go`, `capabilities` tests).
- [x] **Step 4: Run** `go build ./... && go test -count=1 ./...` — expect PASS.
- [x] **Step 5: Commit** `feat(provider): add session creation to the provider contract`.

---

### Task 2: Record a created session's first prompt

**Files:**
- Modify: `node/internal/commands/service.go`, `node/internal/commands/service_test.go`, `protocol/openapi.yaml` (`NodePromptPayload.project`), generated `schema.d.ts`

**Interfaces:**
- Consumes: `Router.CreateSessionOn` (Task 1).
- Produces:
  - `var ErrNoProvider` — the named provider cannot start a session now (fixed text).
  - `func (s *Service) CreateSessionKeyed(ctx, key, providerName, projectID, dir, prompt string) (sessionID string, replayed bool, err error)` under `mu`:
    1. A stored key is replayed when its row is a `node.prompt` with that provider, a payload `project` equal to `projectID` and the same text: the stored session id comes back with `replayed`, and a recorded failure is `ErrProvider` again. Any other row is `ErrIdempotencyConflict`.
    2. A provider that is not a `CreateSessionOn` (not a Router) or a Router refusal (`ErrUnavailable`) is `ErrNoProvider`; nothing is written.
    3. No id: `ErrProvider`, nothing is written, the key stays free.
    4. An id: `node.prompt` `{session_id, text, project, idempotency_key}` under a new `op-` id, the row's provider the owner; an error with the id adds `node.error` (`op: prompt`) citing it and returns `ErrProvider` with the id.
  - `PromptKeyed` no longer replays a key stored by a creation (a row with `project`): it is `ErrIdempotencyConflict`.

- [x] **Step 1: Write the failing tests** `TestCreateSessionKeyedRecordsPrompt`, `TestCreateSessionKeyedReplay`, `TestCreateSessionKeyedConflict` (other prompt, other project, other provider, a prompt key, a create key reused on `/prompt`), `TestCreateSessionFailureConsumesNoKey`, `TestCreateSessionPartialFailure`, `TestCreateSessionNoProvider`, plus the payload schema check.
- [x] **Step 2: Run** `go test -count=1 ./internal/commands/ -run CreateSession` — expect FAIL: `CreateSessionKeyed undefined`.
- [x] **Step 3: Implement**, update `NodePromptPayload`, regenerate types.
- [x] **Step 4: Run** `go test -count=1 ./...` — expect PASS.
- [x] **Step 5: Commit** `feat(commands): record the first prompt of a created session`.

---

### Task 3: Claude creates a session

**Files:**
- Create: `node/internal/provider/claude/create.go`, `node/internal/provider/claude/create_test.go`, `node/internal/provider/claude/create_stub_test.go`
- Modify: `node/internal/provider/claude/spawn.go` (`New` argv), `node/internal/provider/claude/session.go` (`spawnConfig.New`), `node/internal/provider/claude/adapter.go`, `node/internal/provider/claude/ccstub/ccstub.go` (log the working directory), `node/internal/provider/claude/ccstub/ccstub_test.go`, `node/internal/provider/claude/spawn_test.go`

**Interfaces:**
- Produces:
  - `buildArgv` for a new session: the resume argv without `--resume <id>`; `spawnConfig.New` selects it and an empty `SessionID` is refused otherwise.
  - `func (a *Adapter) CreateSession(ctx, dir, prompt string) (string, error)`: spawns in `dir` (inside the Job Object, like every child), writes the prompt, then reads the child's messages until `system`/`init` with a UUID session id, bounded by `initWait` (20 s, below the Service's 30 s budget) and `ctx`. Messages read before `init` (a permission request, a result) are kept, at most 256, and delivered first once the child is registered under the new id with one turn counted (busy). A child that ends, sends a bad id, overflows or times out is killed and waited for; the error is fixed text and no event is emitted. Shutdown during the wait kills the child.
  - `Capabilities.StartSession: true`.
  - `ccstub.Log.Dir`: the working directory the stub ran in.

- [x] **Step 1: Write the failing tests** (fake children) `TestCreateSessionSpawnsNewInDir`, `TestCreateSessionAskBeforeInit`, `TestCreateSessionInitTimeout`, `TestCreateSessionChildEndsBeforeInit`, `TestCreateSessionBadInitID`, `TestCreateSessionErrorsAreFixed`, `TestCreateSessionWhileClosing`, `TestArgvNewSession`; (ccstub, Windows) `TestStubCreateSession` (argv without `--resume`, cwd is the folder, busy then idle), `TestStubCreateSessionAskBeforeInit`, `TestStubCreateSessionAskWithoutInit`; `TestLogRecordsDir` in `ccstub`.
- [x] **Step 2: Run** `go test -count=1 ./internal/provider/claude/...` — expect FAIL.
- [x] **Step 3: Implement**.
- [x] **Step 4: Run** — expect PASS.
- [x] **Step 5: Commit** `feat(claude): start a new session in a folder`.

---

### Task 4: OpenCode creates a session

**Files:**
- Modify: `node/internal/provider/opencode/backend.go`, `v1.go`, `v2.go`, `client.go`, `adapter.go`, their tests, `ocstub/ocstub.go`, `ocstub/v2.go`, `ocstub/v2_test.go`

**Interfaces:**
- Produces:
  - `backend.createSession(ctx, dir string, rules []Rule) (string, error)`; `dir == ""` keeps the old body. v2: `POST /api/session` `{"location":{"directory":dir},"permissions":[...]}`. v1 (unverified): `POST /session?directory=<dir>` `{"permission":[...]}`.
  - The exported rules helper is renamed `CreateSessionWithRules` (tests and the live check only).
  - `func (a *Adapter) CreateSession(ctx, dir, prompt)`: create with no rules (the empty list the adapter already sends), then the backend's prompt route; errors are fixed text (`opencode: creating the session failed`, `opencode: the first prompt failed`), the second with the id.
  - `Capabilities.StartSession: true`.
  - ocstub v2 serves `location.directory` of a created session; ocstub v1 lists the `directory` query value of a created session.

- [x] **Step 1: Write the failing tests** `TestV2CreateSessionInDir` (body validates against the 2.0.29 subset, listed directory), `TestCreateSessionV2SendsPrompt`, `TestCreateSessionV2PromptFails` (id + fixed error), `TestCreateSessionV1`, `TestCreateSessionV1ErrorHidesDirectory`, capability test update.
- [x] **Step 2: Run** `go test -count=1 ./internal/provider/opencode/...` — expect FAIL.
- [x] **Step 3: Implement**.
- [x] **Step 4: Run** — expect PASS.
- [x] **Step 5: Commit** `feat(opencode): start a new session in a folder`.

---

### Task 5: `POST /projects/{id}/sessions`

**Files:**
- Modify: `node/internal/api/projects.go`, `node/internal/api/handlers.go` (route), `node/internal/api/projects_test.go` or a new `create_session_test.go`, `protocol/openapi.yaml`, generated `schema.d.ts`

**Interfaces:**
- Consumes: `Service.CreateSessionKeyed` (Task 2), `Store.Project`.
- Produces:
  - `POST /api/v1/projects/{project_id}/sessions` `CreateSessionRequest {provider, prompt}` → 202 `CreateSessionResponse {session_id}`, `Idempotency-Replayed: true` on a replay.
  - 400 `bad_request`: no provider ("provider must be named"), a prompt empty after trimming ("prompt must not be empty"), a bad body or key; 404 `unknown_project`; 409 `provider_unavailable` "provider cannot start a session now"; 422 `idempotency_key_reused`; 502 `provider_error`.
  - `GET` and `POST` share the path (`routes`).

- [x] **Step 1: Write the failing tests** `TestCreateSession` (202, schema-valid, the session listed under the project), `TestCreateSessionUsesProjectPath`, `TestCreateSessionUnknownProject`, `TestCreateSessionRejects`, `TestCreateSessionProviderUnavailable` (unknown name, down member, no capability), `TestCreateSessionIdempotent`, `TestCreateSessionEchoesNothing`, `TestCreateSessionNeedsTheToken`.
- [x] **Step 2: Run** `go test -count=1 ./internal/api/ -run CreateSession` — expect FAIL: 405.
- [x] **Step 3: Implement**, update `openapi.yaml`, regenerate types.
- [x] **Step 4: Run** every gate in Global Constraints plus `desktop/` (`go vet -tags stubweb ./...`, `go test -count=1 -tags stubweb ./...`), `web/` (`npm run typecheck`, `npm test`, `npm run build`), `mobile/` (`npm run typecheck`, `npm test`) and the LF check — expect PASS.
- [x] **Step 5: Commit** `feat(api): start a session in a project`.

---

## Deviations

- **Capability name**: the spec names a `CreateSession` capability. The existing `start_session` flag ("can create a new session") already meant this and was false everywhere, so it is reused instead of adding a second flag: it is now true for the fake, Claude and OpenCode (1.x and 2.x). `GET /node` reports the Router's OR, so a client checks `start_session` there; whether one named provider can start sessions is answered by the 409 of the create route.
- **Router method**: `Provider.CreateSession` takes no provider name, so the Router adds `CreateSessionOn(ctx, name, dir, prompt)`; its own `CreateSession` works only with one configured member. The Service requires a Router to create (a bare provider is `ErrNoProvider`), which production always uses.
- **Event log**: no new event type. The first prompt is a `node.prompt` row of the new session, written after the provider call (the id does not exist before it), with an optional payload field `project` (the Tsukuru project id) marking it as a creation. While the row is written the Service still holds `mu`, so the new session's provider events are ingested after it, as for any prompt. A `node.prompt` replay on `/prompt` refuses a key stored by a creation (422), and a creation refuses a prompt's key.
- **Keys of failed creations**: a creation that yields no session writes nothing and does not consume its `Idempotency-Key` (a retry creates); `/prompt` and `/abort` consume a key even when they fail. A session that exists although its prompt failed (OpenCode) is recorded with a `node.error` and its key is consumed: its replay answers 502 again.
- **Error codes**: the 409 is `provider_unavailable` ("provider cannot start a session now") for an unknown, unavailable or incapable provider alike; a missing provider name is 400 `bad_request` ("provider must be named"). A 502 is `provider_error` as on `/prompt`.
- **Claude, permission before `init`** (unverified live): whether a fresh session's CLI can send a permission request before `system`/`init` was not checked against the real CLI. The adapter keeps up to 256 lifecycle messages read before `init` and delivers them under the new id once `init` arrives (`TestStubCreateSessionAskBeforeInit`); a CLI that asks and then waits for the answer without ever sending `init` is killed when the 20 s wait ends, with a fixed error and no event (`TestStubCreateSessionAskWithoutInit`). Such an ask cannot be answered before the id is known, so if the real CLI does this, creating a session whose first action needs approval would always fail: check it live.
- **Claude, first user frame** (unverified live): the frame of a new session carries `"session_id":""`, as the resume frame carries the resumed id.
- **OpenCode 2.x permissions**: the create body carries `"permissions":[]`, the empty list the adapter already sends for no rules, so the server's own permission config applies.
- **OpenCode 1.x** (unverified live, no 1.x install): `POST /session?directory=<dir>` with `{"permission":[]}`, then `prompt_async`. The query string would appear in the client's error text, so every creation error is fixed text.
- **Renamed helper**: the OpenCode adapter's existing `CreateSession(ctx, rules)` (tests and the live check only) is `CreateSessionWithRules`, since `CreateSession` is now the `Provider` method.
- **ccstub**: logs the working directory (`Log.Dir`); its `Init` line is already emitted after the first user frame, which is what the adapter relies on.
- **First failing runs**: every task first failed to compile (`CreateSessionOn undefined`, `CreateSessionKeyed undefined`, `a.initWait undefined`, `stub.FailCreate undefined`) rather than on an assertion; Task 5 failed on 405 (no route). Task 3's `TestCreateSessionWhileClosing` then failed once for a test bug (the create call shared the adapter's lifetime context); the rig now passes a separate context, as the Service does.
- **Web flake**: one run of `npm test` in `web/` failed `AddPhone.test.tsx` (a countdown test) while the mobile and desktop suites ran in parallel; it passed alone and in a full rerun. Only `schema.d.ts` changed in `web/`.

## Out of this slice

The repository summary (slice 5), the Welcome / Add project / new-session UI (slice 6) and the mobile screens (slice 7). The web and mobile clients change only by regenerating `schema.d.ts`.
