import { expect, it } from 'vitest'
import { parseDiff, unquotePath, type DiffFile } from './diff'

// Fixtures are real `git diff` output (core.quotePath on, no colour). Line endings and tabs are written
// as escapes so no literal CR or TAB lives in this file.
const d = (...lines: string[]) => lines.join('\n') + '\n'

// The one entry of a single-file diff.
const one = (text: string): DiffFile => {
  const files = parseDiff(text)
  expect(files).toHaveLength(1)
  return files[0]!
}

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

const A_TS = d(
  'diff --git a/a.ts b/a.ts',
  'index de98044..91ac79b 100644',
  '--- a/a.ts',
  '+++ b/a.ts',
  '@@ -1,3 +1,6 @@ func head()',
  ' a',
  '-b',
  '+B',
  ' c',
  '+d',
  '+e',
  '+f',
)

// Counts
it('classifies lines and counts + and - (3 add, 1 del, 2 context)', () => {
  const f = one(
    d('diff --git a/a.ts b/a.ts', '--- a/a.ts', '+++ b/a.ts', '@@ -1,3 +1,5 @@', ' a', '-b', '+B', ' c', '+d', '+e'),
  )
  expect(f.added).toBe(3)
  expect(f.removed).toBe(1)
  expect(f.hunks).toHaveLength(1)
  expect(f.hunks[0]!.header).toBe('@@ -1,3 +1,5 @@')
  expect(f.hunks[0]!.lines).toEqual([
    { kind: 'context', text: 'a' },
    { kind: 'del', text: 'b' },
    { kind: 'add', text: 'B' },
    { kind: 'context', text: 'c' },
    { kind: 'add', text: 'd' },
    { kind: 'add', text: 'e' },
  ])
})

// Counts equal `git diff --stat` (a.ts | 5 ++++-: 4 insertions, 1 deletion); header text kept verbatim
it('matches git --stat on real output and keeps the hunk header verbatim', () => {
  const f = one(A_TS)
  expect([f.added, f.removed]).toEqual([4, 1])
  expect(f.hunks[0]!.header).toBe('@@ -1,3 +1,6 @@ func head()')
  expect(f.hunks[0]!.lines).toHaveLength(7)
  expect(f.lines).toEqual([{ kind: 'other', text: 'index de98044..91ac79b 100644' }])
})

// No-EOL marker (spec shape: marker after the removed line only)
it('flags the line before "\\ No newline at end of file" and adds no line', () => {
  const f = one(d('diff --git a/x b/x', '--- a/x', '+++ b/x', '@@ -1 +1 @@', '-x', '\\ No newline at end of file', '+x'))
  expect([f.added, f.removed]).toEqual([1, 1])
  expect(f.hunks[0]!.lines).toEqual([
    { kind: 'del', text: 'x', noEol: true },
    { kind: 'add', text: 'x' },
  ])
})

// Real git marks both sides
it('flags both lines on real output with a marker after each', () => {
  const f = one(
    d('diff --git a/nl.txt b/nl.txt', '--- a/nl.txt', '+++ b/nl.txt', '@@ -1 +1 @@', '-x', '\\ No newline at end of file', '+y', '\\ No newline at end of file'),
  )
  expect(f.hunks[0]!.lines).toEqual([
    { kind: 'del', text: 'x', noEol: true },
    { kind: 'add', text: 'y', noEol: true },
  ])
  expect([f.added, f.removed]).toEqual([1, 1])
})

// CRLF kept
it('keeps a trailing CR in the line text', () => {
  const f = one(d('diff --git a/c b/c', '--- a/c', '+++ b/c', '@@ -0,0 +1 @@', '+a\r'))
  expect(f.hunks[0]!.lines).toEqual([{ kind: 'add', text: 'a\r' }])
  expect(f.added).toBe(1)
})

