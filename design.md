# Tsukuru — Design System

## 1. Design Direction

Tsukuru should feel like a **quiet Japanese workspace for modern software development**.

The interface should not look like a typical AI dashboard, crypto terminal, or futuristic control room. The visual language should communicate:

* calm over urgency
* clarity over density
* craftsmanship over decoration
* observation over noise
* precision over visual effects
* warmth without becoming playful
* asymmetry over uniformity

The Japanese influence should be **atmospheric rather than literal**. Avoid relying on obvious cultural symbols, kanji decoration, anime aesthetics, rising suns, samurai imagery, or ornamental patterns.

The strongest references are modern Japanese editorial design, stationery, architecture, industrial design, and the quiet atmosphere found in Haruki Murakami's work: late-night work, solitude, analog objects, empty spaces, subtle tension, and parallel activity happening beneath an ordinary surface.

## 2. Core Principle: Ma

Use **ma — intentional space** — as a primary design principle.

Whitespace is not wasted space. It should separate concepts, establish hierarchy, and give the user room to understand what is happening.

The interface should feel spacious even when displaying a large amount of agent activity.

Prefer:

```text
Large section spacing
Clear groups
Short information blocks
Strong alignment
Few competing controls
```

over:

```text
Dense cards
Constant badges
Multiple simultaneous colors
Decorative charts
Long toolbars
```

## 3. Brand Personality

Tsukuru should feel:

**Quiet** — It does not constantly demand attention.

**Precise** — State, progress, and actions are easy to understand.

**Crafted** — Every component has a reason to exist.

**Human** — The product helps a developer supervise agents without making the developer feel like an operator in a data center.

**Technical** — It should still feel like a serious developer tool.

## 4. Color System

Use a restrained, warm-neutral palette.

### Base

```text
Canvas       #F5F3EE
Surface      #FBFAF7
Surface 2    #EFEEE9
Border       #D8D5CE
Text         #20201E
Muted        #6E6B64
Subtle       #9A968D
```

The default interface should be light and warm rather than pure white.

### Dark Mode

Dark mode should feel like a **quiet room at night**, not a neon developer terminal.

```text
Canvas       #171716
Surface      #1E1E1C
Surface 2    #262623
Border       #353530
Text         #E9E6DE
Muted        #A39F95
Subtle       #77746C
```

### Accent

Use one primary accent sparingly. A muted vermilion / persimmon tone works well as the signature color.

```text
Primary      #B6533C
```

The accent should be reserved for:

* active states
* important actions
* selected navigation
* attention requiring user input

Do not use the accent for every button or status indicator.

### Semantic Colors

Semantic colors should remain restrained.

```text
Success      muted green
Warning      muted ochre
Error        muted rust/red
Info         muted blue-gray
```

Avoid highly saturated semantic colors.

## 5. Typography

Typography should combine a contemporary sans-serif with an optional editorial serif.

### Primary UI Font

Use a clean grotesk / humanist sans-serif for the interface.

Recommended direction:

* Inter
* Geist
* IBM Plex Sans
* Noto Sans

The UI should prioritize readability rather than stylistic Japanese typography.

### Editorial Font

Use a restrained serif for occasional large titles or empty-state copy.

Potential choices:

* Noto Serif
* Source Serif 4
* IBM Plex Serif

Do not use serif typography for dense technical information.

### Scale

```text
Display      40–48px
Page title   28–32px
Section      18–20px
Body         14–16px
Secondary    12–13px
Metadata     11–12px
Code         12–14px
```

Use weight and spacing before adding additional colors.

## 6. Grid and Layout

Desktop is a **bento grid**: a set of regions of genuinely different size, each holding one thing,
laid out on a strict 4px rhythm. The grid compresses travel. It never compresses space.

Recommended base spacing unit:

```text
4px
```

Common values:

```text
4   8   12   16   24   32   48   64
```

Desktop content should normally sit inside a centered container with generous margins.

Avoid making every screen full-width simply because the viewport allows it.

### 6.1 Bento is a flow, not a template

This is the most important rule in the document. A bento layout turns generic the moment its cells
are placed by hand.

**Do not** author `grid-template-areas`. Do not hand-tune each cell's column span per breakpoint. Do
not appoint a permanent "big one on the left".

**Do** let each cell declare how much track it needs from what it holds, and let the track resolve
placement:

```css
.grid { display: grid; gap: 24px; grid-template-columns: repeat(auto-fit, minmax(20rem, 1fr)); }
.cell--wide { grid-column: span 2; }
.cell--tall { grid-row: span 2; }
```

The asymmetry should fall out of the content. A cell holding six sessions is wide because it has six
sessions. A cell holding one number is narrow. If a cell's size is a decision a designer made rather
than something the content implies, the layout is a template wearing a grid.

