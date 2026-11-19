# Tsukuru — plan and status

Last reviewed: 2026-11-19 against `origin/main` (`b10389c`) plus `feat/projects` (53 commits ahead).
Working conventions live in [AGENTS.md](AGENTS.md); the visual language in
[design.md](design.md). SDD artifacts live in Engram under `sdd/{change}/…` (see
"Where the records are" at the end).

## Snapshot

| Check | State |
|---|---|
| `origin/main` | `b10389c` |
| CI (`go-ubuntu`, `go-windows`, `web`, `mobile`, `desktop-windows`) | runs on the `feat/projects` PR |
| Go tests (`go test -count=1 ./...`, 17 Node packages, 6 desktop packages) | pass locally (2026-11-19) |
| Web tests (Vitest, 603 tests) | pass locally |
| Mobile tests (jest-expo, 201 tests) | pass locally; one `approvals.test.tsx` failure seen once under load, not reproduced |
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
| `p0-web-ui` (slice 3b) | token handling, typed API client, reducer, WS stream, screens, approvals/prompt/abort, static serving + CSP, CI `web` job, README | archived (2026-10-30) |

### Phase 1, slice 4 — `p1-atomic-recovery` (shipped, PRs #1–#4)

- Atomic ingestion: one provider event = one transaction, one `Changed()` fire.
- Startup recovery of commands stranded in `DISPATCHED`, reconciled against provider
  truth (`UnresolvedPermissions`, `SessionStatusMap`).
- Retry after `FAILED`/`CANCELLED` (migration 002 drops `ux_perm_resolved`; exclusivity
  now enforced in `Service.Approve` under `mu`).
- `Abort` is atomic; the pending list shows retryable permissions; the slow-consumer
  e2e flake is fixed.

### Phase 1, slice 5 — `p1-hardening` (shipped)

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

### Phase 1, slice 8 — `p1-identity-auth` (shipped, PRs #14–#16)

