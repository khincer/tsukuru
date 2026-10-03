# Tsukuru — plan and status

Last reviewed: 2026-10-02 against `origin/main` (`cb1f09a`).
Working conventions live in [AGENTS.md](AGENTS.md); the visual language in
[design.md](design.md). SDD artifacts live in Engram under `sdd/{change}/…` (see
"Where the records are" at the end).

## Snapshot

| Check | State |
|---|---|
| `origin/main` | `cb1f09a`, PRs #1–#12 merged |
| CI (`go-ubuntu`, `go-windows`, `web`) | green on `main` |
| Go tests (`go test -count=1 ./...`, 10 packages) | pass |
| Web tests (Vitest, 179 tests) | pass |
| Typegen drift (`npm run gen:types`) | none |
| Remote | `github.com/khincer/tsukuru` |

Architecture, in one paragraph: a local Go **Node** talks to a coding agent (OpenCode
first) as an HTTP/SSE client, writes an append-only SQLite event log, and exposes an
authenticated REST + WebSocket API on loopback. A React **web client** (served by the
Node from `TSUKURU_WEB_DIR`) shows the activity and lets a human approve operations.

## Done

### Phase 0 — web proof of concept (shipped)

| Change | What it delivered | SDD record |
|---|---|---|
| `tsukuru-architecture-plan` (slice 1) | protocol schema, append-only event store, command state machine, provider contract, fake provider, acceptance loop | archived |
| `p0-opencode-adapter` (slice 2) | real OpenCode HTTP/SSE adapter, reconnect + resync, httptest stub, mutex-serialised `Service` | archived |
| `p0-node-api` (slice 3a) | REST + WebSocket API, Host/Origin/token security baseline, runnable `cmd/tsukuru`, CI workflow | archived |
| `p0-web-ui` (slice 3b) | token handling, typed API client, reducer, WS stream, screens, approvals/prompt/abort, static serving + CSP, CI `web` job, README | **code merged, SDD not closed** (see Housekeeping) |

### Phase 1, slice 4 — `p1-atomic-recovery` (shipped, PRs #1–#4)

- Atomic ingestion: one provider event = one transaction, one `Changed()` fire.
- Startup recovery of commands stranded in `DISPATCHED`, reconciled against provider
  truth (`UnresolvedPermissions`, `SessionStatusMap`).
- Retry after `FAILED`/`CANCELLED` (migration 002 drops `ux_perm_resolved`; exclusivity
  now enforced in `Service.Approve` under `mu`).
- `Abort` is atomic; the pending list shows retryable permissions; the slow-consumer
  e2e flake is fixed.

### Phase 1, slice 5 — `p1-hardening` (shipped)

### Phase 1, slice 6 — p1-web-session (shipped)

