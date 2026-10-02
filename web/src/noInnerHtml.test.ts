import { expect, it } from 'vitest'

// Everything in src is rendered as text: a CSP with no 'unsafe-inline' cannot save an injected node.
// console.* is on the same list for a different reason: the console IS the log, and a credential that
// reaches it is a credential on disk. The needles are concatenated so this file does not match itself
// (see SELF below).
const NEEDLES = [
  ['dangerously', 'SetInnerHTML'].join(''),
  ['inner', 'HTML'].join(''),
  ['outer', 'HTML'].join(''),
  ['insert', 'AdjacentHTML'].join(''),
  ['document', '.write'].join(''),
  ['con', 'sole', '.'].join(''),
]

const SELF = '/src/noInnerHtml.test.ts'

const files = import.meta.glob('/src/**/*.{ts,tsx}', { query: '?raw', eager: true })

// Vitest's SSR transform hands back the module namespace for an eager ?raw glob, not the string.
function raw(v: unknown): string {
  if (typeof v === 'string') return v
  const d = (v as { default?: unknown } | undefined)?.default
  return typeof d === 'string' ? d : ''
}

it('no HTML injection API and no console call in src', () => {
  const hits: string[] = []
  for (const [path, mod] of Object.entries(files)) {
    if (path === SELF) continue
    const text = raw(mod)
    for (const n of NEEDLES) {
      if (text.includes(n)) hits.push(`${path}: ${n}`)
    }
  }
  expect(hits).toEqual([])
})