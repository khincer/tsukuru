import { expect, it } from 'vitest'
import { parseDiff } from './diff'

// Fixtures are real `git diff` output (core.quotePath on, no colour). Line endings and tabs are written
// as escapes so no literal CR or TAB lives in this file.
const d = (...lines: string[]) => lines.join('\n') + '\n'

const TWO_FILES = d(
  'diff --git a/a.ts b/a.ts',
  'index de98044..91ac79b 100644',
  '--- a/a.ts',
  '+++ b/a.ts',
  '@@ -1 +1 @@',
  '-a',
  '+A',
  'diff --git a/b.ts b/b.ts',
  'index de98044..91ac79b 100644',
  '--- a/b.ts',
  '+++ b/b.ts',
  '@@ -1 +1 @@',
  '-b',
  '+B',
)

// Two files in order
it('returns one entry per file in input order', () => {
  const files = parseDiff(TWO_FILES)
  expect(files.map((f) => [f.oldPath, f.newPath, f.kind])).toEqual([
    ['a.ts', 'a.ts', 'modified'],
    ['b.ts', 'b.ts', 'modified'],
  ])
})

// Empty
it('returns [] for empty and whitespace-only input but not for real text', () => {
  expect(parseDiff('')).toEqual([])
  expect(parseDiff(' \n\t\r\n ')).toEqual([])
  expect(parseDiff(TWO_FILES)).toHaveLength(2)
})