// Content looks like a header
it('does not start a file or a header on content that looks like one inside a hunk', () => {
  const files = parseDiff(
    d('diff --git a/h b/h', '--- a/h', '+++ b/h', '@@ -1,2 +1,2 @@', '-+++ b/y', '+diff --git a/x b/x', ' ctx', 'diff --git a/z b/z', '--- a/z', '+++ b/z', '@@ -1 +1 @@', '-q', '+r'),
  )
  expect(files.map((f) => f.newPath)).toEqual(['h', 'z'])
  expect(files[0]!.hunks[0]!.lines).toEqual([
    { kind: 'del', text: '+++ b/y' },
    { kind: 'add', text: 'diff --git a/x b/x' },
    { kind: 'context', text: 'ctx' },
  ])
  expect([files[0]!.added, files[0]!.removed]).toEqual([1, 1])
})

// Missing count means 1: `@@ -0,0 +1 @@` ends after one line, so the next header is a new file
it('treats an omitted hunk count as 1', () => {
  const files = parseDiff(
    d('diff --git a/n b/n', 'new file mode 100644', '--- /dev/null', '+++ b/n', '@@ -0,0 +1 @@', '+new', 'diff --git a/o b/o', '--- a/o', '+++ b/o', '@@ -1 +1 @@', '-x', '+y'),
  )
  expect(files.map((f) => f.newPath)).toEqual(['n', 'o'])
  expect(files.map((f) => [f.added, f.removed])).toEqual([[1, 0], [1, 1]])
})

// Two hunks, an empty line counts as context
it('keeps several hunks and reads an empty line as context', () => {
  const f = one(d('diff --git a/m b/m', '--- a/m', '+++ b/m', '@@ -1,2 +1,2 @@', '', '-a', '+b', '@@ -9 +9 @@', '-c', '+d'))
  expect(f.hunks.map((h) => h.lines.length)).toEqual([3, 2])
  expect(f.hunks[0]!.lines[0]).toEqual({ kind: 'context', text: '' })
  expect([f.added, f.removed]).toEqual([2, 2])
})

// Cut: only the last entry is partial, and a mid-hunk cut with no final newline does not throw
it('marks only the last entry partial when truncated', () => {
  expect(parseDiff(TWO_FILES, true).map((f) => f.partial)).toEqual([false, true])
  expect(parseDiff(TWO_FILES, false).map((f) => f.partial)).toEqual([false, false])
  expect(parseDiff(TWO_FILES).map((f) => f.partial)).toEqual([false, false])
})

it('survives a diff cut mid-hunk without a final newline', () => {
  const cut = ['diff --git a/a.ts b/a.ts', '--- a/a.ts', '+++ b/a.ts', '@@ -1,4 +1,4 @@', ' a', '-b', '+B'].join('\n')
  expect(cut.endsWith('\n')).toBe(false)
  const f = one(cut)
  expect(f.partial).toBe(false)
  expect(f.hunks[0]!.lines).toEqual([
    { kind: 'context', text: 'a' },
    { kind: 'del', text: 'b' },
    { kind: 'add', text: 'B' },
  ])
  expect(parseDiff(cut, true)[0]!.partial).toBe(true)
})

// Unknown: kept in place, never dropped
it('keeps `index` and an unknown file-level line as other lines', () => {
  const f = one(d('diff --git a/a b/a', 'index abc..def 100644', 'weird line', '--- a/a', '+++ b/a', '@@ -1 +1 @@', '-x', '+y'))
  expect(f.lines).toEqual([
    { kind: 'other', text: 'index abc..def 100644' },
    { kind: 'other', text: 'weird line' },
  ])
  expect([f.added, f.removed]).toEqual([1, 1])
})

it('keeps an unknown line inside an open hunk as an other line of that hunk', () => {
  const f = one(d('diff --git a/a b/a', '--- a/a', '+++ b/a', '@@ -1,2 +1,2 @@', '~weird line', '-x', '+y'))
  expect(f.lines).toEqual([])
  expect(f.hunks[0]!.lines).toEqual([
    { kind: 'other', text: '~weird line' },
    { kind: 'del', text: 'x' },
    { kind: 'add', text: 'y' },
  ])
})

