import { expect, it } from 'vitest'
import css from './styles.css?raw'

// jsdom evaluates no @media and no layout, so the collapse is pinned against the stylesheet text
// instead (and against the built CSS in dist.test.ts). The body of a block is found by brace depth.
function block(text: string, open: number): string {
  let depth = 0
  for (let i = text.indexOf('{', open); i < text.length; i++) {
    if (text[i] === '{') depth++
    if (text[i] === '}' && --depth === 0) return text.slice(text.indexOf('{', open) + 1, i)
  }
  return ''
}

const decl = (body: string, selector: string): string => {
  const at = body.indexOf(`${selector} {`)
  return at === -1 ? '' : block(body, at)
}

it('has exactly one @media rule: max-width 48rem', () => {
  expect(css.match(/@media/g)).toHaveLength(1)
  expect(css).toMatch(/@media \(max-width: 48rem\) \{/)
})

it('wide: .shell is a two-column grid with a sidebar and a stacked nav list', () => {
  const wide = css.slice(0, css.indexOf('@media'))
  expect(decl(wide, '.shell')).toMatch(/grid-template-columns:\s*12rem minmax\(0, 1fr\)/)
  // the app fills the window: no centred column with empty margins on a wide screen
  expect(decl(wide, '.shell')).not.toMatch(/max-width/)
  expect(decl(wide, '.nav-list')).toMatch(/flex-direction:\s*column/)
})

it('narrow: the same .shell collapses to one column and .nav-list becomes a row', () => {
  const narrow = block(css, css.indexOf('@media'))
  expect(decl(narrow, '.shell')).toMatch(/grid-template-columns:\s*minmax\(0, 1fr\)/)
  expect(decl(narrow, '.nav-list')).toMatch(/flex-direction:\s*row/)
})

it('session: the prompt box docks at the bottom of the viewport on the canvas, ruled off above, no shadow', () => {
  const wide = css.slice(0, css.indexOf('@media'))
  const dock = decl(wide, '.controls')
  expect(dock).toMatch(/position:\s*sticky/)
  expect(dock).toMatch(/bottom:\s*0/)
  expect(dock).toMatch(/background:\s*var\(--canvas\)/)
  expect(dock).toMatch(/border-top:\s*1px solid var\(--border\)/)
  expect(css).not.toMatch(/box-shadow/)
})

it('session: the header is pinned to the top on the canvas, ruled off below, no shadow', () => {
  const wide = css.slice(0, css.indexOf('@media'))
  const head = decl(wide, '.session-head')
  expect(head).toMatch(/position:\s*sticky/)
  expect(head).toMatch(/top:\s*0/)
  expect(head).toMatch(/background:\s*var\(--canvas\)/)
  expect(head).toMatch(/border-bottom:\s*1px solid var\(--border\)/)
})

it('session: an open Changes sidebar is a right-hand column that scrolls on its own, and covers the screen when narrow', () => {
  const wide = css.slice(0, css.indexOf('@media'))
  expect(decl(wide, '.session-layout[data-changes]')).toMatch(/grid-template-columns:\s*minmax\(0, 1fr\) minmax\(18rem, 36%\)/)
  const panel = decl(wide, '.changes-panel')
  expect(panel).toMatch(/position:\s*sticky/)
  expect(panel).toMatch(/top:\s*0/)
  expect(panel).toMatch(/overflow-y:\s*auto/)
  expect(panel).toMatch(/border-left:\s*1px solid var\(--border\)/)
  const narrow = block(css, css.indexOf('@media'))
  expect(decl(narrow, '.session-layout[data-changes]')).toMatch(/grid-template-columns:\s*minmax\(0, 1fr\)/)
  expect(decl(narrow, '.changes-panel')).toMatch(/position:\s*fixed/)
})

it('bento: the overview grid lets the track place cells, and a wide cell drops its span when one track remains', () => {
  // design.md 6.1: tracks resolve placement, no hand-authored areas; 6.3: the collapse is designed
  expect(css).not.toMatch(/grid-template-areas/)
  const grid = decl(css, '.bento')
  expect(grid).toMatch(/grid-template-columns:\s*repeat\(auto-fit, minmax\(min\(20rem, 100%\), 1fr\)\)/)
  expect(grid).toMatch(/gap:\s*24px/)
  expect(grid).toMatch(/container-type:\s*inline-size/)
  expect(decl(css, '.cell--wide')).toMatch(/grid-column:\s*span 2/)
  const narrow = block(css, css.indexOf('@container'))
  expect(decl(narrow, '.cell--wide')).toMatch(/grid-column:\s*auto/)
})

it('bento: a waiting project asks for two tracks and two rows, and drops both when one track remains', () => {
  const large = decl(css, '.cell--large')
  expect(large).toMatch(/grid-column:\s*span 2/)
  expect(large).toMatch(/grid-row:\s*span 2/)
  const narrow = block(css, css.indexOf('@container'))
  expect(decl(narrow, '.cell--large')).toMatch(/grid-column:\s*auto/)
  expect(decl(narrow, '.cell--large')).toMatch(/grid-row:\s*auto/)
  expect(decl(css, '.cell--full')).toMatch(/grid-column:\s*1 \/ -1/)
})

it('bento: the Add project cell is dashed, on the canvas, never a filled card', () => {
  const add = decl(css, '.cell--add')
  expect(add).toMatch(/border-style:\s*dashed/)
  expect(add).toMatch(/background:\s*transparent/)
})

it('bento: a cell is quiet — border and surface, no shadow — and only waiting approvals earn the accent', () => {
  const cell = decl(css, '.cell')
  expect(cell).toMatch(/border:\s*1px solid var\(--border\)/)
  expect(cell).toMatch(/background:\s*var\(--surface\)/)
  expect(css).not.toMatch(/box-shadow/)
  expect(decl(css, '.cell[data-attention]')).toMatch(/border-color:\s*var\(--accent\)/)
})

it('lanes: a short wait or run keeps a visible minimum width, grown back from its right edge', () => {
  expect(decl(css, '.lane-wait')).toMatch(/min-width:\s*4px/)
  expect(decl(css, '.lane-work')).toMatch(/min-width:\s*3px/)
})

it('chronicle: the time never wraps, and on a phone it keeps a column wide enough for 00:00 PM', () => {
  expect(decl(css, '.chron-time')).toMatch(/white-space:\s*nowrap/)
  const phone = block(css, css.indexOf('@container (max-width: 36rem)'))
  expect(decl(phone, '.chron-row')).toMatch(/grid-template-columns:\s*max-content minmax\(0, 1fr\)/)
})
