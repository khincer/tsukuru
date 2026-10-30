# AGENTS.md — Tsukuru

Guidance for AI agents working in this repository. For the visual language, tokens and
component rules, see [`design.md`](./design.md).

## What this is

Tsukuru supervises coding agents (Claude Code, OpenCode, Codex). A local **Go Node**
runs the agents, keeps an append-only event log, and exposes an authenticated REST +
WebSocket API. A **React web client** lets a human watch what the agents are doing and
approve the operations that need a decision.

## Layout

- `node/` — Go 1.27 backend (module `tsukuru/node`). `cmd/tsukuru` is the entrypoint;
  `internal/` holds `api`, `commands`, `config`, `events`, `provider`.
- `web/` — React 19 + Vite 8 + TypeScript client.
- `protocol/openapi.yaml` — source of truth for the HTTP contract.
  `web/src/api/schema.d.ts` is generated from it; never hand-edit.
- `.github/workflows/ci.yml` — CI (Go on ubuntu + windows; a `web` job is planned).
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

## Conventions

- **Strict TDD**: a failing test first (keep the real failing output), then code, then
  refactor. The shell is Windows PowerShell; use `rg` / `fd` / `bat`, not
  `grep` / `find` / `cat`.
- **All files LF**, never CRLF. Check:
  `rg -l "\r" web node .github --glob "!node_modules" --glob "!dist"` prints nothing.
- **Security invariants — do not weaken:**
  - a credential, a token and a pairing code live only in the `Authorization` header,
    the WS subprotocol and the one-time exchange body — never in a URL after the
    fragment is stripped, a log, the DOM, or an error message;
  - no `console.*` in non-test `web/src` (token-leak surface);
  - no `dangerouslySetInnerHTML` / `innerHTML` — render everything as text;
  - the API is loopback-only and always token-protected; static assets are public.
- **Mutation checks** on scratch copies only; never `git stash` or `git checkout -- <file>`
  (Windows CRLF).
- **Commits**: conventional commits, no AI attribution. Keep tests and docs with the code
  they cover.
- Work in **small batches with a green boundary**; never leave the tree red.

## Planning artifacts

SDD artifacts live in Engram (artifact store `engram`), keyed `sdd/{change}/…` — e.g.
`sdd/p0-web-ui/tasks`. Do not invent new spec or design text; record deviations instead.
