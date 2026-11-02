# Provider Router (slice 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One Node runs every available provider at once behind a `provider.Router`, and starts and serves even when no provider is available.

**Architecture:** `provider.Router` implements the existing `provider.Provider`, so `commands.Service`, the API and idempotency keep one provider value. It merges member event streams (tagging each event with its provider), routes session calls to the owning member, unions listings, and retries members that are not available. Recovery and approval reconciliation run per member, because members differ in `PermissionsDurable` and one being down must not touch another's commands. The log records each row's provider (migration 008) so ownership survives a restart.

**Tech Stack:** Go 1.27 (`node/`, module `tsukuru/node`), SQLite via the existing `events.Store`, OpenAPI in `protocol/openapi.yaml` with generated types in `web/` and `mobile/`.

**Spec:** `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`, section 1 and delivery slice 1.

## Global Constraints

- Strict TDD: a failing test first, keep its real failing output, then code. Never leave the tree red; commit per task.
- Workdir `node`: `go test -count=1 ./...`, `go vet ./...`, `gofmt -l .` prints nothing.
- After the API change: `npm run gen:types` in `web/` and `mobile/`, then `git diff --exit-code -- src/api/schema.d.ts` is clean after committing.
- All files LF. Conventional commits, no AI attribution, no "claude" in branch names.
- Provider names are exactly `"claude"`, `"opencode"`, `"fake"`.
- `TSUKURU_PROVIDER` unset means all of `claude`, `opencode` (never `fake`); set means only that one; any other value still exits 2 naming the allowed values.
- An unavailable provider's reason is fixed text; it never carries an error body, header, password, path or URL userinfo.
- Retry interval for unavailable providers: 30 s.
- Session ids are never rewritten or prefixed.
- Security invariants in `AGENTS.md` are unchanged.

## Review Focus

1. **A provider that is down at startup and comes up later** must get its stranded commands recovered and its approvals reconciled once it connects, not only at the next Node start. Pinned in Task 6 (`TestLateMemberIsRecovered`).
2. **Approvals of a down provider must not be expired** by reconciliation (today `ReconcileApprovals` expires every card the provider no longer reports). Pinned in Task 5 (`TestReconcileSkipsUnavailableMember`).
3. **Two providers reporting the same session id**: neither may receive the other's calls. Pinned in Task 3 (`TestCollidingSessionIsRefused`).
4. **A session the Router has never listed** after a restart (owner only in the log) must still route its reply. Pinned in Task 3 (`TestSeededOwnerRoutes`) and wired in Task 6.
5. **The desktop app started with no agent** must open its window instead of the provider dialog. Pinned in Task 6 (`TestRunStartsWithNoProvider`).

---

### Task 1: Provider selection from the environment

**Files:**
- Modify: `node/internal/config/config.go:36-52`
- Test: `node/internal/config/config_test.go`

**Interfaces:**
- Produces: `func Providers() ([]string, error)` — unset or empty → `[]string{"claude", "opencode"}`; a valid value → `[]string{value}`; anything else → the existing error text (`TSUKURU_PROVIDER %q is not supported; use one of: opencode, fake, claude`). `Provider()` and `CheckProvider()` are removed once Task 6 stops using them.

- [ ] **Step 1: Write the failing tests** `TestProvidersUnsetMeansAll` (unset → `["claude","opencode"]`, no `fake`), `TestProvidersSetMeansOnly` (for each of the three names → that single name), `TestProvidersRejectsUnknown` (`"Claude"`, `"codex"` → error containing `TSUKURU_PROVIDER` and all three names).
- [ ] **Step 2: Run** `go test -count=1 ./internal/config/ -run TestProviders` — expect FAIL: `undefined: Providers`.
- [ ] **Step 3: Implement `Providers()`** next to `CheckProvider` (reuse its validation).
- [ ] **Step 4: Run** the same command — expect PASS.
- [ ] **Step 5: Commit** `feat(config): select every provider when TSUKURU_PROVIDER is unset`.

---

### Task 2: The log records each row's provider

**Files:**
- Create: `node/internal/events/migrations/008_event_provider.sql`
- Modify: `node/internal/events/store.go` (`Event` struct :32, `Append` :145, `cols` :256, `scan`/`scanRows`)
- Test: `node/internal/events/store_test.go`

**Interfaces:**
- Produces: `events.Event.Provider string` (JSON `provider,omitempty`; `""` stores NULL); `func (s *Store) SessionProviders(ctx context.Context) (map[string]string, error)` — for every session, the provider of its newest row that has one; sessions with none are absent.

Migration body:

```sql
ALTER TABLE events ADD COLUMN provider TEXT;
```

