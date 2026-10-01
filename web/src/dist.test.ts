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

// A missing build is a skip by default (the unit suite needs no dist) and a failure under --mode
// dist, which is what `npm run test:dist` runs after a build.
const required = import.meta.env.MODE === 'dist'

it.skipIf(!html && !required)('the built index.html carries no inline script or style', () => {
  expect(html, 'dist/index.html is missing: run npm run build first').toBeDefined()
  expect(checkHtml(html ?? '')).toEqual([])
})