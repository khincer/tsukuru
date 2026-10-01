// The CSP the Node serves has no 'unsafe-inline', so anything inline in the built page is dead weight
// (a broken style sheet) or a hole. checkHtml is pure text so it runs anywhere, with no DOM and no
// parser: the built page is machine-generated, so a scan is enough to fail the build.
export function checkHtml(html: string): string[] {
  const v: string[] = []

  for (const m of html.matchAll(/<script\b[^>]*>([\s\S]*?)<\/script\s*>/gi)) {
    if ((m[1] ?? '').trim() !== '') v.push('inline script body')
  }
  if (/<style[\s/>]/i.test(html)) v.push('<style> element')
  if (/\sstyle\s*=/i.test(html)) v.push('style attribute')

  return v
}