- [ ] **Step 1: Write the failing tests** `TestAppendStoresProvider` (append with `Provider:"claude"`, read back → `"claude"`; append with `""` → reads back `""` and the column is NULL via a raw `SELECT provider IS NULL`), `TestSessionProvidersNewestWins` (session `s1`: rows opencode then claude → `claude`; session `s2`: only NULL rows → absent), `TestMigration008OnExistingLog` (open a DB migrated to 007 with rows, reopen → old rows read `Provider == ""`).
- [ ] **Step 2: Run** `go test -count=1 ./internal/events/ -run 'Provider|Migration008'` — expect FAIL: `unknown field Provider`.
- [ ] **Step 3: Implement** the migration, the field, `Append` writing `NULLIF(?, '')`, `cols` reading `COALESCE(provider,'')`, and `SessionProviders`.
- [ ] **Step 4: Run** `go test -count=1 ./internal/events/` — expect PASS (including the existing schema tests; update any test that pins the migration count).
- [ ] **Step 5: Commit** `feat(events): record the provider of each log row`.

---

### Task 3: Router routing (ownership, calls, listings)

**Files:**
- Create: `node/internal/provider/router.go`, `node/internal/provider/router_test.go`
- Modify: `node/internal/provider/provider.go` (`Event` :28, `Session` :79)

**Interfaces:**
- Consumes: `provider.Provider` (unchanged methods).
- Produces:
  - `Event.Provider string` and `Session.Provider string` (`json:"provider"`), set by the Router, never by adapters.
  - `type Member struct { Name string; P Provider }`
  - `type Status struct { Name, State, Reason, Version string }` with `State` `"available"` or `"unavailable"` (JSON `name,status,reason,omitempty,version,omitempty`).
  - `func NewRouter(members []Member, opts RouterOptions) *Router`; `RouterOptions{ Retry time.Duration; After func(time.Duration, func()) Stopper; Log *slog.Logger; OnAvailable func(name string) }` (zero `Retry` = 30 s, nil `After` = `time.AfterFunc`).
  - `func (r *Router) Seed(owners map[string]string)` — fills ownership for sessions not yet claimed by a listing or event.
  - `func (r *Router) Owner(sessionID string) (string, bool)`
  - `func (r *Router) Member(name string) (Provider, bool)` — only when available.
  - `func (r *Router) Available() []string` (stable order of `members`)
  - `func (r *Router) Statuses() []Status`
  - `var ErrSessionCollision = errors.New("provider: session id reported by two providers")`

Rules the tests pin:
- Ownership is claimed by `Sessions` listings and by events; a listing or event from a different member for an owned id marks the id **colliding**: it is removed from listings, every call on it returns `ErrSessionCollision`, and one fixed line is logged once per id.
- `SendPrompt`, `ReplyPermission`, `Abort`, `Messages`, `Usage` go to the owner; an unowned id returns the existing `ErrSessionNotFound` wrapped; an owner that is unavailable returns `ErrUnavailable` (new: `errors.New("provider: provider unavailable")`).
- `SessionErrors` splits ids by owner and merges the answers.
- `Sessions` and `SessionStatusMap` are the union over available members; a member's listing error is logged and that member's sessions are skipped (the others still answer). `Sessions` sets `Session.Provider`.
- `UnresolvedPermissions` is the union over available members; it is used only by single-member callers after Task 5.
- `Capabilities()` is the OR of available members' fields.

