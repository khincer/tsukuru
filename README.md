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
operation it asks for. `fake` answers without a real agent; unset
`TSUKURU_PROVIDER` to run every available provider (Claude Code and OpenCode), or set
it to one name to run only that one. Node as `web/package.json`
`engines` asks (22.22.2+, 24.15+ or 26+), and in PowerShell set the two variables
with `$env:NAME = 'value'` before the command rather than with the POSIX prefix.

Supported OpenCode versions: 1.x >= 1.18.33, < 2.0.0 and 2.x >= 2.0.29, < 3.0.0. Anything
else is refused: OpenCode is then listed unavailable with the reason "unsupported version" in
`GET /api/v1/providers` and the log, and the Node runs without it.

To run against OpenCode 2.x, start `opencode serve` with `OPENCODE_SERVER_PASSWORD` set and
give the Node the same value in `TSUKURU_OPENCODE_PASSWORD` (2.x prints no password when the
variable is set). With a missing or wrong password OpenCode is listed unavailable with the reason
"credential rejected" in `GET /api/v1/providers` and the log: set both variables to the same value.

## Claude Code

The Node drives Claude Code whenever `claude` is among the providers it runs, which it is
by default; `TSUKURU_PROVIDER=claude` runs only Claude Code. The Node drives your
own locally installed, logged-in Claude Code CLI, on your own machine, for your own use:
it starts `claude` itself, one process per active session, and talks to it over its
stream-json protocol. Anthropic does not allow third-party products to offer claude.ai
login. Tsukuru only drives your own locally installed, logged-in CLI and never asks for,
passes or stores a login: it never passes `--bare` (which would skip your login) and never
reads or stores Claude credential files. It only reads the session transcripts under
`<config>/projects/*/*.jsonl`. The client labels the provider "Claude". No legal conclusion
is drawn here; check Anthropic's current terms for your use.

Supported Claude Code versions: `>= 2.1.310, < 3.0.0` (verified on 2.1.312). Anything else
is refused: Claude is then listed unavailable with the reason "unsupported version" in
`GET /api/v1/providers` and the log, and the Node runs without it.

The Claude Code provider is Windows-only for now: the Node owns the agent's whole process
tree with a Windows Job Object, the only implementation, so on any other OS it refuses to
start the agent. The rest of the Node (OpenCode, the API, the store, the web client) is
cross-platform.

| Variable | Meaning |
|---|---|
| `TSUKURU_PROVIDER` | unset runs every available provider (`claude`, `opencode`); set to one name to run only that one; `fake` is the demo. Any other value exits 2. |
| `TSUKURU_CLAUDE_BIN` | The `claude` executable; default is the `claude` found on `PATH`. It must be the native executable: a `.cmd` or `.bat` file, such as npm's `claude.cmd` shim, is refused: Claude is then listed unavailable with the reason "not supported on this system". |
| `TSUKURU_CLAUDE_PERMISSION_MODE` | `default` or `acceptEdits` (unset means `default`, which asks for every decision). Anything else, including `bypassPermissions`, exits 2 before the store opens. Read and validated whenever `claude` is among the providers (the default), so an invalid value exits 2 even if you only use OpenCode; set `TSUKURU_PROVIDER=opencode` to skip Claude. |
| `CLAUDE_CONFIG_DIR` | Where Claude keeps its config and transcripts; default `~/.claude`. |

What to expect:

- Sessions are the ones Claude already has on disk; the Node resumes them with
  `--resume` and cannot start a new one yet.
- Your own allow rules: allow rules were not observed to auto-approve under the stdio permission prompt; every
  tool call that needs a decision appears as an approval. That is what was seen on 2.1.312,
  not a promise about your settings.
- An approval waits until you answer it. It has no timeout, and Claude stays running
  while it waits.
- Pending approvals live only in the Claude process. If the Node restarts they are gone:
  the command that was waiting on one ends `FAILED` and its card is expired.
- Resuming the same session in a terminal while the Node has it open writes into the same
  transcript: both processes append to one file. Avoid doing it at the same time.
- Aborting a turn asks Claude to stop; if it does not, the Node ends the process tree after
  a short grace. The transcript can keep that turn unfinished.
- An idle Claude process is ended after five minutes and started again, with `--resume`,
  by the next prompt.

## Dev mode

```sh
cd web  && npm run dev            # http://localhost:5173, /api proxied to 127.0.0.1:7878
cd node && TSUKURU_ALLOWED_ORIGINS=http://localhost:5173 go run ./cmd/tsukuru
```

