# Tsukuru mobile

Expo (React Native) client for Tsukuru, Android only: projects, approvals inbox, sessions, push.
Self-contained: its own
`package.json` and lockfile; Node, web and desktop do not depend on it. Adding, renaming and
removing projects and the folder browser stay on the desktop and web clients.

## Pinned versions

Resolved from the npm registry on 2026-11-01 (`expo` dist-tag `latest`), all exact, checked with
`npx expo install --check`:

| Package | Version |
|---|---|
| expo (SDK 58) | 58.0.22 |
| react-native | 0.88.1 |
| react / react-dom | 19.3.0 |
| expo-router | 58.0.29 |
| jest-expo | 58.0.13 |
| typescript | 6.0.3 |

Bump the SDK with `npx expo install expo@<version> --fix`, then re-pin without `^`/`~`
(`.npmrc` sets `save-exact`).

## Commands

- `npm ci` then `npm run typecheck` and `npm test` (jest-expo, `--ci`).
- Source scans (`src/__tests__`) fail on `console.*`, WebView, `innerHTML` and AsyncStorage in `src/`.

## Running it

The app pairs with a Node you already run and reach over HTTPS (see "Remote access over Tailscale"
in the root README). Push needs a development build, not Expo Go: remote push notifications are
not available in Expo Go.

```sh
npm ci
npx expo start                                   # JS only: sessions and approvals, no push
EAS_PROJECT_ID=<id> eas build --profile development --platform android
```

To pair, open **Settings → Add a phone** on the desktop or web client (already paired), then tap
**Scan QR code** in the app and point the camera at it. The Node needs `TSUKURU_PUBLIC_URL`, or the
screen shows no QR code. The camera is asked for only when you tap Scan; if it is refused, paste the
pair link the Node prints (`https://<machine>.<tailnet>.ts.net/#code=...`) instead. Either way the
code is exchanged once and not kept, and a scanned link is never shown. **Sign out** removes the push token, revokes this device
and clears the stored credential.

Push is off, and the app works without it, when there is no `EAS_PROJECT_ID`, on an emulator, or
when notification permission is refused.

## What you set up yourself

- `android.package` in `app.config.ts`: it is not set yet and must be, before the first EAS build.
- An EAS project (`eas init`): its id goes in `EAS_PROJECT_ID`, which feeds
  `extra.eas.projectId` in `app.config.ts`. It is read at build time and not committed.
- Push credentials in EAS: an FCM v1 service account.
- App icon and splash assets: none are committed yet, and an EAS build needs them.
- Tailscale on the phone, signed in to the same tailnet as the Node.
- On the Node: `TSUKURU_PUBLIC_URL` set to the `https://` origin `tailscale serve` prints.
  `TSUKURU_EXPO_ACCESS_TOKEN` is optional and only needed if Expo enhanced push security is on.

## Checks only you can run

CI covers the logic with mocks. These need a real phone:

- S-PD-13: with an EAS dev build and credentials, an approval asked on the Node reaches the
  phone as "An agent is waiting for your approval" within the 10 second gap.
- S-MA-17: app open, approval asked: no banner, the inbox updates. App in the background: the
  banner shows.
- S-MA-18: tapping the notification opens the approvals inbox, from a cold start and from a
  running app.
- S-MA-19: connect over `wss://` from Android. If the Node refuses the upgrade because of
  the Origin header, set `TSUKURU_ALLOWED_ORIGINS` and note the value here.
- S-MA-20: end to end: pair, receive the push, open the inbox, reply, the agent resumes; send a
  prompt and abort; status updates live; revoking the device stops the pushes.