- [ ] **Step 1: Write the failing tests** with two `fake.Fake` members `a` and `b`: `TestRouterRoutesPromptToOwner` (session listed by `b`; `SendPrompt` reaches `b` only), `TestRouterUnionListsWithProvider` (sessions of both, each `Provider` set), `TestRouterListingErrorSkipsMember` (`a.Sessions` fails → `b`'s sessions still returned, nil error), `TestUnknownSessionNotFound` (`errors.Is(err, ErrSessionNotFound)`), `TestCollidingSessionIsRefused` (both list `s1` → absent from listings, `SendPrompt` returns `ErrSessionCollision`, neither fake received it), `TestSeededOwnerRoutes` (`Seed({"s9":"b"})`, never listed → `ReplyPermission` reaches `b`), `TestSeedDoesNotOverrideListing` (listed by `a`, seeded `b` → routes to `a`), `TestSessionErrorsSplitByOwner`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/provider/ -run Router\|Session` — expect FAIL: `undefined: NewRouter`.
- [ ] **Step 3: Implement** `router.go`: one `sync.Mutex` guarding `owner map[string]string`, `colliding map[string]bool`, member state. No lock is held while calling a member.
- [ ] **Step 4: Run** `go test -count=1 ./internal/provider/...` — expect PASS.
- [ ] **Step 5: Commit** `feat(provider): route session calls to the owning provider`.

---

### Task 4: Router connection, availability and the merged stream

**Files:**
- Modify: `node/internal/provider/router.go`, `node/internal/provider/router_test.go`

**Interfaces:**
- Produces: `func (r *Router) Connect(ctx context.Context) (<-chan Event, error)` — returns once every member had one attempt; never fails because a member failed (only on a second call: `errors.New("provider: router already connected")`). Each member that fails its `Connect` is `unavailable` with reason `"not reachable"` (or `"not supported on this system"` for an `errors.ErrUnsupported`-wrapped refusal) and is retried every `Retry`; one that succeeds becomes `available` and `OnAvailable(name)` is called **after** its first event can be forwarded. Every forwarded event has `Provider` set to the member name and claims ownership of `SessionID`. A member channel that closes while `ctx` is live marks it `unavailable` with reason `"disconnected"` (not retried in this slice). The output channel closes only after every member channel closed and `ctx` is done.

- [ ] **Step 1: Write the failing tests** using a test member wrapping `fake.Fake` whose `Connect` can be made to fail N times and an injected `After` that the test fires by hand: `TestConnectWithNoMemberAvailable` (both fail → nil error, open channel, both `Statuses()` unavailable with reason `"not reachable"`), `TestFailedMemberRetried` (fire the retry → member available, `OnAvailable("b")` called once, its events arrive with `Provider:"b"`), `TestEventsTaggedAndOwned` (event from `a` → `Provider:"a"`, `Owner(sid)=="a"`), `TestClosedMemberMarkedDisconnected`, `TestStatusReasonIsFixed` (member error text containing `"secret"` → `Reason` has no `"secret"`), `TestOutputClosesAfterCtx`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/provider/ -run 'Connect|Retried|Tagged|Disconnected|Reason|Closes'` — expect FAIL.
- [ ] **Step 3: Implement**: one forwarding goroutine per connected member (reads member channel, tags, claims, sends to `out` without holding the Router lock); retries scheduled with `After`; `Version` in `Status` stays `""` in this slice.
- [ ] **Step 4: Run** `go test -count=1 -race ./internal/provider/...` on Linux CI (locally without `-race`) — expect PASS.
- [ ] **Step 5: Commit** `feat(provider): connect every provider and retry the missing ones`.

---

### Task 5: Commands record the provider and recover per member

**Files:**
- Modify: `node/internal/commands/service.go` (`cmd` :177, `append` :188, `step` :200, `Ingest` :229, `openCmds` :340, `RunRecovery` :380, `ReconcileApprovals` :441, `recoverNonDurable` :500), and where `Approve`/`Prompt`/`Abort` create rows
- Modify: `node/internal/events/store.go` (`OpenCommands`, `OpenAllCommands`, `DispatchedCommands` already return `cols`, so `Provider` comes along)
- Test: `node/internal/commands/recovery_multi_test.go` (new), existing `reconcile_test.go`

**Interfaces:**
- Consumes: `events.Event.Provider` (Task 2); `provider.Router` methods `Owner`, `Member`, `Available` (Task 3).
- Produces:
  - `type Members interface { Available() []string; Member(name string) (provider.Provider, bool); Owner(sessionID string) (string, bool) }` in `commands`; `*provider.Router` satisfies it.
  - `func (s *Service) RecoverMember(ctx context.Context, name string) error` — runs recovery then approval reconciliation for that one member.
  - `RunRecovery` and `ReconcileApprovals` keep their signatures. When `s.prov` implements `Members`, each runs once per available member over only the rows whose owner is that member (owner = the row's `Provider`, else `Owner(session)`); rows with no owner or an unavailable owner are left untouched. Otherwise behaviour is exactly today's.
  - Every row the Service writes carries the provider: provider rows take `ev.Provider`; command rows take `cmd.provider` (loaded from the row, or set from `Owner(session)` when a command is created).

- [ ] **Step 1: Write the failing tests** with a Router over fakes `a` (durable) and `b` (non-durable): `TestRowsCarryProvider` (an event from `b` and the command rows it advances all have `Provider:"b"`), `TestRecoveryPerMember` (one stranded command per member; `a` resolves by its durable rule, `b` by the non-durable rule, each consulting only its own member), `TestRecoverySkipsUnavailableMember` (`b` unavailable → its command stays `DISPATCHED`, `a`'s is recovered, `RunRecovery` returns nil), `TestReconcileSkipsUnavailableMember` (a pending `b` approval is not expired while `b` is down), `TestRecoverMemberLater` (after `b` becomes available, `RecoverMember(ctx,"b")` recovers its command and reconciles its approvals).
- [ ] **Step 2: Run** `go test -count=1 ./internal/commands/ -run 'Provider|PerMember|Unavailable|Later'` — expect FAIL.
- [ ] **Step 3: Implement**: extract today's bodies into `recoverWith(ctx, p provider.Provider, keep func(events.Event) bool)` and `reconcileWith(ctx, p, keep)`; `RunRecovery`/`ReconcileApprovals` loop members; `RecoverMember` calls both for one name under `s.mu`.
- [ ] **Step 4: Run** `go test -count=1 ./internal/commands/ ./internal/events/` — expect PASS, existing recovery and reconcile tests unchanged.
- [ ] **Step 5: Commit** `feat(commands): recover and reconcile each provider on its own`.

---

### Task 6: API and Node wiring

**Files:**
- Modify: `node/internal/api/handlers.go` (`sessions` :458, `/node` :93 and :136, routes), `node/internal/api/api.go` (route table)
- Modify: `node/nodeapp/nodeapp.go` (`newProvider` :47, startup :298-401)
- Modify: `protocol/openapi.yaml`, `web/src/api/schema.d.ts` and `mobile/src/api/schema.d.ts` (generated), `README.md`
- Test: `node/internal/api/providers_test.go` (new), `node/nodeapp/main_test.go`

**Interfaces:**
- Consumes: `Router.Statuses()`, `Router.Available()`, `Router.Seed`, `RouterOptions.OnAvailable` (Tasks 3–4); `Store.SessionProviders` (Task 2); `Service.RecoverMember` (Task 5); `config.Providers` (Task 1).
- Produces:
  - `GET /api/v1/providers` → 200 `{"providers":[Status...]}` in member order, authenticated like every API route.
  - Each session object in `GET /sessions` carries `provider`.
  - `GET /node` keeps `provider`, now the first available member (or `""`), marked `deprecated: true` in `openapi.yaml`.
  - `newProvider` returns `(*provider.Router, error)`; the error is only for invalid configuration (exit 2 as today).
  - Startup order: build Router → open store → `Router.Seed(store.SessionProviders())` → `Router.Connect` → `RunRecovery` → `ReconcileApprovals` → listen. `OnAvailable` is wired to `svc.RecoverMember` (logged on error, never fatal) once `svc` exists; a member that becomes available before that is covered by the startup `RunRecovery`.
  - The `fail("provider", err)` exit at `nodeapp.go:384` is removed: a member that cannot connect is logged once as `level=WARN msg=provider name=<name> status=unavailable` with the fixed reason.

- [ ] **Step 1: Write the failing tests**: `TestProvidersEndpoint` (two fakes, one unavailable → body lists both with states and reasons; no auth → 401), `TestSessionsCarryProvider`, `TestNodeProviderIsFirstAvailable`, and in `nodeapp`: `TestRunStartsWithNoProvider` (`TSUKURU_PROVIDER` unset, `TSUKURU_CLAUDE_BIN` pointing at a missing file, `TSUKURU_OPENCODE_URL` at a closed port → the Node prints its `open` line, `GET /api/v1/providers` answers both unavailable, exit only on cancel), `TestLateMemberIsRecovered` (an OpenCode stub that starts refusing and accepts after the first retry fires → its stranded command is recovered without a restart), and update `TestRunUnknownProviderExit2BeforeStore` to keep passing.
- [ ] **Step 2: Run** `go test -count=1 ./internal/api/ ./nodeapp/ -run 'Providers|CarryProvider|FirstAvailable|NoProvider|LateMember'` — expect FAIL.
- [ ] **Step 3: Implement** the handler, the route, the wiring, the `openapi.yaml` additions (`/providers`, `ProviderStatus` schema, `Session.provider`, `NodeInfo.provider` deprecated), then run `npm run gen:types` in `web/` and `mobile/`.
- [ ] **Step 4: Update `README.md`**: `TSUKURU_PROVIDER` row now reads "unset runs every available provider (`claude`, `opencode`); set to one name to run only that one; `fake` is the demo"; Quickstart unchanged (it sets `fake`).
- [ ] **Step 5: Run the full checks**: `go test -count=1 ./...`, `go vet ./...`, `gofmt -l .` in `node/`; `go test -count=1 -tags stubweb ./...` in `desktop/`; `npm run typecheck && npm test` in `web/` and `mobile/`; `git diff --exit-code -- src/api/schema.d.ts` in both after staging. Expect all PASS and no drift.
- [ ] **Step 6: Commit** `feat(node): run every available provider and start without one`.

---

## Out of this slice

Projects, membership and `CreateSession` (slices 2–4), the repository endpoint (slice 5) and every UI change (slices 6–7). `Status.Version` stays empty until a slice needs it. Retrying a member that disconnected after connecting is left to its own adapter's reconnect.
