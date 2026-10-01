import { describe, expect, it } from 'vitest'
import { checkHtml } from './checkHtml'

// What a real build emits: a module script and a stylesheet link, nothing inline.
const BUILT = [
  '<!doctype html>',
  '<html lang="en">',
  '<head>',
  '<meta charset="UTF-8" />',
  '<title>tsukuru</title>',
  '<script type="module" crossorigin src="/assets/index-abc123.js"></script>',
  '<link rel="stylesheet" crossorigin href="/assets/index-def456.css" />',
  '</head>',
  '<body><div id="root"></div><script type="module" src="/assets/index-abc123.js"></script></body>',
  '</html>',
].join('')

describe('checkHtml', () => {
  it('passes the built html and empty input', () => {
    expect(checkHtml(BUILT)).toEqual([])
    expect(checkHtml('')).toEqual([])
  })

  it('flags an inline script body', () => {
    const v = checkHtml(BUILT.replace('<div id="root">', '<script>window.x=1</script><div id="root">'))
    expect(v).toHaveLength(1)
    expect(v[0]).toContain('inline script')
  })

  it('flags a style element', () => {
    const v = checkHtml(BUILT.replace('<title>', '<style>body{color:red}</style><title>'))
    expect(v).toHaveLength(1)
    expect(v[0]).toContain('<style>')
  })

  it('flags a style attribute', () => {
    const v = checkHtml('<div style="color:red">x</div>')
    expect(v).toEqual([expect.stringContaining('style attribute')])
  })

  it('does not mistake stylesheet links or a data- attribute for the style attribute', () => {
    expect(checkHtml('<link rel="stylesheet" href="/a.css" />')).toEqual([])
    expect(checkHtml('<div data-style="x">y</div>')).toEqual([])
  })

  it('reports every violation once', () => {
    const v = checkHtml('<style>a{}</style><div style="x">y</div><script>1</script>')
    expect(v).toHaveLength(3)
  })

  it('flags an inline body even when the script also has a src (added)', () => {
    expect(checkHtml('<script src="/a.js">1</script>')).toHaveLength(1)
  })
})