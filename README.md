# Tsukuru

Tsukuru supervises coding agents. A local Go Node (`node/`) runs the agents, keeps an
append-only event log and exposes an authenticated REST + WebSocket API; the React
client in `web/` lets a human watch what the agents are doing and approve the
operations that need a decision.

## Quickstart

```sh
cd web
npm ci
npm run build

cd ../node
TSUKURU_PROVIDER=fake TSUKURU_WEB_DIR=../web/dist go run ./cmd/tsukuru
```

The Node prints the URL to open, token included:

```
tsukuru: web: serving C:\Users\you\tsukuru\web\dist
tsukuru: open http://127.0.0.1:50067/#token=GxUeVpCMqcntV...
```

Open it, pick `ses_demo`, send a prompt, then Approve the operation it asks for.
`fake` answers without a real agent; drop `TSUKURU_PROVIDER` to drive OpenCode
instead. Node as `web/package.json` `engines` asks (22.22.2+, 24.15+ or 26+), and in
PowerShell set the two variables with `$env:NAME = 'value'` before the command rather
than with the POSIX prefix.

## Dev mode

```sh
cd web  && npm run dev            # http://localhost:5173, /api proxied to 127.0.0.1:7878
cd node && TSUKURU_ALLOWED_ORIGINS=http://localhost:5173 go run ./cmd/tsukuru
```

The proxy carries both the REST calls and the WebSocket, so the Node runs on its own
and needs the dev origin allowlisted: it refuses an Origin that is neither loopback
nor listed, and prints the base URL without a token to paste into the form.

## TSUKURU_WEB_DIR

The directory of the built client. Unset or empty serves no static files, so `/` is
the 404 envelope. When set it must be an existing directory holding a regular
`index.html`; anything else is refused with exit code 2, before the store opens and
before anything binds, with the reason on stderr. A relative path is resolved against
the working directory and printed absolute.

## Generated types

`web/src/api/schema.d.ts` is generated from `protocol/openapi.yaml` and committed.
After a protocol change run `npm run gen:types` in `web/` and commit the result; CI
fails on drift.

## Tests

```sh
cd node && go test -race ./... && go vet ./...   # -race needs cgo: Linux only
cd web  && npm test && npm run typecheck && npm run build && npm run test:dist
```

## Security

- The session token is kept in `sessionStorage`. It leaves the URL fragment once, on
  arrival, and is never written back.
- The URL the Node prints carries `#token=`, so it stays in browser history until you
  clear it. Set `TSUKURU_TOKEN` (`[A-Za-z0-9_-]{32,}`) to paste the token in yourself.
- Static files are public: a browser has to be able to download the client. Every API
  call needs the token in the `Authorization` header, and the WebSocket in a
  subprotocol.

[design.md](design.md) has the visual language; [AGENTS.md](AGENTS.md) has the working
conventions.