// Prelude (deviation D-a): text before the first `diff --git` becomes one pathless `other` entry
it('keeps text before the first diff header as a pathless other entry', () => {
  const files = parseDiff(d('warning: something', '+<img src=x>', '@@ -1 +1 @@') + TWO_FILES)
  expect(files).toHaveLength(3)
  expect(files[0]).toMatchObject({ oldPath: '', newPath: '', kind: 'other', hunks: [], added: 0, removed: 0, partial: false })
  expect(files[0]!.lines).toEqual([
    { kind: 'other', text: 'warning: something' },
    { kind: 'other', text: '+<img src=x>' },
    { kind: 'other', text: '@@ -1 +1 @@' },
  ])
  expect(files.slice(1).map((f) => f.newPath)).toEqual(['a.ts', 'b.ts'])
})

it('a prelude-only diff is one other entry, partial when truncated', () => {
  const f = parseDiff('not a diff at all', true)
  expect(f).toHaveLength(1)
  expect(f[0]).toMatchObject({ kind: 'other', partial: true, lines: [{ kind: 'other', text: 'not a diff at all' }] })
})

// Conflict after a normal file (spec: `diff --cc` follows its own entry; lines other; counts 0)
it('gives `diff --cc` its own entry with other lines and leaves the previous file alone', () => {
  const cc = d(
    'diff --cc c.ts',
    'index 1111111,2222222..3333333',
    '--- a/c.ts',
    '+++ b/c.ts',
    '@@@ -1,2 -1,2 +1,6 @@@',
    '  a',
    '++<<<<<<< ours',
    ' +x',
    '++=======',
    ' -y',
    '++>>>>>>> theirs',
  )
  const alone = one(A_TS)
  const files = parseDiff(A_TS + cc)
  expect(files).toHaveLength(2)
  expect(files[0]).toEqual(alone)
  const c = files[1]!
  expect(c).toMatchObject({ oldPath: 'c.ts', newPath: 'c.ts', kind: 'modified', hunks: [], added: 0, removed: 0 })
  expect(c.lines.map((l) => l.kind)).toEqual(Array(c.lines.length).fill('other'))
  expect(c.lines.map((l) => l.text)).toEqual([
    'index 1111111,2222222..3333333',
    '--- a/c.ts',
    '+++ b/c.ts',
    '@@@ -1,2 -1,2 +1,6 @@@',
    '  a',
    '++<<<<<<< ours',
    ' +x',
    '++=======',
    ' -y',
    '++>>>>>>> theirs',
  ])
})

it('also starts an entry on `diff --combined` and returns to normal parsing after it', () => {
  const files = parseDiff(d('diff --combined k.ts', '@@@ -1 -1 +1 @@@', '++x') + TWO_FILES)
  expect(files.map((f) => f.newPath)).toEqual(['k.ts', 'a.ts', 'b.ts'])
  expect([files[0]!.added, files[1]!.added]).toEqual([0, 1])
})

// Non-ASCII: git C-quotes the header and ---/+++ paths (core.quotePath), octal bytes are UTF-8
const CAFE = d(
  'diff --git "a/caf\\303\\251.txt" "b/caf\\303\\251.txt"',
  'index a9074c7..b534f5e 100644',
  '--- "a/caf\\303\\251.txt"',
  '+++ "b/caf\\303\\251.txt"',
  '@@ -1 +1 @@',
  '-caf',
  '+caf2',
)

it('decodes C-quoted octal UTF-8 paths from the header and the ---/+++ lines', () => {
  expect(parseDiff(CAFE).map((f) => [f.oldPath, f.newPath])).toEqual([['café.txt', 'café.txt']])
  // the header alone (a mode-only entry has no ---/+++)
  const f = one(d('diff --git "a/caf\\303\\251.txt" "b/caf\\303\\251.txt"', 'old mode 100644', 'new mode 100755'))
  expect([f.oldPath, f.newPath]).toEqual(['café.txt', 'café.txt'])
  // a 3-byte sequence and an unquoted file in the same diff
  const g = parseDiff(d('diff --git "a/\\346\\227\\245.txt" "b/\\346\\227\\245.txt"', 'old mode 100644', 'new mode 100755') + TWO_FILES)
  expect(g.map((x) => x.newPath)).toEqual(['日.txt', 'a.ts', 'b.ts'])
})