The proxy carries both the REST calls and the WebSocket, so the Node runs on its own
and needs the dev origin allowlisted: it refuses an Origin that is neither loopback
nor listed. The Vite page has no pairing fragment to exchange, so paste the printed
pair link into the prompt.

## Desktop app (Windows 11)

`desktop/` is a native window (Wails v3, WebView2) that runs the Node in-process and shows
the embedded web client. It is Windows 11 only for now and needs the Microsoft Edge WebView2
Runtime; without it the app says so in a dialog and exits.

```powershell
cd desktop
pwsh ./build.ps1      # builds web/, copies web/dist into the embedded path, builds tsukuru-desktop.exe
pwsh ./build.ps1 -Installer -Version 0.1.0   # also packages dist/tsukuru-setup.exe
```

The installer needs Inno Setup 6 (`winget install JRSoftware.InnoSetup`). It installs per
user into `%LOCALAPPDATA%\Programs\Tsukuru` with no administrator prompt, adds a Start menu
entry (a desktop shortcut is optional), and appears in Installed apps. While Tsukuru is
running, setup and uninstall stop and ask you to quit it from the tray first, so the Node
drains its agents instead of being killed. Uninstall removes the program and the toast
registration below; your log, marker and database in `%LOCALAPPDATA%\Tsukuru` stay.

- The Node listens on the fixed address `127.0.0.1:7878`. If that port is taken, a dialog
  says so and the app exits.
- One window at a time: starting it again focuses the first one.
- Closing the window hides it to the tray; the Node keeps running and port 7878 stays served.
  Left-click the tray icon, or choose Open, to bring it back (starting the app again does
  the same). Quit in the tray menu drains the Node first (up to 35 seconds for agents to
  stop), then exits. If the tray cannot be created, closing the window drains and exits.
- A Windows toast says "An agent is waiting for your approval" (or "N approvals waiting"),
  at most one per ~10 seconds, and only while the window is not visible and focused. Clicking
  it opens the approvals screen. The text is fixed: no titles, paths or codes. The first time
  the window hides to the tray, one notice says the app is still running there.
- Toasts register per user when the app runs, under `HKCU\Software\Classes\AppUserModelId\Tsukuru`
  (a `CustomActivator` GUID) and `HKCU\Software\Classes\CLSID\{that GUID}\LocalServer32` (the
  exe path). Moving the exe leaves a stale `LocalServer32` until the app runs again from the
  new place. The uninstaller deletes both keys; for a bare exe, delete them by hand. The
  first-hide marker is `%LOCALAPPDATA%\Tsukuru\first-hide`.
- It pairs itself: no code is printed or shown. A login the client already holds is kept.
- The Node's log goes to `%LOCALAPPDATA%\Tsukuru\logs\tsukuru.log`. Past 5 MiB it rotates
  to `tsukuru.log.1`, keeping three old files. It never holds the pairing code or a
  credential. If the file cannot be opened, the app starts anyway with no log.
- It shares the Node's database and lease, so it cannot run next to a plain `tsukuru` Node
  on the same database. The second one shows a dialog and exits.
- **Known gap:** Wails v3.0.0 has no hook to block navigation away from the client on
  Windows. The shell denies every request to Wails' own asset server (so its JS bridge is
  unreachable), and the client renders text only with no outside links. Revisit when Wails
  adds a navigation hook.
- CI builds, tests and packages it on `windows-latest` (the `desktop-windows` job). The
  installer is not code-signed yet, so SmartScreen warns on its first run. The tray
  and toasts passed their manual checks on Windows 11.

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

To add a phone, scan instead of copying the link: on a device that is already paired,
open **Settings → Add a phone**. It mints a fresh code (which replaces the live one) and
shows it only as a QR code, with the minutes left; **Done**, expiry or leaving the screen
removes it. In the Tsukuru app, tap **Scan QR code** on the pairing screen. The QR code
needs `TSUKURU_PUBLIC_URL`: without it the screen says so and shows none, because a phone
cannot reach the loopback address. Pasting the pair link still works.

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

## Mobile app

`mobile/` is an Expo (React Native) app: approvals inbox, sessions, prompts and push
notifications for pending approvals. It pairs with the Node by scanning the QR code under
**Settings → Add a phone** on the web or desktop client, or by pasting the same pair link as the web
client, so the phone must reach the Node over HTTPS (see above). Push needs an EAS development
build, an Apple Developer account and APNs/FCM credentials. Setup, build steps and the checks that
need a real device are in [`mobile/README.md`](./mobile/README.md).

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
  request, and afterwards lives only in that one exchange body. A code minted under
  **Add a phone** travels only in that authenticated response body and is shown only as
  a QR image, never as text.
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
