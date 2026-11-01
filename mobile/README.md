# Tsukuru mobile

Expo (React Native) client for Tsukuru: approvals inbox, sessions, push. Self-contained: its own
`package.json` and lockfile; Node, web and desktop do not depend on it.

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
- `EAS_PROJECT_ID` (env) feeds `extra.eas.projectId` for push; it is not committed.