### 6.2 Asymmetry has to be earned

Every bento screen needs at least one region meaningfully larger than the others, and it must be the
screen's reason for existing. Uniform cells are a card wall with extra steps.

```text
What is the operator here to see?   → that region is the large one
What merely needs to be present?    → those regions are the small ones
```

### 6.3 Collapse is part of the design

A grid that only exists above 1200px is a desktop toy. Every grid has a documented one-column
collapse, and the collapse order is the §20 priority order — not DOM order. Approvals come first,
because on a phone they are the point.

### 6.4 Bento is not everywhere

Bento is a layout for **overviews**: places where several independent facts are true at once and the
operator is scanning rather than reading.

It is wrong wherever one thing outranks the rest:

* the **session screen** — the approval outranks the chronicle, so it does not get a turn in the
  grid. See §12.
* the **chronicle** — an hour of activity is a run of lines, not a set of cells. See §14.
* the **project overview and the home** — when the agents worked and waited is one picture over
  time, so each is a thread of lanes and a chronicle, not a grid of cells. See §9.
* the **token gate** — one field, one column, never a grid.

Refusing bento where it would flatten a decision is what keeps the system honest. A design language
applied everywhere is decoration.

### 6.5 What bento is allowed to replace

Bento replaces the *scroll* between independent facts. It does not replace the space that separates
concepts (§2), the border that marks a boundary, or the row rule that separates items inside a cell.

If a change removes `gap: 24px` in order to fit more on screen, it has confused compression with
density.

## 7. Surfaces

Three tiers. The bento grid makes this hierarchy load-bearing, because a grid will happily give equal
weight to things that are not equally important.

```text
Canvas     the page, warm neutral, no boundary
  └── Region    a meaningful boundary: border + surface, generous padding
       └── Cell    only where a region splits into independent facts
            └── Rule / row / entry    the atoms, separated by rules and space
```

**Regions** are the primary unit. Most screens need one or two, and will not need a cell at all.

**Cells** are born only when a region holds genuinely independent facts that want different weights.
A cell earns its existence by finishing this sentence:

> This is a cell because ______.

If the answer is "there was room", it is not a cell. It is filler.

### 7.1 Cells stay quiet

A cell is a boundary, not a lift. It obeys the same rules as everything else on the page:

* no shadow used as elevation
* the same `--border`, `--surface`, and radius as any other surface
* no per-cell accent
* padding from the 4px rhythm, never a per-card number

Cells that need to be special are regions, not cells.

### 7.2 The decision keeps its own boundary

Exactly one thing on any screen may be visually louder than the grid around it, and it is the thing
that needs a human. On the session screen that is the approval. It gets a border, a surface, and
generous space, and it never becomes one cell among equals. See §12.

### 7.3 One accent, one job

The accent marks the operator's attention — a working agent, an approval waiting. Exactly two things
earn it. Everything else is `--muted` or `--subtle`.

A cell may not bring its own colour.

### Shadows

Use very subtle shadows only when elevation is genuinely necessary, which is almost never.

The product should feel more like a well-designed notebook or desk than a floating SaaS dashboard. A
shadow under every cell is the loudest available way to say "generic dashboard", and it is the one
thing that would undo the rest of this section.

## 8. Navigation

Navigation should be simple and stable.

Desktop:

```text
┌────────────────────────────────────────────────────┐
│ TSUKURU                       live  [⚙] [→]         │
├──────────────┬─────────────────────────────────────┤
│ Projects     │                                     │
│ Approvals    │             Content                 │
│              │                                     │
│              │                                     │
└──────────────┴─────────────────────────────────────┘
```

On desktop, Settings and Sign out sit at the end of the top bar as icon-only controls, after the
connection state: they are reached rarely and need no word beside them. Each one's name is its
accessible name and shows as a tooltip on hover. The primary navigation keeps the two places the
operator works in, Projects and Approvals.

Mobile navigation should prioritize:

```text
Projects
Approvals
Settings
```

Projects are the home and the core of navigation: a project's agents, its approvals, its changes and
the top of its chronicle all live on the project screen (§9). There is no separate Activity tab — a
chronicle without its project answers "what happened" without "where", so each project screen tells
its own chronicle instead (§14.1). Usage returns as a project or session fact, not as a tab. Each
navigation item carries a line icon (§18) beside its word; only the bar's Settings and Sign out are
icons alone.

Settings stays last on mobile too: it is rarely the reason the phone came out, but signing out and
revoking a lost device must never need a desktop.

The approval inbox should always be easy to reach.

## 9. Project-Centric Design

The project is the primary unit of context.

Every important piece of information should answer:

> Which project does this belong to?

A project header should establish context immediately:

```text
CHAMPIONS DRAW

3 agents · 1 waiting · 2 working
```

