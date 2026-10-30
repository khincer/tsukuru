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

The Node prints the URL to open and a one-time pairing link:

```
tsukuru: web: serving C:\Users\you\tsukuru\web\dist
tsukuru: open http://127.0.0.1:50067/
tsukuru: pair http://127.0.0.1:50067/#code=K7M2Q9XW
```

Open the pair link. The code is single-use: 8 characters from a 30-character
alphabet (no `0`, `O`, `1`, `I`, `L` or `U`), valid for 15 minutes, and dead
after 10 failed exchange attempts. Type `pair` and press Enter at the Node's
terminal to print a fresh pair line at any time. The browser exchanges the code
for a revocable credential it keeps in `localStorage`, so a reload lands straight
back in the app, and **Sign out** in the bar revokes that credential on the Node.
An expired or killed code shows the client's generic `LINK_USED` notice: print a
new pair line and open it. Then pick `ses_demo`, send a prompt, and Approve the
operation it asks for. `fake` answers without a real agent; drop
`TSUKURU_PROVIDER` to drive OpenCode instead. Node as `web/package.json`
`engines` asks (22.22.2+, 24.15+ or 26+), and in PowerShell set the two variables
with `$env:NAME = 'value'` before the command rather than with the POSIX prefix.

Supported OpenCode versions: 1.x >= 1.18.33, < 2.0.0 and 2.x >= 2.0.29, < 3.0.0. Anything
else is refused at startup, and the error names both ranges.

The Claude Code provider is Windows-only for now: the Node owns the agent's whole process
tree with a Windows Job Object, the only implementation, so on any other OS it refuses to
start the agent. The rest of the Node (OpenCode, the API, the store, the web client) is
cross-platform.

To run against OpenCode 2.x, start `opencode serve` with `OPENCODE_SERVER_PASSWORD` set and
give the Node the same value in `TSUKURU_OPENCODE_PASSWORD` (2.x prints no password when the
variable is set). A missing or wrong password is reported as a 401 that names both variables.

## Dev mode

```sh
cd web  && npm run dev            # http://localhost:5173, /api proxied to 127.0.0.1:7878
cd node && TSUKURU_ALLOWED_ORIGINS=http://localhost:5173 go run ./cmd/tsukuru
```

The proxy carries both the REST calls and the WebSocket, so the Node runs on its own
and needs the dev origin allowlisted: it refuses an Origin that is neither loopback
nor listed. The Vite page has no pairing fragment to exchange, so paste the printed
pair link into the prompt.

## Remote access over Tailscale

The Node only ever binds loopback. To reach it from another device on your tailnet,
put `tailscale serve` in front of it: Tailscale terminates HTTPS on the machine's
tailnet name and proxies to the loopback port.

```sh
tailscale serve 7878   # https://<machine>.<tailnet>.ts.net -> http://127.0.0.1:7878
```

In a second terminal, start the Node with that origin:

```sh
cd node
TSUKURU_PUBLIC_URL=https://<machine>.<tailnet>.ts.net TSUKURU_WEB_DIR=../web/dist go run ./cmd/tsukuru
```

```
tsukuru: web: serving C:\Users\you\tsukuru\web\dist
tsukuru: open http://127.0.0.1:7878/
tsukuru: open https://<machine>.<tailnet>.ts.net/
tsukuru: pair https://<machine>.<tailnet>.ts.net/#code=K7M2Q9XW
```

Open the pair link on the other device. The same code rules apply: single-use,
15 minutes, 10 attempts, and `pair` at the Node's terminal prints a fresh link.

- `TSUKURU_PUBLIC_URL` must be exactly the `https://` origin `tailscale serve` prints:
  lowercase, no path, no trailing slash, no `:443`. Anything else exits 2 before the
  Node binds. Unset it to go back to loopback only.
- Serve the port the Node listens on: 7878 unless `TSUKURU_ADDR` says otherwise.
- The tailnet needs MagicDNS and HTTPS certificates; `tailscale serve` offers to turn
  them on the first time.
- Use `serve`, never `funnel`: `funnel` publishes the Node to the whole internet.
- Tailscale proves which device is connecting, not who may use Tsukuru. Every device
  still pairs with a code, and the API never reads Tailscale's identity headers.
- `Ctrl+C` stops the foreground `serve`. If you started it with `--bg`, run
  `tailscale serve reset`.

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
cd node && go test -race ./... && go vet ./...   # -race needs cgo; CI runs it on Linux
cd web  && npm test && npm run typecheck && npm run build && npm run test:dist
```

## Security

- The pairing code is single-use, is stripped from the URL before the app makes any
  request, and afterwards lives only in that one exchange body.
- The credential the exchange returns is kept in `localStorage` and sent in the
  `Authorization` header, with the WebSocket in a subprotocol. Nothing rewrites it
  back into a URL.
- `TSUKURU_TOKEN` (`[A-Za-z0-9_-]{32,}`) is an optional admin break-glass: a static
  token the Node never prints, and which a browser keeps per tab in `sessionStorage`.
- Static files are public: a browser has to be able to download the client. Every API
  call needs the credential in the `Authorization` header, and the WebSocket in a
  subprotocol.

[design.md](design.md) has the visual language; [AGENTS.md](AGENTS.md) has the working
conventions.
