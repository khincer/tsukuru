# AGENTS.md — Tsukuru

Guidance for AI agents working in this repository. For the visual language, tokens and
component rules, see [`design.md`](./design.md).

## What this is

Tsukuru supervises coding agents (Claude Code, OpenCode, Codex). A local **Go Node**
runs the agents, keeps an append-only event log, and exposes an authenticated REST +
WebSocket API. A **React web client** lets a human watch what the agents are doing and
approve the operations that need a decision.

## Layout

- `node/` — Go 1.27 backend (module `tsukuru/node`). `cmd/tsukuru` is a thin entrypoint
  over `nodeapp` (the public Node run loop an embedding app calls); `internal/` holds
  `api`, `commands`, `config`, `events`, `provider`.
- `desktop/` — Windows desktop app (module `tsukuru/desktop`, Wails v3.0.0 pinned, the Node
  linked through `replace ../node`). `internal/shell` holds every decision and imports no
  Wails; `internal/webdist` embeds a gitignored copy of `web/dist`. Wails never enters
  `node/go.mod`.
- `web/` — React 19 + Vite 8 + TypeScript client.
- `mobile/` — Expo SDK 58 (React Native) app, self-contained (own `package.json` and lockfile,
  exact pins). expo-router screens in `src/app`; session, stream, approvals, sessions and push in
  their own `src/` folders. `src/api/schema.d.ts` is generated like the web one. Push is optional:
  it is off without `EAS_PROJECT_ID`.
- `protocol/openapi.yaml` — source of truth for the HTTP contract.
  `web/src/api/schema.d.ts` is generated from it; never hand-edit.
- `.github/workflows/ci.yml` — CI: `go-ubuntu`, `go-windows`, `web`, `desktop-windows`.
- `design.md` — product design system.

## Commands

Node (`workdir: node`):

- build: `go build ./cmd/tsukuru`
- test: `go test -count=1 ./...` (`-race` needs cgo; CI runs it on Linux)
- vet / fmt: `go vet ./...`; `gofmt -l .` must print nothing

Web (`workdir: web`):

- install: `npm ci`
- typecheck: `npm run typecheck`
- test: `npm test` (Vitest + jsdom)
- build: `npm run build`; built-output check: `npm run test:dist`
- after any API change: `npm run gen:types` then `git diff --exit-code -- src/api/schema.d.ts`

Mobile (`workdir: mobile`):

- install: `npm ci`; typecheck: `npm run typecheck`; test: `npm test` (jest-expo, `--ci`)
- after any API change: `npm run gen:types` then `git diff --exit-code -- src/api/schema.d.ts`
- dependencies: `npx expo install --check` must report up to date; keep pins exact (`.npmrc`)
- never launch the app or an EAS build from an agent; push is verified by hand (see
  `mobile/README.md`)

Desktop (`workdir: desktop`, Windows only):

- refresh the embedded client: `./build.ps1 -SkipExe` (`-SkipWeb` reuses an existing
  `web/dist`); `./build.ps1` also builds the exe
- test: `go test -count=1 ./...` with the embedded copy, or `go test -count=1 -tags stubweb ./...`
  without a web build
- vet / fmt: `go vet ./...` (also with `-tags stubweb`); `gofmt -l .` must print nothing;
  `go mod tidy -diff` clean
- build: `$env:CGO_ENABLED='0'; go build -tags production -ldflags "-H windowsgui" ./...`
- never launch the window from an agent; tests use fakes and never show a real dialog

## Conventions

- **Strict TDD**: a failing test first (keep the real failing output), then code, then
  refactor. The shell is Windows PowerShell; use `rg` / `fd` / `bat`, not
  `grep` / `find` / `cat`.
- **All files LF**, never CRLF. Check:
  `rg -l "\r" web node mobile .github --glob "!node_modules" --glob "!dist"` prints nothing.
- **Security invariants — do not weaken:**
  - a credential, a token and a pairing code live only in the `Authorization` header,
    the WS subprotocol and the one-time exchange body (a pairing code also in the
    `POST /auth/pairing-code` response body) — never in a URL after the fragment is
    stripped, a log, the DOM, or an error message. One exception, approved 2026-11-01: a
    pairing code minted on demand by an already-paired device may appear in the DOM only
    as a QR image on the authenticated Settings → Add a phone screen, never as text or an
    attribute value, and is removed when it is used, expires or the screen closes;
  - no `console.*` in non-test `web/src` or `mobile/src` (token-leak surface);
  - no `dangerouslySetInnerHTML` / `innerHTML` — render everything as text (mobile: `Text` only,
    no WebView, no AsyncStorage; the credential lives in expo-secure-store);
  - the API is loopback-only and always token-protected; static assets are public.
- **Mutation checks** on scratch copies only; never `git stash` or `git checkout -- <file>`
  (Windows CRLF).
- **Commits**: conventional commits, no AI attribution. Keep tests and docs with the code
  they cover.
- Work in **small batches with a green boundary**; never leave the tree red.

## Planning artifacts

SDD artifacts live in Engram (artifact store `engram`), keyed `sdd/{change}/…` — e.g.
`sdd/p0-web-ui/tasks`. Do not invent new spec or design text; record deviations instead.