Then compose the overview as a **thread**: a main column and a narrow rail.

```text
┌──────────────────────────────────────┬──────────────┐
│ WHEN YOUR AGENTS WORKED, LAST 2 HOURS│ WAITING FOR  │
│ Claude  ●  ──────▆▆▆──────│          │ YOU          │
│ Codex   ○  ───│──────                │ the approval │
├──────────────────────────────────────┤──────────────┤
│ CHRONICLE   All · Claude · Codex     │ WORKING TREE │
│ 19:42  Claude asked to run npm test  │ +42 −7       │
│ 19:31  You approved npm install  ✓   │ LAST COMMIT  │
└──────────────────────────────────────┴──────────────┘
```

The large region is the lanes: one row per agent over the last two hours, a thin neutral bar while
it worked, a taller accent bar while it waited on the operator, a tick at each prompt the operator
sent. The operator reads the shape of the afternoon before reading a word. Under it, the chronicle
(§14.1). A lane and a chronicle chip are one filter.

The rail holds what waits on the operator — the one accent-bordered region, and only while something
waits; otherwise one quiet line says nothing is waiting — then the working tree with its files, then
the last commit. Repository facts that are looked up rather than watched stay behind a header button.

On one column the rail's waiting region comes first, then the lanes, the chronicle, the working tree
and the last commit (§20.1).

The home is the same thread one level up. One lane per registered project — the union of its
sessions, waiting projects first, then working ones, then the rest by latest activity — and each lane
opens its project. The chronicle runs across projects, each row naming its project. The rail answers
the first two waiting approvals in place and links the inbox for the rest, then lists the agents
working now and for how long.

## 10. Agent Cards

Agent cards should look more like **status notes** than monitoring widgets.

Example:

```text
Claude Code                         ● Working

Implementing localization

Project: champions_draw
Session: i18n-042

Last action
Updated locale loader

2m ago
```

The current state should be immediately understandable without reading a transcript.

## 11. Status Language

Use restrained indicators.

```text
● Working
○ Idle
◐ Waiting
✓ Completed
× Failed
```

Use animation only for genuinely live processes.

A working agent may have an extremely subtle pulse.

Do not create continuously animated dashboards.

## 12. The Approval Experience

Approvals are the most important interaction from the phone.

The design should feel deliberate and consequential.

Example:

```text
Approval required

Claude Code wants to run:

npm run db:migrate

Project
billing-api

Reason
Apply the migration created in the previous step.

────────────────────────────

Reject                  Approve
```

High-risk operations should provide additional context rather than simply changing the button color.

Show:

* what will happen
* why the agent wants to do it
* affected project
* affected files/environment when available
* risk level

### 12.1 The approval is never a cell

On the session screen the approval is the reason the screen exists. It gets a boundary of its own
and it sits beside the chronicle, not inside the grid with it.

An approval rendered as one cell among equals has already told the operator it is a status update.
It is not a status update; it is the only thing on the page asking for a human.

## 13. Plans

Plans should be visualized as a calm progression rather than a project-management board.

Example:

```text
PLAN
Implement authentication refresh

01  ✓  Token storage
02  ✓  Refresh endpoint
03  →  Middleware
04  ○  Integration tests
05  ○  Documentation
```

A thin vertical line can connect steps.

Avoid Kanban-heavy styling for agent plans.

## 14. Activity / Chronicle

The activity feed should feel like a **chronicle of the project**.

Each entry should be compact and timestamped.

```text
19:42   Codex
        Test suite completed · 42 tests

19:37   Claude
        Updated locale configuration

19:31   OpenCode
        Approval requested
```

Use grouping by time rather than oversized activity cards.

The user should be able to scan an hour of activity quickly.

### 14.1 The chronicle is never bento

Activity is a sequence, not a set of facts. Entries are rows separated by rules, and no amount of
screen width changes that.

The instant an entry becomes a cell, the eye starts looking for the next box instead of reading down.
That is the opposite of scanning an hour of work.

On the project overview the chronicle is told in plain language, one sentence per row: who did what,
and how it ended — "You approved `npm install`  ✓ Delivered". Never an event type, a state chain or a
payload. A command folds into one row, the operator's reply, with its outcome at the end; a busy run
is told once, when it goes idle. The latest rows show, and the earlier ones are one click away.

## 15. Summaries

The summary is more important than the raw transcript.

A summary should answer:

```text
What happened?
What is happening now?
What changed?
What is blocked?
What happens next?
```

Example:

```text
SUMMARY

Claude completed the localization layer and updated 8 files.
The English and Spanish locales are working.
French tests are currently failing because one fallback key is missing.

Next: fix the fallback and rerun the test suite.
```

The raw conversation remains available deeper in the interface.

## 16. Usage Visualization

Usage should look like a **quiet instrument**, not a gaming HUD.

