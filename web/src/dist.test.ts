import { expect, it } from 'vitest'
import { checkHtml } from './test/checkHtml'

// The real built page, read from the web root (outside src) with no build step: the glob resolves
// only if `vite build` already ran, and it is simply empty when dist/index.html is absent.
const dist = import.meta.glob('/dist/index.html', { query: '?raw', eager: true })

// vite/client types an eager ?raw glob as Record<string, string>, but Vitest's SSR transform hands
// back the module namespace, so unwrap `default` when it is there.
function raw(v: unknown): string | undefined {
  if (typeof v === 'string') return v
  const d = (v as { default?: unknown } | undefined)?.default
  return typeof d === 'string' ? d : undefined
}

const html = raw(dist['/dist/index.html'])

// The built stylesheet(s), same rule. The minifier may write the collapse as `@media(max-width:48rem)`
// (esbuild) or `@media (width<=48rem)` (lightningcss), so the check accepts either spelling.
const sheets = Object.values(import.meta.glob('/dist/assets/*.css', { query: '?raw', eager: true })).map(raw)
const built = sheets.join(String.fromCharCode(10))

// A missing build is a skip by default (the unit suite needs no dist) and a failure under --mode
// dist, which is what `npm run test:dist` runs after a build.
const required = import.meta.env.MODE === 'dist'

it.skipIf(!html && !required)('the built index.html carries no inline script or style', () => {
  expect(html, 'dist/index.html is missing: run npm run build first').toBeDefined()
  expect(checkHtml(html ?? '')).toEqual([])
})
it.skipIf(!html && !required)('the built CSS carries the one collapse media rule', () => {
  expect(sheets.length, 'dist/assets has no .css: run npm run build first').toBeGreaterThan(0)
  expect(built).toMatch(/@media\s*\(\s*(max-width\s*:\s*48rem|width\s*<=\s*48rem)\s*\)/)
  expect(built.match(/@media/g)).toHaveLength(1)
})