- Web: pair on load (strips #code= before render), session-only when storage blocked, Sign out in bar.
- Security: pairing code never leaks to URLs/logs/DOM; legacy #token= removed; setCredential rejects malformed 201s.
- Node: no generated token printed on startup (pairing code only on terminal); CLI harness uses open() + token shim.
- PRs #17 and #18 merged (main e0a78a4); web 230/230, node 417 pass/0 fail/2 skip, all gates green.


- Provider events and `Abort` now reach every open command of a session, in one
  transaction (approving two permissions on one session no longer strands the first).
  `OpenCommandForSession` is gone, replaced by `Store.OpenCommands`.
- The unobserved defaults are pinned by tests (server header/idle timeouts, WS write
  timeout and ping interval, the 30 s provider and 10 s recovery deadlines); the
  adapter's `tracker.busy` is pruned on idle.
- `TSUKURU_ALLOWED_ORIGINS` is validated (exit 2), the SQLite file is created at 0600,
  and a source-scan test fails on `InsecureSkipVerify` or a wildcard origin pattern.
- `session.error` skips an open command that has no legal edge to `FAILED` instead of
  rolling back the whole ingest.
- Decisions recorded: `Service.mu` across provider calls is documented, not narrowed;
  there is no `Service.Cancel` (`Abort` is the cancel); the non-loopback bind moves to
  Phase 2.

### Phase 1, slice 6 — `p1-command-ledger` (shipped as three changes, PRs #8–#10)

- `p1-ledger-ids` (#8): every row carries a correlation id (the command id, or an
  `op-…` id for `node.prompt` / `node.abort` / `node.error`) and a `causation_id` (the
  seq of the row it reacts to); each `CANCELLED` row cites its `node.abort`.
- `p1-command-trace` (#9): `GET /api/v1/commands/{command_id}` returns the command view,
  its events and what caused them (404 `unknown_command`); `/events?correlation_id=`.
- `p1-idempotency` (#10): an optional `Idempotency-Key` header on approval replies,
  prompt and abort. A replay writes nothing and answers `Idempotency-Replayed: true`;
  a key reused for a different request is 422 `idempotency_key_reused`. Migration 003
  adds the unique index. The web client sends a fresh `crypto.randomUUID()` per action.
- Carried to Phase 2: keys are scoped per Node, not per principal (a token holder can
  tell whether a key exists); clients must never derive keys from user data (the log
  cannot redact them); `randomUUID` needs a secure context off loopback.

### Phase 1, slice 7 — `p1-projects` (shipped, PR #12)

- Every event-log row now carries the `project_id` of its session when it is known.
  The OpenCode adapter keeps a session → project map from `GET /session` (refilled on
  every attach/resync; one refetch per unknown session per connection) and stamps each
  provider event. Command rows inherit their command's project; `node.prompt`,
  `node.abort` and `node.error` look it up in the log. Unknown stays NULL, no backfill.
- Migration 004 adds `ix_session` on `events(session_id, seq)`.
- Node-only: no API contract or web change.
- Deviation: it keeps `/event` rather than switching to `/global/event` (the resync
  endpoints are per instance, and the `/global/event` project value is unverified).
  Multi-instance projects wait for the live smoke.
- Left for later: an optional `p1-projects-ui` slice (a readable project name,
  header counts); the first prompt of a brand-new session has no project by design.

### Repository

- `AGENTS.md`, `design.md`, `README.md` (quickstart, dev mode, security notes).
- `.gitattributes` pins `eol=lf`; CI runs Go on ubuntu (`-race`) and windows, plus web.

## Housekeeping (do first, small)

1. **Close `p0-web-ui` in SDD.** The code merged but there is no verify report or archive
   report, and the tasks ledger (`sdd/p0-web-ui/tasks`) is stale. Run verify against the
   spec, then archive. The runtime ledger still holds one interrupted attempt for
   `p0-web-ui`.
2. ~~Sync local `main`~~ — done.
3. ~~Phantom modified files~~ — resolved. The contents were byte-identical to `HEAD`;
   git only held stale index metadata, and `git add -u` cleared it.
4. **Prune merged branches** (`feat/p0-*`, `feat/p1-*`, `fix/*`, `chore/*`).
5. **Never verified live (user-owned):** a browser pass against a real OpenCode, and the
   gated `TSUKURU_OPENCODE_LIVE=1` smoke test. Both are needed to settle the unknowns
   listed under Risks.
6. **CI runners.** `actions/checkout@v4` and `actions/setup-go@v5` run on the
   deprecated Node 20 runtime; bump them. `ubuntu-latest` moves to 26 on 2026-10-19.
7. **Web test flake.** `SessionScreen.test.tsx` ("the history lands from seq 0…")
   sometimes fails with `res.sessions is not iterable` in `reduceSessions`; it failed
   once on PR #12 and passed on rerun.

## Remaining work

Sizing note: slices 1–4 ran about 2–2.5x their estimates, with tests roughly 55–70% of
the lines. Keep each change to a size one person can review, and budget accordingly.

### Phase 1 — reliable local Tsukuru (rest)

Order is by dependency. Each row becomes one SDD change.

| # | Change (working name) | Scope | Why this position |
|---|---|---|---|
| 1 | ~~`p1-hardening`~~ | shipped (see Done) | — |
| 1b | `p1-resync-errors` | a `session.error` missed during an SSE disconnect resyncs as success, and startup recovery has the same blind spot; the only candidate signal is `GET /session/{id}/message` `info.error`, whose shape was never verified live — run the live smoke first | split out of hardening: needs real OpenCode evidence |
| 2 | ~~`p1-command-ledger`~~ | shipped (see Done) | — |
| 3 | ~~`p1-projects`~~ | shipped (see Done) | — |
| 4 | `p1-identity-auth` | machine identity, real authentication replacing the static token, session persistence, process tracking | prerequisite for any remote access |
| 5 | `p1-git` | git status, changed files and diff in the Node; a Changes view in the web client | independent of 2–4, can move earlier if wanted |
| 6 | `p1-replay-read-models` | replay tooling, state reconstruction from the log, read models | easiest once ids and projects exist |

Also open, to decide inside the changes above: write-time redaction of secrets in
`permission.asked` raw payloads (the log is append-only, so it cannot be purged later);
ghost approvals after a restart (confirm whether recovery covers permissions resolved
while the Node was down); `RecoveryTimeout` stays a struct field (decided: no env var).

### Phase 2 — remote web

Tailscale connectivity, remote browser access, device identity and pairing, secure
authentication, remote command execution, reconnect and sync. Tailscale gives network
identity, not application authorisation, so pairing stays required. Depends on
`p1-identity-auth`. Also owns the opt-in non-loopback bind (deferred from hardening: it
touches the Host allowlist, CSP and printed URL, and would put a static token on plain
HTTP). Includes the packaging question deferred from Phase 0 (`go:embed`
of the web build, or keep serving from a directory).

### Phase 3 — desktop

Reuses the same protocol: richer navigation, transcripts and diffs, logs, configuration,
approval policies, usage information, native integration.

### Phase 4 — mobile

Attention-and-control client: approvals inbox, prompt, cancel, status. Push
notifications (APNs/FCM) are introduced here, not earlier. Desktop stays before mobile.

### Phase 5 — more providers

Claude Code, then Codex, each behind the capability-based `Provider` interface. The
interface is provisional until the Claude Code adapter exists (its approval mechanism
differs); expect one revision. Today only the OpenCode adapter and the fake exist.

### Phase 6 — advanced

Usage and cost analytics, budgets, summaries, approval policies, automation,
notification preferences, orchestration across providers.

## Risks and unverified assumptions

- OpenCode specifics never checked against a live instance: how `/event` is scoped to a
  directory, the unit of `time.updated`, whether the plain TUI serves HTTP, and a real
  second-client approval race (it was only simulated).
- The permission API differs across OpenCode versions; the adapter pins a minimum
  (1.18.33) and gates on `/global/health`.
- Verbatim command text and prompts sit in an append-only log that cannot be purged.
- Migration 002 is irreversible.
- `//go:linkname` is used by one test seam; a future Go release may reject it (the build
  would fail loudly, not silently).
- The sole-writer test (`TestOnlyCommandsAppendsTransitions`) is a regression guard, not
  a proof.

## Where the records are

Engram project `tsukuru`, topic keys `sdd/{change}/{proposal,spec,design,tasks,apply-progress,verify-report,archive-report}`.

| Change | Archive report |
|---|---|
| `tsukuru-architecture-plan` | #585 |
| `p0-opencode-adapter` | #593 |
| `p0-node-api` | #611 |
| `p1-atomic-recovery` | #661 |
| `p1-hardening` | proposal #664, spec #665, design #666, tasks #667, verify #675 |
| `p1-ledger-ids` | `sdd/p1-ledger-ids/archive-report` |
| `p1-command-trace` | #700 |
| `p1-idempotency` | #715 |
| `p1-projects` | `sdd/p1-projects/archive-report` (verify #721) |
| `p0-web-ui` | none yet (proposal #612, spec #613, design #614, tasks #615) |