it('unquotePath decodes C escapes, leaves unquoted paths alone and never throws', () => {
  expect(unquotePath('plain.ts')).toBe('plain.ts')
  expect(unquotePath('"a\\tb"')).toBe('a\tb')
  expect(unquotePath('"x\\"y"')).toBe('x"y')
  expect(unquotePath('"x\\\\y"')).toBe('x\\y')
  expect(unquotePath('"\\a\\b\\n\\v\\f\\r"')).toBe('\x07\b\n\v\f\r')
  expect(unquotePath('"caf\\303\\251"')).toBe('café')
  expect(unquotePath('"\\346\\227\\245"')).toBe('日')
  expect(unquotePath('"keep é"')).toBe('keep é')
  expect(unquotePath('"')).toBe('"')
})

// Added file
it('reads an added file: --- /dev/null gives kind added and an empty oldPath', () => {
  const f = one(d('diff --git a/nn.txt b/nn.txt', 'new file mode 100644', 'index 0000000..3e75765', '--- /dev/null', '+++ b/nn.txt', '@@ -0,0 +1 @@', '+new'))
  expect(f).toMatchObject({ kind: 'added', oldPath: '', newPath: 'nn.txt', added: 1, removed: 0 })
})

it('reads a deleted file: +++ /dev/null gives kind deleted and an empty newPath', () => {
  const f = one(d('diff --git a/d.txt b/d.txt', 'deleted file mode 100644', 'index abaddc0..0000000', '--- a/d.txt', '+++ /dev/null', '@@ -1 +0,0 @@', '-del'))
  expect(f).toMatchObject({ kind: 'deleted', oldPath: 'd.txt', newPath: '', added: 0, removed: 1 })
})

it('reads an empty new or deleted file that has no ---/+++ lines', () => {
  expect(one(d('diff --git a/e.txt b/e.txt', 'new file mode 100644', 'index 0000000..e69de29'))).toMatchObject({
    kind: 'added',
    oldPath: '',
    newPath: 'e.txt',
  })
  expect(one(d('diff --git a/e.txt b/e.txt', 'deleted file mode 100644', 'index e69de29..0000000'))).toMatchObject({
    kind: 'deleted',
    oldPath: 'e.txt',
    newPath: '',
  })
})

// Path with a space: real git output has one trailing TAB on the ---/+++ lines
const SPACE = d(
  'diff --git a/a b.txt b/a b.txt',
  'index 587be6b..975fbec 100644',
  '--- a/a b.txt\t',
  '+++ b/a b.txt\t',
  '@@ -1 +1 @@',
  '-x',
  '+y',
)

it('strips the trailing TAB git adds to a path with a space and joins the files row', () => {
  const f = one(SPACE)
  expect([f.oldPath, f.newPath]).toEqual(['a b.txt', 'a b.txt'])
  // `git status --porcelain` quotes the same path; both sides are unquoted before the join
  const row = { path: '"a b.txt"', status: 'M' }
  expect(unquotePath(row.path)).toBe(f.newPath)
  expect(f.hunks[0]!.lines).toEqual([
    { kind: 'del', text: 'x' },
    { kind: 'add', text: 'y' },
  ])
})

it('strips exactly one trailing TAB and only from ---/+++ lines', () => {
  const f = one(d('diff --git a/q b/q', '--- a/q\t\t', '+++ b/q\t\t', '@@ -1 +1 @@', '-x', '+y'))
  expect([f.oldPath, f.newPath]).toEqual(['q\t', 'q\t'])
})

it('splits an unquoted header with spaces at the equal halves, even around " b/"', () => {
  expect(one(d('diff --git a/m s.sh b/m s.sh', 'old mode 100644', 'new mode 100755'))).toMatchObject({ oldPath: 'm s.sh', newPath: 'm s.sh' })
  expect(one(d('diff --git a/x b/y b/x b/y', 'old mode 100644', 'new mode 100755'))).toMatchObject({ oldPath: 'x b/y', newPath: 'x b/y' })
})

it('does not guess the paths of a header whose halves differ and carries no other source', () => {
  expect(one(d('diff --git a/one b/two', 'index 1..2 100644'))).toMatchObject({ oldPath: '', newPath: '' })
})
