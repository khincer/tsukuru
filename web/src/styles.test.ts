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
  expect(decl(wide, '.nav-list')).toMatch(/flex-direction:\s*column/)
})

it('narrow: the same .shell collapses to one column and .nav-list becomes a row', () => {
  const narrow = block(css, css.indexOf('@media'))
  expect(decl(narrow, '.shell')).toMatch(/grid-template-columns:\s*minmax\(0, 1fr\)/)
  expect(decl(narrow, '.nav-list')).toMatch(/flex-direction:\s*row/)
})
