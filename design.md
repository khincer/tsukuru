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

The interface should use a strict alignment system.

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

## 7. Surfaces

Avoid excessive card usage.

A surface should exist because it represents a meaningful boundary.

Preferred hierarchy:

```text
Canvas
  └── Section
       └── Content group
            └── Row / item
```

rather than:

```text
Canvas
  └── Card
       └── Card
            └── Card
                 └── Card
```

Use borders, spacing, and typography to establish hierarchy before shadows.

### Shadows

Use very subtle shadows only when elevation is necessary.

The product should feel more like a well-designed notebook or desk than a floating SaaS dashboard.

## 8. Navigation

Navigation should be simple and stable.

Desktop:

```text
┌────────────────────────────────────────────────────┐
│ TSUKURU                                             │
├──────────────┬─────────────────────────────────────┤
│ Projects     │                                     │
│ Agents       │                                     │
│ Approvals    │             Content                 │
│ Activity     │                                     │
│ Usage        │                                     │
│              │                                     │
│ Settings     │                                     │
└──────────────┴─────────────────────────────────────┘
```

Mobile navigation should prioritize:

```text
Projects
Activity
Approvals
Usage
```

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

Then show:

1. active plans
2. agents
3. things requiring attention
4. recent activity
5. git changes
6. usage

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
* create calm dashboards
* make approvals feel deliberate
* treat summaries as first-class content

### Don't

* build a generic SaaS card wall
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