- `p1-node-identity` (#14): the Node identifies itself with a machine id and signs its
  requests, replacing the anonymous loopback assumption.
- `p1-device-credentials` (#15, #16): real authentication replacing the static token;
  session persistence and process tracking.
- Carried to Phase 2: any remote access now depends on this being complete.

### Phase 1, slice 9 — `p1-web-session` (shipped, PRs #17–#18)

- Web: pair on load (strips `#code=` before render), session-only when storage is blocked,
  Sign out in the bar.
- Security: the pairing code never reaches a URL, log, DOM or error message; the legacy
  `#token=` reader is gone; `setCredential` rejects a malformed 201 before it mutates
  storage (a half-credential would otherwise read back as a silent sign-out).
- Node: no longer generates or prints a token on startup — the pairing code is the only
  secret a terminal sees. The CLI test harness gained an `open()` helper and a documented
  `url()` shim so the 19 existing call sites keep working.
- Verify obs #756: 28/28 web scenarios traced to concrete assertions, AM1–AM4 covered,
  leak audit proven non-vacuous against a header-smuggling mutant.

### Phase 1, slice 10 — `p1-git` (shipped, PR #19)

- `GET /api/v1/git/status?session_id=` returns porcelain status, diff stat and a truncated
  diff (500 lines / 50 KiB, `truncated` flag); non-work-trees answer `not_git_repo`.
  Repo-relative paths only, read-only, auth-protected.
- Web: `api.gitStatus()` plus a native `<details>` Changes disclosure in `SessionScreen`.
- The disclosure fetches **on open**, not on mount — mounting would add a queued fetch to
  every session-screen render and spawn a Git process per view.
- `not_git_repo` is detected from `git status`'s exit code, not by parsing stderr.
- Delivered as one PR under an explicit `size:exception`: 704 authored lines against a
  400-line budget. The task estimate said 257 and the phase carried no test allowance.
- Left for later: write operations, real-time watching, multi-repo worktrees, history.

### Phase 1, slice 11 — `p1-replay-read-models` (shipped, PRs #20–#21)

- `GET /api/v1/sessions/{session_id}/commands` and `GET /api/v1/projects/{project_id}/commands`
  return `{commands, as_of_seq, truncated}`, capped at 1000 commands. Read-only: appends nothing
  and never advances `as_of_seq`.
- Each command is rebuilt by `ViewOf` from its **complete** group of `command.transitioned`
  rows. The store therefore returns *every* transition, not the newest per command — `ViewOf`
  derives `created_at` from the first row, so a newest-only query would make `created_at`
  equal `updated_at` everywhere.
- Rows are read by `seq` and grouped by `correlation_id`, so commands keep creation order.
- There is **no projects table**: a project is only a `project_id` string on events, so an
  unknown project is 404 meaning "the log has never carried this id" — the same weak-but-honest
  notion a session uses. Rows with a NULL `project_id` arrive as `''` via `COALESCE`, so the
  equality predicate excludes them without a redundant `IS NOT NULL`.
- Shipped as two changes for review size: session scope (455 raw diff lines) then project scope
  (375). Production landed *under* estimate in both; the overrun is test surface.
- Left for later: a `project_id` index (only if a project's history measures slow), pagination
  or a cursor (only if the 1000 cap truncates a list someone needs), and web client wiring —
  nothing in the client calls these endpoints yet.

### Phase 1, slice 12 — `p1-scrub-permission-payloads` (shipped, PR #22)

- `provider.permission.asked` stores the provider's `properties` verbatim, so a bash permission
  carries `patterns` — agent-authored shell text that can hold credentials. The log is
  append-only, so a secret written there is permanent.
- `scrub()` in `node/internal/commands/scrub.go` strips node-known secrets (`config.Token()`,
  `config.OpenCodePassword()`, `creds.Code()`) and common secret shapes at the **single** write
  site: `Service.Ingest`'s `PermissionAsked` branch. `Service.Secrets` carries the values.
- Deliberate rule choices: bare `key=` is **not** scrubbed (it matches `--key=name`,
  `PRIMARY KEY=`, `KEY=value`); `sk-` is word-bounded so `task-`/`desk-`/`flask-` survive.
- The cap applies to string values **inside** `raw`, never to payload bytes: byte-level capping
  yields an invalid `json.RawMessage`, which fails `json.Marshal` at `service.go:134` and stops
  `Run`. A payload needing neither scrub nor cap is returned byte-identical — an unconditional
  re-marshal reordered keys, HTML-escaped `<>&`, and rounded integers past 2^53.
- The credential-in-log invariant is **reduced, not closed**: regex cannot catch every secret
  shape in arbitrary shell text. A `ponytail:` comment at the scrub site says so.
- Left for later: the same treatment for `session.error` payloads (also free text, still
  unscrubbed); a web-side `describeApproval` assertion; a stronger static guard (the current one
  is file-granular and would miss a `"permission.asked"` string literal or another package).

### Phase 1, slice 13 — `p1-resync-errors` (row 1b)

- A `session.error` missed during an SSE disconnect, or while the Node was down, now ends the
  command FAILED instead of resyncing as idle = success.
- Signal, verified live against OpenCode 1.18.34: `GET /session/{id}/message` keeps the failed
  run's `info.error` after the fact, byte-identical to the SSE `session.error` error object.
- New truth query `Provider.SessionErrors`, asked only for candidates: sessions going busy→idle
  in resync, and non-busy sessions of stranded commands in recovery. Usually 0–1 extra requests.
- Only the **newest** message counts, and only if it is an assistant message, so an
  errored-then-retried session stays clean. The parse is generic (presence of `info.error`),
  never a switch on `error.name` — only `MessageAbortedError` has been observed.
- Resync emits the synthetic `session.error` (`{"sessionID","error","synthetic":true}`) **before**
  the synthetic idle, not instead of it: `Store.SessionStatus` reads the latest
  `provider.session.status` row, so dropping the idle would leave the session busy forever.
- A 404 on the message read means "no error" (a session deleted during a disconnect must not
  wedge reconnect); any other read failure fails the resync and the existing backoff retries.
- Still unverified: the real 404 shape for a missing session, message-list paging, and whether
  non-abort model errors surface as `info.error` (if not, behaviour is today's — no regression).

### Phase 2, slice 1 — `p2-public-origin` (shipped, PR #27)

- Reaching the web client from another tailnet device through `tailscale serve`, with the Node
  still bound to loopback. One optional `TSUKURU_PUBLIC_URL` (https only, validated with
  `checkOrigin`, so no path/query/case/wildcard/default port) adds exactly one extra Host, one
  extra Origin and one `wss://` CSP source. Unset is byte-identical to before.
- `main` reads it before the DB, the lease and the code mint, so an invalid value exits 2 with
  nothing bound and no pair line. When set, the printed lines become loopback `open`, public
  `open`, then a single `pair` line on the public origin — the code is still printed exactly once.
- Refuses `http://` off loopback on purpose: secure context is what keeps `crypto.randomUUID`
  working for idempotency keys, and a plain-http public origin would put the exchange and the
  bearer credential on the wire in clear.
- Forwarded headers (`X-Forwarded-*`, `Forwarded`, `Tailscale-User-*`) are never read, so the
  proxy cannot be used to widen the allowlist. Pinned by tests.
- **Live check (2026-10-19, the pre-merge gate):** Node on `127.0.0.1:7878` behind
  `tailscale serve` at `https://kirk.tail91f85f.ts.net`. Printed lines in the documented order;
  `GET /` 200; `Origin: https://evil.example` 403; exchange 201 and single-use 401; authenticated
  request 200; CSP carried `wss://kirk.tail91f85f.ts.net`. **The public pairing URL worked in a
  browser.** That settles the open question from the design: the wire path is verified, and the
  allowlist covers both the preserved and the rewritten Host form by design.
- Deviations: the value is `TrimSpace`d (the spec said verbatim; matches `AllowedOrigins`).
  The README recipe (task 4.1) was intentionally skipped and re-homed to a docs change, so no
  remote-use instructions ship before pairing codes exist.
- Open, not defects: no unit test upgrades a WS with a public **Host** (public Origin is
  covered); no README recipe yet.

### Phase 2, slice 2 — `p2-pairing-codes` (shipped, PRs #28–#30)

- Shipped as two stacked slices on a tracker branch: #28 (code model) and #29 (stdin re-mint,
  race fix, README), both merged into `feat/p2-pairing-codes`, then landed on `main` as one
  squash, #30 (`5a76283`).
- The bootstrap code is now 8 chars a phone can type: a 30-char alphabet without `I L O U 0 1`,
  minted with `crypto/rand` and rejection sampling (no modulo bias). Input is normalised
  (ASCII whitespace and `-` stripped, uppercased). Still single-use, one code pairs one device.
- 15-minute TTL through the existing `now` seam, and a 10-attempt cap per live code. Wrong,
  expired, used and capped codes are the same `401 invalid_code`; a store error burns nothing.
- Deliberate contract change: a wrong guess now burns an attempt. Per-code is the only bound
  that holds behind `tailscale serve`, where the Node sees only the proxy's loopback address.
- A stdin line that is exactly `pair` mints a fresh code (replacing the old one) and prints the
  `pair` line again, on the public origin when `TSUKURU_PUBLIC_URL` is set. Order is mint →
  `AddSecret` → print, so the code is scrub-listed before it can escape. Other lines are
  ignored; EOF ends the loop, never the Node.
- `Service.Secrets` race fixed with a dedicated `secretsMu` and an `AddSecret` accessor that
  never takes `s.mu`; `TestAddSecretConcurrentWithIngest` is proven by the `go-ubuntu` `-race` job.
- README documents the code format, TTL, attempt cap and `pair` re-mint. No route, openapi or
  web change.
- Deviations: the attempt counter saturates at the cap instead of a bare `attempts++`
  (observably identical); `pairLoop` gets the cancellable run context rather than `ctx`.
- Verified and archived on 2026-10-20: verify PASS (0 critical, 0 warning, 2 suggestions; R1–R7
  traced to tests; TTL, attempt-cap and scrub mutations each killed), archive #1005. The live
  `tailscale serve` pass with the new code ran in `p2-remote-docs-smoke` (slice 3).
- Open, not defects: `bufio.Scanner`'s 64 KiB line cap can end the `pair` loop on an oversized
  stdin line (the Node keeps serving; re-minting then needs a restart); the `Secrets` race proof
  exists only in CI.

### Phase 2, slice 3 — `p2-remote-docs-smoke` (shipped, PR #31)

- README "Remote access over Tailscale": `tailscale serve 7878` in front of the loopback Node,
  `TSUKURU_PUBLIC_URL` set to the exact `https://` origin, the printed lines, and the rules that
  trip people up (exact origin or exit 2, serve the `TSUKURU_ADDR` port, MagicDNS and HTTPS
  certs, `serve` never `funnel`, Tailscale is not authorisation, how to stop). Docs only; it went
  in directly, without an SDD change.
- **Live smoke (2026-10-20):** a Node built from `d91e20e`, fake provider, scratch DB, behind a
  foreground `tailscale serve 7878` (Tailscale 1.102.4). Printed lines in the documented order
  with an 8-char code; `GET /` 200; CSP carries the public `wss://` source; no credential 401;
  `Origin: https://evil.example` 403; exchange wrong code 401, real code typed lowercase with a
  hyphen 201, reuse 401; authenticated request 200; the credential never reached the Node's
  output. After stopping, `tailscale serve status` reports no serve config.
- Open: a phone browser pass with the 8-char code (the phone was offline), and the stdin `pair`
  re-mint over the public origin (the smoke Node had no stdin; `TestPairRemintPublicOrigin`
  covers it).

### Phase 2, slice 4 — `p2-reconnect-nudge` (shipped, PR #33)

- Exploration of the rest of Phase 2 found remote command execution already works through
  `tailscale serve` (relative `/api/v1`, Bearer, `Idempotency-Key`), and reconnect already had
  jittered backoff, seq resume, dedupe and REST probing. The one gap: nothing reacted when a phone
  came back from the background or the network returned, so it waited up to 30 s or sat on a
  half-open socket.
- `openStream` now listens for `visibilitychange` (to visible), `online` and `pageshow`
  (persisted). A signal cancels the pending retry, detaches the old socket's handlers, closes it
  with 1000, resets the failure streak and reconnects from the last seq — even when the socket
  looks open, since a half-open socket cannot be told apart from a live one (user decision).
- Ignored while a socket is connecting or a probe is in flight, and after `stop()`, 401 or 403
  (now terminal for nudges). Signal sources are injectable. Web only: no Node, API or schema change.
- Verified (SDD verify PASS, 0 critical); a surviving mutant found by verify (the probe's
  `probing = false`) was closed with one more test before merge. Archive: see the records table.
- Known ceiling: a socket already stuck connecting before the phone slept is not replaced by a
  nudge. Open: a real phone pass.

### Phase 3, slice 1 — `p3-desktop-shell-layout` (shipped, PRs #35–#36)

- A desktop layout for the web client, web only (no Node, API or schema change, no native shell).
  A `Primary` nav (Projects, Approvals, Activity) beside the content; one `@media (max-width:
  48rem)` rule collapses it to one column with the nav as a row. Focus moves to the first `h2` in
  `main` (else `main`) on a route change, never on first load or a data update.
- `#/approvals` (#35): every pending approval across sessions, grouped under a session link,
  reusing the session screen's `Approvals`; the nav shows "Approvals (n)". Approvals of a session
  not loaded yet show as one line and still count.
- `#/activity` (#36): the whole event log, oldest first, one row per event, linked to its session
  when the client holds it, plain text ("Node") otherwise; reuses `chronicle` and `Feed`.
- User decisions (2026-10-20): committed `design.md` is the source of truth, so no bento overview
  yet (the bento rules live only in the uncommitted `design.md` edits); nav limited to the three
  pages with data; the inbox answers directly; activity oldest first.
- Delivered as two stacked PRs; verify PASS (0 critical) for each and for the whole change. A live
  check against a fake-provider Node (1280 px and 375 px) found an empty approvals group left behind
  after an answered command settled; fixed test-first before merge.
- Deviations: the mobile nav order stays Projects, Approvals, Activity (`design.md` §8 lists
  Activity before Approvals) so the visual order equals the Tab order; the inbox locks replies per
  session group; `vite.config.ts` keeps `?raw` CSS for the stylesheet tests.
- Open: the activity view renders the whole log (no cap yet); the collapse is checked on the CSS
  text and by hand, since jsdom does not evaluate media queries.

### Phase 3, slice 2 — `p3-event-timeline` (shipped, PRs #38–#39)

- A command trace, one compact row per command: start time, completion time once finished, the
  reply as the button label ("Approve"/"Reject"), every state it passed through on one line, the
  current state badge, the reason, and a failure's code and message as text.
- Built only from the `command.transitioned` rows the client already streams (from seq 0); the
  fold `commandTraces` in `web/src/state/trace.ts` mirrors `node/internal/commands/view.go`. No
  REST call, no Node, API or schema change. Commands are permission replies only; prompts and
  aborts are not traced yet.
- Session screen (#38): a "Commands" section, closed by default, between the approvals and the
  event feed. Project screen (#39): the commands of the project's held sessions, each linked to its
  session (the event envelope's `project_id` is optional and often empty, so it is not used).
- One terminal-state set (`TERMINAL`) now serves the result banner, the approval notes and the
  trace. Fixed in passing: the work-tree section's border used an undefined `--line` variable and
  never rendered.
- User decisions (2026-10-20): stream only; replies only; closed section; project trace now; every
  state on one line. Split into two stacked PRs by the review-budget guard; verify PASS (0 critical,
  0 warnings) for each and for the whole change; checked live at 1280 px and 375 px.
- Open: the trace renders the whole log (no cap); its layout has no automated test.

### Phase 3, slice 3 — `p3-diff-view` (shipped, PRs #41–#42)

- The Changes tab shows one section per changed file, open by default: the path (renames as
  `old -> new`), a `+a -r` count, and the hunks with added and removed lines in muted green and
  rust tints. Every state says what it is: binary, mode change, pure rename, a missing newline at
  end of file, a CRLF `␍` marker, and the point where a truncated diff was cut.
- Built only from the existing git payload. #41: the pure parser `parseDiff`/`unquotePath` in
  `web/src/state/diff.ts` (git's C-quoted paths decoded, combined diffs kept as raw lines). #42:
  the sections in `SessionScreen.tsx`; the raw `diff_stat` block is gone and the file list shows
  decoded paths. No Node, API or schema change.
- User decisions (2026-10-21): staged and untracked files are labelled "no unstaged diff" in the
  list; files open by default; drop `diff_stat`; muted tints; renames as `old -> new`. Verify PASS
  with one warning (spec wording, fixed at archive); checked live at 1280 px and 375 px.
- Open, follow-ups: the Node should diff against `HEAD` so staged changes show a diff;
  `parsePorcelain` trims the status code (`node/internal/api/handlers.go`), which contradicts
  `openapi.yaml` (`" M"`), so the client must not parse the raw `status` field.

### Phase 3, slice 4 — `p3-devices-settings` (shipped, PRs #44–#45)

- A Settings page, last in the primary nav (`#/settings`). It fetches its own data, so `Screens`
  renders it before the sessions "Loading" gate. Web only: the Node already had
  `GET /auth/devices` (with `current`) and `DELETE /auth/devices/{id}`; no Node, API or schema change.
- #44: `api.devices()` and `api.node()`, the route and nav link, and a Node card (node id, version,
  start time). #45: the device list — active first, revoked ones after, muted and labelled
  "Revoked <date>"; "This device" only on the `current` row (a static-token session has none);
  "never" for a device never used — and an inline two-step revoke (Revoke → Confirm or Cancel, one
  row at a time, Cancel focused, Escape returns focus to Revoke). Revoking another device refetches
  with a "Revoked." status; a failed refetch keeps the old list and shows the error. Revoking this
  device goes only through the Shell's sign-out (`beginSignOut`), so the sign-out notice shows, and
  every Revoke and the bar's Sign out stay disabled while it is in flight.
- User decisions (2026-10-22): the effective-config endpoint is later (a fixed allowlist struct and
  a sentinel-secret test if built); inline two-step confirm (committed `design.md` has no
  destructive-action rule, recorded as a deviation); revoked devices shown muted; add-device and
  rename out of scope (minting a pairing code stays stdin-only).
- Verify PASS (0 critical); the one real gap it found (no test that a failed refetch keeps the old
  list) was closed with a test before merge. PR 2 ran 501 lines at apply (529 merged, with that
  test), kept as one PR; its ledger attempt hit a 500-line cap and needed a reset, which the user
  authorized. The whole change is 11 files, +704/−7.
- Open, not defects: `beginSignOut` has no re-entry guard of its own (the screen's lock and the
  disabled bar button prevent a double call); the bar's Retry and an open Confirm can both be
  accented; a socket closed for revocation before sign-out finishes can still show "Node
  restarted" (an existing race); `design.md` §8's mobile list omits Settings; the node card shows
  `started_at` as raw ISO text.

### Phase 3, slice 5 — `p3-opencode-v2-gate` (shipped, PR #47)

- A live check against OpenCode 2.0.29 (2026-10-22, existing sessions only, nothing created)
  showed every v1 route the adapter uses (`/global/health`, `/session`, `/event`, `/permission`,
  `/session/{id}/message`, `/session/status`) answers 200 with the web UI's HTML page. The v2 API
  lives under `/api/*` behind Basic `opencode:<server password>` (generated at startup), with
  `{data, cursor}` paging and a flat message union on `type`. Record: Engram #1093.
- The adapter's version check had only a minimum, and on 2.x the health call failed with an
  opaque JSON decode error. Now `versionOK` has an exclusive `MaxVersion = "2.0.0"`, and
  `client.Health` decodes the reply itself: a body that is not 1.x health JSON with a version is
  refused with one message naming the media type and the supported range (`>= 1.18.33, < 2.0.0`).
  Decode first, so a real 1.x server with any Content-Type still connects. No body, decode error,
  header value or password reaches an error. Startup is unchanged (exit 1 before binding); the
  README states the range.
- User decision (2026-10-22): ship this gate first, then `p3-transcripts` on 1.x shapes; OpenCode
  2.x support is a later change. On this machine (OpenCode 2.0.29) the Node now refuses to start
  with that message.
- Verify PASS (0 critical); design and apply each needed one corrective re-run (a missing startup
  test; pinning the full refusal message). The spec's Content-Type clause was amended to
  decode-first at archive.

### Phase 3, slice 6 — `p3-transcripts` (slices 1–6 shipped, PRs #49–#55; slice 7 pending)

- Read-through session transcripts: `GET /api/v1/sessions/{session_id}/messages?limit=` (default
  50, at most 200) reads `Provider.Messages` on each request and never writes to the event log.
  Statuses are exactly 200/400/401/403/404/502 (provider failures are 502 with fixed text; the
  cause is only logged).
- Every field is scrubbed before it is capped (text, JSON-aware tool input, tool output, labels),
  so a secret straddling the cut is fully redacted; each cut part carries `truncated`.
- Fixed in passing (#50): an `sk-`/`ghp_` token right after a JSON escape (`\n`, `\t`, `\b`, `\f`,
  `\uXXXX`) escaped the scrubber, on the existing `permission.asked` log path too. Tokens already
  written that way stay in the append-only log.
- Web: a "Transcript" section on the session screen, closed by default and loaded on open. Text
  and "Thinking" are plain text; tool calls show `name — status` with collapsed input and output;
  "(cut)" markers; a secrets notice and a cut notice; Refresh; an error state; stale responses
  dropped; remounted per session.
- Slices: 1 provider contract and fake (#49); 2a scrub functions (#50) and 2b handler (#51), split
  for the review budget; 3 OpenAPI and types (#52); 4–6 web (#53–#55). Verify PASS for each.
- Pending — slice 7 (R3, R4): the OpenCode 1.x mapping. `opencode.Adapter.Messages` is still a
  placeholder, so a real Node answers 502 for transcripts. It needs a read-only live check against
  an installed OpenCode **1.x** (response shape, time unit, part types and keys, tool statuses,
  `?limit` order, unknown-session status, large output), then `client.Transcript` with an 8 MiB
  bound. Archive follows slice 7.
- Records: proposal #1094, decision #1098, spec #1106, design #1107, design gate #1121, tasks
  #1120, apply #1122, verify #1123.

### Phase 5, slice 5b — `p5-opencode-v2` (shipped and archived, PRs #58–#71)

- The OpenCode adapter now speaks OpenCode 2.x as well: `v1` and `v2` backends behind one
  interface, chosen by a startup probe. 1.x (`>= 1.18.33, < 2.0.0`) behaves as before apart from
  the refusal and 401 texts; 2.x (`>= 2.0.29, < 3.0.0`) uses `/api/*` (session list and status,
  `{data, cursor}` message paging, the per-session permission list, queued prompts, interrupt,
  and a typed event stream).
- Probe: `/global/health` first. A 1.x health reply in range selects v1; a 401 is a credential
  error that names `TSUKURU_OPENCODE_PASSWORD` and `OPENCODE_SERVER_PASSWORD` ("same value"); a
  reply that is not accepted 1.x health (2.x serves its web UI there) falls through to
  `/api/info`, and 2.x is accepted only in range. Every other refusal names both ranges.
  The password stays in the Authorization header only.
- v2 liveness and completion: a 45 s idle watchdog, a coalesced resync, a 5-minute safety
  reconnect while any session is busy (permission waits count as busy), and a completed-run
  detector with a bounded idle re-read, because 2.x emits no idle or error event.
- Web (#69): the approval card now shows 2.x `resources` and judges risk on them.
- Live smoke before enabling (2026-10-24): the per-session permission list works for a session
  outside the server's start directory; a prompt to a busy session answers 200 and is absorbed
  into the running execution.
- Slices: S1 #58, S2a #59, S2b #60, S3 #61, S4a #62, SP #63 (paging), SL #64 (permission list),
  S4b #65, S4c1 #66, S4c2 #67, S5 #68 (reply, prompt, interrupt), SW #69 (web), S6a #70 (probe
  and dispatch behind an unexported flag), S6b #71 (the flag removed, gate-text and startup
  tests, README).
- Still parked: `p3-transcripts` slice 7 (the 1.x mapping). The v2 backend already reads
  messages.
- Verified PASS with warnings (0 critical) and archived with the spec amendments folded in.
  Open warnings: the `session.execution.failed` event name is unconfirmed live; a failed run
  whose idle message lands more than 350 ms after the session leaves the active list would end
  SUCCEEDED (the smoke saw both land together); a long permission wait reconnects every 5 min.
- Follow-ups: a prompt or abort for an unknown session answers 502 `provider_error`, not 404
  (also on 1.x); the approval card joins several commands with spaces under "Touches".
- Records: tasks #1148, design #1146, decisions #1144, live check #1152, smoke #1162, progress
  #1149 and #1150, verify #1164, archive #1165.

### Phase 3 follow-ups — `p3-followups` (local branch, not pushed)

A direct change, no SDD record. Each commit is green on its own.

- Git (`bc4b5a1`): the Node diffs against `HEAD`, so staged edits show in the Changes tab; a branch
  with no commit yet is compared with the empty tree (`hash-object -t tree`, so SHA-256 repositories
  work too). `files[].status` keeps both porcelain characters, as `openapi.yaml` always said, so
  `" M"` and `"M "` stay distinct; the client labels an untracked file "untracked, no diff".
- Desktop tests (`10a3ab7`): `startToasts` puts the notification service behind an interface, so a
  failed start is covered (one fixed log line, no click handler, no notifier). An end-to-end
  tray-and-toasts run proves the pairing code reaches only the first navigation; it killed a mutant
  that logged the code.
- Web (`a19506a`): `beginSignOut` joins a sign-out already in flight — two clicks in one act sent
  two revokes before. The node card shows `started_at` as a local date inside `<time datetime>`.
  `design.md` §8 lists Settings in the mobile navigation.
- Web (`a6c6a94`): the activity feed, the session chronicle and both command traces render the
  latest 200 rows, with "Showing the latest 200 of N." and a button that reveals the earlier ones.
- Web (`a2f8b70`): the project screen is the §9 bento overview. A summary line ("3 agents · 1
  waiting · 2 working"), then Attention, Agents and Recent activity cells in the §20 priority order,
  which is also the one-column collapse order. The track places the cells; Agents goes wide at three
  sessions; a container query drops the span once one track remains; only a waiting approval brings
  the accent. Plan, git and usage cells are not drawn: the client holds no plan data, and the other
  two are per-session reads. Checked live against the fake provider at 800 px and 375 px.
- Desktop (`6d08d22`): the icons are the §25 mark — a node, a thread that turns down, and a cursor
  — on the persimmon tile, supersampled 8×8; the ICO carries 16–256 px.
- Desktop installer (user chose Inno Setup, installed with winget, 2026-11-01):
  `desktop/installer/tsukuru.iss`, built by `build.ps1 -Installer [-Version x.y.z]` into
  `desktop/dist/tsukuru-setup.exe`. Per user (`PrivilegesRequired=lowest`, HKCU only, no UAC),
  Start menu entry, optional desktop shortcut. `AppMutex` is the Wails single-instance mutex
  (`wails-app-dev.tsukuru.desktop-sim`) with `CloseApplications=no`, so a running app is never
  killed mid-drain. Uninstall removes the toast `AppUserModelId` and `CLSID` keys and keeps
  `%LOCALAPPDATA%\Tsukuru`. `installer_test.go` pins those rules. Checked live: silent install
  and uninstall into a scratch directory; with the mutex held, setup and uninstall both exit 1
  and touch nothing; uninstall deletes both toast keys (the machine's own keys were exported and
  restored). CI installs Inno Setup with choco and builds the installer; that step has not run
  yet (nothing pushed). Not done: code signing, so SmartScreen will warn on first run.
- Still open: navigation blocking (Wails v3.0.0 has no public `NavigationStarting` hook to cancel with —
  rechecked on 2026-11-01). Not done: Retry and an open Confirm can both be accented (a visual
  call for the user, not a defect).
- Web (sign-out race): a 401 that empties the store while this device's revoke is in flight (its
  socket closes 1008 and the probe 401s) no longer shows "Node restarted": `signOutNow` claims the
  sign-out before the revoke goes out and sets the final message after it.

### Projects and multiple providers — `feat/projects` (pushed 2026-11-19, PR to `main`)

Spec `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`; one plan per slice under
`docs/superpowers/plans/` (2026-11-02 and 2026-11-09-*), each with its own deviations.

- Slices 1–5 (Node): provider router, projects store and API, suggestions and folder browser,
  `CreateSession`, repository summary.
- Slice 6 (web, `2026-11-09-project-web-ui.md`): project-first navigation and screens.
  - Deviation (user-approved in the spec): the primary navigation is Projects, Approvals, Settings.
    The Activity tab and its route are removed (`#/activity` lands on Projects); the activity lives
    on as each project's Recent activity cell. `design.md` §8 is updated in the same change.
- Web, after slice 6 (direct changes, no plan): the session screen opens on the transcript as a
  chat, with a pinned header, a docked prompt box (icon send and abort) and the session's changes in
  a right sidebar sized as a share of the width; the commands section is gone. Project header
  actions, Settings and sign-out are icon buttons in the top bar; the repository opens from a
  header button.
- Node fixes: `git`, `gh` and `claude` start without a console window; Claude sessions are titled
  by their chosen or generated name.
- Slice 7 (mobile, `2026-11-09-mobile-projects.md`): the projects list is the home, the project
  screen, starting a session from a project, and the approvals inbox grouped by project. The app now
  targets Android only. Open: the plan's Task 7 (README pass and its Deviations section).

### Repository

- `AGENTS.md`, `design.md`, `README.md` (quickstart, dev mode, security notes).
- `.gitattributes` pins `eol=lf`; CI runs Go on ubuntu (`-race`) and windows, plus web.

## Housekeeping (do first, small)

1. ~~Close `p0-web-ui` in SDD~~ — done 2026-10-30: the interrupted ledger attempt was reset
   (user-approved), verify passed with warnings on current `main` (eight p0 requirements are
   superseded by later changes), and the change is archived. A manual browser pass against the
   `fake` provider (the `ses_demo` flow, the Vite proxy, the CSP console check) stays user-owned.
2. ~~Sync local `main`~~ — done.
3. ~~Phantom modified files~~ — resolved. The contents were byte-identical to `HEAD`;
   git only held stale index metadata, and `git add -u` cleared it.
4. ~~Prune merged branches~~ — done 2026-10-20: every branch whose PR merged (or that `main`
   already contains) was deleted, locally and on `origin`.
5. **Live checks (user-owned):** the gated `TSUKURU_OPENCODE_LIVE=1` smoke test ran green
   on 2026-10-03 against OpenCode 1.18.34 (`opencode serve --port 4096`; the default port is
   random). A browser pass against a real OpenCode is still open; it settles the remaining
   unknowns listed under Risks.
6. ~~CI runners~~ — done: `actions/checkout@v7` and `actions/setup-go@v7` run on node24.
   `ubuntu-latest` moves to Ubuntu 26 on 2026-10-19; left unpinned, CI will show any break.
7. ~~Web test flake~~ — fixed. `useEventStream` refreshed its handler ref in a passive
   effect, so a frame landing between a commit and its effects reached the previous render's
   `onEvent`, whose `state.sessions` was still empty: a spurious `/sessions` refetch, which the
   test's fetch queue answered with an approvals body. The ref is now set in a layout effect;
   `App.test.tsx` pins the gap deterministically with a `MutationObserver`.

## Remaining work

Sizing note: slices 1–4 ran about 2–2.5x their estimates, with tests roughly 55–70% of
the lines. Keep each change to a size one person can review, and budget accordingly.

### Phase 1 — reliable local Tsukuru (rest)

Order is by dependency. Each row becomes one SDD change.

| # | Change (working name) | Scope | Why this position |
|---|---|---|---|
| 1 | ~~`p1-hardening`~~ | shipped (see Done) | — |
| 1b | ~~`p1-resync-errors`~~ | shipped (see Done, slice 13) | — |
| 2 | ~~`p1-command-ledger`~~ | shipped (see Done) | — |
| 3 | ~~`p1-projects`~~ | shipped (see Done) | — |
| 4 | ~~`p1-identity-auth`~~ | shipped (see Done, PRs #14–#16) | — |
| 5 | ~~`p1-git`~~ | shipped (see Done, PR #19) | — |
| 6 | ~~`p1-replay-read-models`~~ | shipped (see Done, PRs #20–#21) | — |

Also open, to decide inside the changes above: ghost approvals after a restart (confirm whether
recovery covers permissions resolved while the Node was down); `RecoveryTimeout` stays a struct
field (decided: no env var). Write-time redaction of secrets in `permission.asked` payloads is
done — see slice 12; `session.error` remains open.

### Phase 2 — remote web

| # | Change (working name) | Scope | Why this position |
|---|---|---|---|
| 1 | ~~`p2-public-origin`~~ | shipped (see Done, PR #27) | — |
| 2 | ~~`p2-pairing-codes`~~ | shipped (see Done, PRs #28–#30) | — |
| 3 | ~~`p2-remote-docs-smoke`~~ | shipped (see Done, PR #31) | — |
| 4 | ~~`p2-reconnect-nudge`~~ | shipped (see Done, PR #33) | — |
| 5 | ~~`p2-embed-web`~~ | struck (user, 2026-10-30): folded into the Wails desktop shell (Phase 3 row 6), which embeds the web build; the plain Node keeps `TSUKURU_WEB_DIR` for dev and remote use | — |

Decided on 2026-10-20 (user, from the `p2-remote-rest` exploration):
- Remote command execution needs no change: it already works through `tailscale serve`.
- The opt-in non-loopback bind is **dropped**: it would put credentials on plain HTTP and widen
  the Host and CSP allowlists, and `tailscale serve` already covers remote access. Tailscale
  gives network identity, not application authorisation, so pairing stays required.
- Packaging (`go:embed` or a directory) is optional and last (row 5).

### Phase 3 — desktop

Reuses the same protocol: richer navigation, transcripts and diffs, logs, configuration,
approval policies, usage information, native integration. Scoped by the `p3-desktop` exploration
(Engram #1016): start web-only and keep the client shell-agnostic.

| # | Change (working name) | Scope | Why this position |
|---|---|---|---|
| 1 | ~~`p3-desktop-shell-layout`~~ | shipped (see Done, PRs #35–#36) | — |
| 2 | ~~`p3-event-timeline`~~ | shipped (see Done, PRs #38–#39) | — |
| 3 | ~~`p3-diff-view`~~ | shipped (see Done, PRs #41–#42) | — |
| 4 | ~~`p3-devices-settings`~~ | shipped (see Done, PRs #44–#45); the effective-config endpoint is deferred | — |
| 4b | ~~`p3-opencode-v2-gate`~~ | shipped (see Done, PR #47): OpenCode 2.x refused with a clear error | — |
| 5 | `p3-transcripts` | slices 1–6 shipped (see Done, PRs #49–#55); slice 7, the OpenCode 1.x mapping, is pending | slice 7 needs a live OpenCode **1.x** shape check (user-owned) |
| 5b | ~~`p5-opencode-v2`~~ | shipped (see Done, PRs #58–#71): OpenCode 2.x adapter on `/api/*` alongside 1.x; archived | — |
| 6 | `p3-native-shell` | the **Wails** desktop shell (user, 2026-10-30): keep the React client and the Node's HTTP/WebSocket API (no Wails bindings for app data, so remote web and mobile share one protocol); one Go binary runs the Node in-process and shows the embedded web build in a native window; absorbs `p2-embed-web` | built and archived (Wails v3.0.0; PR1 `nodeapp`, PR2a shell, PR2b dialogs, PR2c web re-pair guard and CI); the manual window checks were waived by the user; GitHub Actions runs again and the `desktop-windows` job passed on PR #100; tray and approval toasts shipped (`p3-desktop-tray`, PR #100, manual Windows 11 checks passed); icon artwork and the Inno Setup installer done on `p3-followups`; still open: navigation blocking when Wails adds a hook, code signing |
| 7 | `p3-usage` | usage (tokens, cost per session) read from what each provider exposes, read-only; no local estimating (user, 2026-10-30) | built and archived: `GET /api/v1/sessions/{id}/usage` read-through and one muted line in the session header (split in/out/cache, provider-reported cost, "(partial)" when Claude cannot price a model); OpenCode 2.x from the session record, OpenCode 1.x off, Claude from the newest transcript `cost-state` with a deduplicated `message.usage` fallback; open user checks: one live OpenCode cost against its UI (USD unit), concurrent Claude writers |
| 8 | `p3-effective-config` | the deferred effective-config endpoint ships read-only; configuration stays read-only from the client and comes from the env vars of whoever starts the Node (user, 2026-10-30) | built: `GET /api/v1/node/config` returns a fixed allowlist of 7 non-secret fields (a static token only as set/unset, the OpenCode URL reduced to its origin, no file paths), shown in Settings; a sentinel-secret test covers the body and the log |

Decided on 2026-10-30 (user): approval policies (auto-approve or deny rules) go to Phase 6 with
automation and budgets; every decision stays human until then.

Decisions still with the user: transcripts read through the Node or stored in the log.

PR #100 (merged 2026-11-01, all four CI jobs green) landed the `design.md` bento rules (§6–§7, §9,
§12.1, §14.1, §20.1), which unlock the bento overview; the Node's log in a rotating file under local
app data; and `p3-desktop-tray`: close hides to the tray, Quit drains, one fixed-text approvals toast
per ~10 s while the window is not focused, and a click opens the approvals screen. Its three
follow-ups (the notification startup-failure test, the end-to-end no-leak test, the icon artwork)
are done on `p3-followups`.

### Phase 4 — mobile

Attention-and-control client: approvals inbox, prompt, cancel, status. Push
notifications (APNs/FCM) are introduced here, not earlier. Desktop stays before mobile.

`p4-mobile` (SDD, built and verified on 2026-11-01, not pushed). User decisions: a native Expo
app, not a PWA; push through the Expo Push Service, so the Node holds no Apple or Google keys;
delivered as chained PRs on the tracker branch `feat/p4-mobile`, which merges into `main` as one
squash.

- Node (`p4/n1`, `p4/n2a`, `p4/n2a2`, `p4/n2b`): migration 007 stores one Expo push token per
  device credential; `PUT`/`DELETE /api/v1/auth/push-token` (204; the static token gets 403
  `credential_required`; a malformed token gets a 400 that never echoes it); revoking a device
  deletes its token in the same transaction; `Device.push` says whether one is registered, never
  the token. `node/internal/push` holds the Expo client (batches of 100, retry on 429/5xx, fixed
  error text, receipts polled, `DeviceNotRegistered` prunes the token), the desktop's 10 s
  coalescing rules and texts, and a second approval queue beside the embedder's, so a slow desktop
  hook never delays a push. Inert until a phone registers. No environment variable can redirect
  the Expo URL; `TSUKURU_EXPO_ACCESS_TOKEN` is optional and scrubbed.
- App (`mobile/`, `p4/m1a` to `p4/m5`): Expo SDK 58 (React Native 0.88.1, React 19.3.0,
  expo-router), every dependency pinned exactly. Pairing by pasted link; the credential, its id
  and the Node URL in this-device-only secure storage; API types generated from `openapi.yaml`
  with a CI drift check; the event stream with resume on foreground and network return; the
  approvals inbox with Approve/Reject; sessions with live status, prompt and abort; push
  registration, unregistering before sign-out, foreground suppression and a tap that opens the
  inbox. Source scans forbid `console.*`, AsyncStorage, WebView and innerHTML. A `mobile` CI job
  runs on ubuntu (no device builds).
- Verify: the first run failed (a Node test pinned the CI job list and did not expect `mobile`);
  fixed in `p4/m1a` and the later slices rebased onto it. The re-verify passed with warnings:
  every suite green, the Node suite green at every slice boundary, all 47 automatable scenarios
  traced to tests. The SDD ledger needed user-approved resets for three split overruns, the
  generated lockfile and schema, and once after verify.
- Merged as one squash, `6153f53` (PR #102; the slices #103–#115 were grouped by GitHub into a
  native stack, so the tracker was merged with every slice and squashed after its CI passed).
- Product decisions (user, 2026-11-01): A1 the 10 s gap and the desktop texts, A2 every paired
  phone gets the push, and A3 push regardless of desktop focus stay as built. A4 changed to QR
  pairing (`feat/qr-pairing`): an authenticated `POST /api/v1/auth/pairing-code` mints a code on
  demand (scrub-listed before the response; `pair_url` only when `TSUKURU_PUBLIC_URL` is set);
  Settings → Add a phone draws the QR from the module matrix as one SVG path, with a countdown;
  the app's pairing screen scans it with `expo-camera`, and pasting stays. The user approved one
  exception to the "never in the DOM" invariant, recorded in AGENTS.md: the code may appear only
  as that QR image, never as text, an attribute, a log or an error. Checked: a decoder reads the
  drawn path back to the exact pair link, and the live page holds the code in no text or
  attribute. A mint replaces the live code, including the one printed at startup.
- Open, user-owned: the device checks S-PD-13 and S-MA-17 to S-MA-20 (real delivery, foreground suppression, the
  notification deep link, the React Native WebSocket `Origin` over Tailscale, the end-to-end run);
  the Apple Developer account, the EAS project with APNs/FCM v1 credentials, a development build,
  icon and splash assets, Tailscale on the phone.

### Phase 5 — more providers

Claude Code, behind the capability-based `Provider` interface. Codex is omitted for now
(user decision, 2026-10-30); the rest of the plan is unchanged. The `Provider` interface got
its one revision with the Claude Code adapter (capabilities, non-durable recovery). Today the
OpenCode adapter (1.x and 2.x), the Claude Code adapter and the fake exist.

- ~~`p5-claude-code`~~ — shipped and archived (PRs #73–#82, then #83 with slices 9–19 kept as
  separate commits). `TSUKURU_PROVIDER=claude` selects it, with `TSUKURU_CLAUDE_BIN` and
  `TSUKURU_CLAUDE_PERMISSION_MODE` (`default` or `acceptEdits`); the Settings screen labels it
  "Claude". The provider is Windows-only (a Job Object owns the process tree). Supported
  Claude Code: `>= 2.1.310, < 3.0.0`, verified live on 2.1.312 (the user-run live test behind
  `TSUKURU_CLAUDE_LIVE=1` passed on 2026-10-30). Verify: pass with warnings, 0 critical; CI
  green on Linux and Windows. README documents the provider, its auth note and its caveats.
  Follow-ups, all done on `fix/p5-followups`: system transcript entries are skipped instead
  of empty `other` rows; an answer to an ask whose run already ended reopens the turn, which
  its next result ends, or a fixed error and idle after the late wait (default 300 s, the
  idle reap); inside a Claude host (`CLAUDECODE` set) the child environment also drops the
  `CLAUDE_CODE_*` and `CLAUDE_AGENT_SDK_*` host settings, keeping a short list of user
  settings.

### Phase 6 — advanced

Usage and cost analytics, budgets, summaries, approval policies, automation,
notification preferences, orchestration across providers.

## Risks and unverified assumptions

- OpenCode specifics never checked against a live instance: how `/event` is scoped to a
  directory, the unit of `time.updated`, whether the plain TUI serves HTTP, and a real
  second-client approval race (it was only simulated).
- The permission API differs across OpenCode versions; the adapter accepts `>= 1.18.33, < 2.0.0`
  and gates on `/global/health`. OpenCode 2.x dropped the v1 API (verified live on 2.0.29), so
  the Node refuses it until a v2 adapter exists.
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
| `p1-resync-errors` | proposal #791, spec #792, design #793, tasks #794, verify #796 |
| `p0-web-ui` | #1293 (verify #640) |
| `p2-public-origin` | #983 |
| `p2-pairing-codes` | #1005 (verify #1004) |
| `p2-reconnect-nudge` | #1014 (explore #1007, verify #1013) |
| `p3-desktop-shell-layout` | #1023 (explore #1016, verify #1022) |
| `p3-event-timeline` | #1031 (proposal #1024, verify #1029) |
| `p3-devices-settings` | #1085 (explore #1078, verify #1084) |
| `p3-opencode-v2-gate` | #1105 (live check #1093, verify #1104) |
| `p3-transcripts` | not archived yet, slice 7 pending (tasks #1120, verify #1123) |
| `p5-opencode-v2` | #1165 (verify #1164) |
| `p5-claude-code` | #1289 (livecheck #1185, verify #1287) |
| `p3-native-shell` | #1328 (spike #1318, verify #1326); the CI scenario passed on PR #100 |
| `p3-desktop-tray` | #1363 (explore #1350, verify #1358) |
| `p3-usage` | #1348 (explore #1331, verify #1347); two user-owned live checks stay open |
| `p3-effective-config` | direct change, no SDD record (progress #1335) |
| `p4-mobile` | `sdd/p4-mobile/archive-report` (explore #1372, proposal #1373, spec #1374, design #1375, tasks #1376, verify #1394) |
