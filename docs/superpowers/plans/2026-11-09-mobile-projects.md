# Mobile Projects (slice 7) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Expo app is project-first, like the web client after slice 6: it opens on the projects list (attention first), a project opens on its waiting approvals, its sessions of every provider and a compact repository summary, a new session starts from a project, and the approvals inbox is grouped by project.

**Architecture:** `InboxProvider` keeps owning every snapshot: next to the coalesced sessions and approvals loaders it gets a coalesced `projects` loader (`GET /projects`), read on boot, on a reset log, on Retry, and again whenever a sessions snapshot names a project the app does not hold (a project added on the desktop). Membership is the Node's: a session belongs to the project named by `Session.project`, an approval by `Approval.project` (never `Session.project_id`). The list and the project screen derive counts live from the held sessions, statuses and approvals (`src/projects/model.ts`, ported from `web/src/components/projectModel.ts`), so a stream event moves a row without a refetch. Reads not in the stream (`/projects/{id}/repo`, `/providers`) are fetched by the screen that shows them. Routes (expo-router, all under the paired `(app)` group): `/` projects, `/projects/[id]`, `/projects/[id]/new`, `/sessions/[id]`, `/sessions` (all sessions), `/approvals`, `/settings`.

**Tech Stack:** Expo SDK 58, expo-router 58, React Native 0.88, TypeScript, jest-expo + `@testing-library/react-native` + `expo-router/testing-library`. Types from `mobile/src/api/schema.d.ts` (generated, not edited). No new dependency.

**Spec:** `docs/superpowers/specs/2026-11-02-projects-multi-provider-design.md`, section 4 "UI" and delivery slice 7. Reference: `docs/superpowers/plans/2026-11-09-project-web-ui.md` and its Deviations.

## Global Constraints

- Strict TDD: a failing test first, keep its real failing output, then code. Never leave the tree red; one commit per task.
- Workdir `mobile`: `npm run typecheck`, `npm test`, `npx expo install --check`; `npm run gen:types` then `git diff --exit-code -- src/api/schema.d.ts`. `web/` `npm test` and `node/` `go test -count=1 ./...` stay green.
- All files LF. Conventional commits, no AI attribution. Never push, no PR, no `git stash`, no `git checkout -- <file>`.
- `mobile/` rules (`AGENTS.md`): `Text` only, no WebView, no AsyncStorage, no `console.*`; exact pins; never launch the app or an EAS build.
- Fixed texts for every failure: the Node's message is never shown.

## Review Focus

1. **Membership is the Node's**: `Session.project` and `Approval.project` only; `project_id` is never read. Pinned in Tasks 2, 3 and 4.
2. **Approvals are never hidden**: the inbox groups by `Approval.project`; `null` or a project the app does not hold is "Other folders"; an approval whose session is not loaded still gets its card. Pinned in Task 6.
3. **Starting a session is one action**: one `Idempotency-Key` per Start, Start disabled in flight, fixed text per error code, the new session opens only once the sessions snapshot holds it. Pinned in Task 5.
4. **Attention first**: waiting, then working, then quiet, Node order within. Pinned in Tasks 2 and 3.

---

### Task 1: Client calls and the fake Node

**Files:**
- Modify: `mobile/src/api/client.ts`, `mobile/src/api/client.test.ts`, `mobile/test/fakenode.ts`

**Interfaces:**
- Produces on the client: `projects()`, `providers()`, `repo(id)` (reads, no Idempotency-Key), `createSession(projectId, provider, prompt)` (POST `/projects/{id}/sessions`, Idempotency-Key, 202 body `{session_id}`).
- `fakeNode()` answers `/projects`, `/providers`, `/projects/{id}/repo` and the create call from `world`; `sessionOf` gains `provider` and `project`.

- [ ] Steps: failing test, run (FAIL), implement, run (PASS), commit `feat(mobile): client calls for projects, providers and new sessions`.

### Task 2: Project model

**Files:**
- Create: `mobile/src/projects/model.ts`, `mobile/src/projects/model.test.ts`

**Interfaces:**
- `viewOf`, `projectViews` (attention order), `age`, `subfolder`, `plural`, `providerLabel` — ported from the web.

- [ ] Steps as above. Commit `feat(mobile): derive project views from the held snapshot`.

### Task 3: Projects home and navigation

**Files:**
- Create: `mobile/src/app/(app)/index.tsx`, `mobile/src/app/(app)/settings.tsx`, `mobile/src/__tests__/projects.test.tsx`
- Modify: `mobile/src/approvals/InboxProvider.tsx`, `mobile/src/app/(app)/_layout.tsx`, `mobile/src/app/_layout.tsx`, `mobile/src/__tests__/home.test.tsx`, `mobile/src/__tests__/layout.test.tsx`, `mobile/src/__tests__/sessions.test.tsx`
- Delete: `mobile/src/app/index.tsx`

**Interfaces:**
- Inbox gains `projects`, `projectsLoaded`, `projectsFailed`, `retryProjects`.
- `/`: navigation row (Approvals with its count, Settings), summary "N projects · W waiting · K working" (W and K count projects), one row per project (name, path, provider session counts, "N waiting · M working"), the empty state, loading and Retry; "All sessions" at the end.
- `/settings`: Sign out (moved from the old home).

- [ ] Steps as above. Commit `feat(mobile): the projects list is the home`.

### Task 4: Project screen

**Files:**
- Create: `mobile/src/app/(app)/projects/[id]/index.tsx`, `mobile/src/approvals/useReplies.ts`, `mobile/src/__tests__/project.test.tsx`
- Modify: `mobile/src/app/(app)/approvals.tsx`, `mobile/src/app/(app)/_layout.tsx`

**Interfaces:**
- Header: name, path, "N sessions · W waiting · K working", New session. Waiting approvals (`ApprovalCard` + `useReplies`, extracted from the inbox). Sessions (subfolder, provider, status badge, age; each opens `/sessions/[id]`). Repository (compact: branch and base, ahead/behind, origin, last commit; "Not a Git repository" when `git:false`; a fixed failure text with Retry).

- [ ] Steps as above. Commit `feat(mobile): the project screen`.

### Task 5: New session

**Files:**
- Create: `mobile/src/app/(app)/projects/[id]/new.tsx`, `mobile/src/__tests__/newSession.test.tsx`
- Modify: `mobile/src/app/(app)/_layout.tsx`

**Interfaces:**
- Providers from `GET /providers` as radio buttons (unavailable disabled with their reason); a required prompt; Start sends one `POST /projects/{id}/sessions`; fixed text for `provider_unavailable`, `unknown_project`, `bad_request`, `idempotency_key_reused`, `provider_error` (else network / generic); after 202 the sessions snapshot is re-read and the session opens (replace) once it is listed.

- [ ] Steps as above. Commit `feat(mobile): start a session from a project`.

### Task 6: Approvals grouped by project

**Files:**
- Modify: `mobile/src/app/(app)/approvals.tsx`, `mobile/src/__tests__/approvals.test.tsx`

**Interfaces:**
- One section per held project with a pending approval (project order), then "Other folders"; inside a section one heading per session, then its cards.

- [ ] Steps as above. Commit `feat(mobile): group the approvals inbox by project`.

### Task 7: Docs

**Files:**
- Modify: `mobile/README.md`, this plan (Deviations, checkboxes)

- [ ] Commit `docs(plan): record the mobile projects deviations`.

---

## Deviations

(filled in as the tasks land)

## Out of this slice

Adding, renaming and removing projects, the folder browser and suggestions stay on the desktop and web clients. Node changes.