Example:

```text
CLAUDE

5h window

████████████░░░░  74%

3h 42m elapsed
1h 18m estimated remaining

Overall
██████░░░░░░  53%
```

Always distinguish:

* provider-reported usage
* locally observed usage
* estimates

## 17. Charts

Charts should be sparse and analytical.

Preferred:

* thin line charts
* small area charts
* compact bars
* timeline markers

Avoid:

* 3D charts
* gauges
* neon dashboards
* excessive gradients
* decorative graphs

## 18. Icons

Icons should be simple, geometric, and slightly understated.

Recommended style:

* 1.5px–2px strokes
* rounded or slightly softened geometry
* consistent optical size
* monochrome by default

Use icons for recognition, not decoration.

Potential icon inspiration:

* Lucide
* Phosphor

## 19. Motion

Motion should communicate **change of state**, not excitement.

Use:

* 150–250ms transitions
* subtle opacity changes
* small position changes
* gentle status pulses

Avoid:

* bouncing components
* dramatic page transitions
* excessive spring animations
* constant movement

The mobile app should feel almost still when nothing requires attention.

## 20. Mobile Philosophy

The phone is an **observation and intervention device**, not a replacement IDE.

Prioritize:

```text
1. What needs my attention?
2. What are my agents doing?
3. What changed?
4. What is the current plan?
5. How much usage remains?
```

The user should be able to understand their entire agent environment in less than 30 seconds.

### 20.1 Collapse order is the priority order

Every bento grid collapses to one column, and the order it collapses in is this list — not DOM
order. This is why §6.3 treats collapse as part of the layout rather than as a fallback breakpoint.

On the session screen the approval moves above the chronicle on collapse, even though the chronicle
is the longer element and sits first in the DOM. The operator should never scroll to find the thing
that is waiting for them.

The phone app draws the project thread (§9) in that same order as one column: what waits, the lanes,
the chronicle, then the repository.

## 21. Desktop Philosophy

Desktop is where the user investigates.

It can expose:

* full transcripts
* detailed diffs
* event timelines
* plan history
* machine state
* usage details
* provider configuration
* approval policies

Desktop should retain the same visual language as mobile rather than becoming a completely different application.

## 22. CLI Philosophy

The CLI should reflect the visual system through language and hierarchy rather than trying to imitate the graphical interface.

Example:

```text
$ tsukuru project champions_draw status

CHAMPIONS DRAW

Agents
  Claude Code   ● working   localization
  OpenCode      ◐ waiting   approval required
  Codex         ● working   test suite

Plan
  7 / 10 steps

Attention
  1 approval required

Usage
  Claude  74% / 5h window
  Codex   61% / 5h window
```

The CLI should be compact, predictable, and scriptable.

## 23. Japanese / Murakami Atmospheric Inspiration

The Japanese influence should be strongest in **mood**, not decoration.

Useful visual themes:

* late-night workspace
* warm desk light
* paper and ink
* quiet rooms
* rain against a window
* city lights viewed from a distance
* records, notes, and journals
* the feeling that several things are happening simultaneously but quietly

These should inspire imagery, empty states, onboarding, and brand photography—not everyday interface components.

Murakami's influence should remain indirect. The product should feel contemplative and slightly mysterious without becoming a literary-themed application.

## 24. Empty States

Empty states can carry more personality than the normal dashboard.

Example:

```text
Nothing is waiting.

Your agents are working quietly.
```

or:

```text
The project is quiet.

No agents are currently running.
```

Keep these moments sparse and understated.

## 25. Brand Mark

The wordmark should be primarily typographic:

```text
TSUKURU
```

A small symbol may accompany it, but avoid literal Japanese imagery.

A possible symbol direction is an abstract combination of:

* a thread
* a cursor
* a small square
* a path connecting points

The mark should work at favicon/app-icon scale.

## 26. Design Do / Don't

### Do

* use whitespace deliberately
* establish hierarchy through typography
* keep colors muted
* use warm neutrals
* make system state obvious
* prefer borders over heavy shadows
* let cell size fall out of content, never out of a template
* give every bento screen one honestly large region
* make approvals feel deliberate
* treat summaries as first-class content

### Don't

* hand-place cells with `grid-template-areas`
* let cells come out uniform because the grid made them that way
* fill a cell with a number that does not answer a question
* give the approval or the chronicle a turn in the grid
* shadow every cell
* use neon AI aesthetics
* overuse gradients
* animate everything
* cover screens with metrics
* decorate interfaces with random Japanese characters
* use culturally stereotypical imagery
* make every status a bright color

## 27. Design North Star

Tsukuru should feel like opening a carefully designed notebook at the end of the day and seeing exactly what happened while you were away.

The agents do the work.

Tsukuru keeps the thread.
