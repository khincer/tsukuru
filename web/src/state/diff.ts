// Pure parser for the unified diff `git diff` prints (the Changes tab payload). No DOM, no I/O.

export type LineKind = 'context' | 'add' | 'del' | 'other'

/** `text` is the content after the 1-char prefix, verbatim (a trailing `\r` is kept). `other` keeps the whole line. */
export interface DiffLine {
  kind: LineKind
  text: string
  noEol?: true
}

export interface DiffHunk {
  /** The `@@ ... @@` line, verbatim. */
  header: string
  lines: DiffLine[]
}

export interface DiffFile {
  /** '' stands for /dev/null (or no path at all). */
  oldPath: string
  newPath: string
  kind: 'modified' | 'added' | 'deleted' | 'renamed' | 'mode' | 'binary' | 'other'
  oldMode?: string
  newMode?: string
  /** File-level `other` lines (outside any hunk), in place. */
  lines: DiffLine[]
  hunks: DiffHunk[]
  added: number
  removed: number
  partial: boolean
}

const ESCAPES: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, '"': 34, '\\': 92 }
const utf8 = new TextEncoder()

/** Undoes git's C-style quoting (`core.quotePath`): `\ooo` octal bytes are UTF-8. Unquoted input is returned as is. */
export function unquotePath(p: string): string {
  if (p.length < 2 || !p.startsWith('"') || !p.endsWith('"')) return p
  const bytes: number[] = []
  const chars = Array.from(p.slice(1, -1)) // by code point
  for (let i = 0; i < chars.length; i++) {
    const c = chars[i]!
    const octal = c === '\\' ? /^[0-7]{1,3}/.exec(chars.slice(i + 1, i + 4).join('')) : null
    if (octal) {
      bytes.push(parseInt(octal[0], 8) & 0xff)
      i += octal[0].length
    } else if (c === '\\' && ESCAPES[chars[i + 1] ?? ''] !== undefined) {
      bytes.push(ESCAPES[chars[++i]!]!)
    } else {
      bytes.push(...utf8.encode(c))
    }
  }
  return new TextDecoder('utf-8').decode(Uint8Array.from(bytes))
}

// Both paths of a `diff --git` line, or '' for each when they cannot be told apart (the other header
// lines, which run later, then decide).
function headerPaths(rest: string): [string, string] {
  if (rest.startsWith('"')) {
    const m = /^("(?:[^"\\]|\\.)*") ("(?:[^"\\]|\\.)*")$/.exec(rest)
    if (m) return [unquotePath(m[1]!).replace(/^a\//, ''), unquotePath(m[2]!).replace(/^b\//, '')]
  } else if (rest.length % 2 === 1) {
    // `a/P b/P`: the halves are equal, so a space or " b/" inside P is not ambiguous.
    const path = rest.slice(2, 2 + (rest.length - 5) / 2)
    if (rest === `a/${path} b/${path}`) return [path, path]
  }
  return ['', '']
}

// `---`/`+++` value: one trailing TAB (added for paths with a space) is dropped, then unquoted and stripped.
function sidePath(value: string, prefix: 'a/' | 'b/'): string {
  const p = unquotePath(value.replace(/\t$/, ''))
  return p === '/dev/null' ? '' : p.startsWith(prefix) ? p.slice(2) : p
}

// Precedence of the kind a header line can set: binary > renamed > added > deleted > mode > modified.
const RANK: Record<DiffFile['kind'], number> = { other: 0, modified: 0, mode: 1, deleted: 2, added: 3, renamed: 4, binary: 5 }
const upgrade = (f: DiffFile, kind: DiffFile['kind']) => {
  if (RANK[kind] > RANK[f.kind]) f.kind = kind
}

const newFile = (): DiffFile => ({
  oldPath: '',
  newPath: '',
  kind: 'modified',
  lines: [],
  hunks: [],
  added: 0,
  removed: 0,
  partial: false,
})

const HUNK = /^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@/

export function parseDiff(text: string, truncated = false): DiffFile[] {
  if (text.trim() === '') return []
  const rows = text.split('\n')
  if (rows[rows.length - 1] === '') rows.pop()
  const files: DiffFile[] = []
  let cur: DiffFile | undefined
  let hunk: DiffHunk | undefined
  let raw = false // prelude and combined entries: every line is kept as `other`
  let last: DiffLine | undefined // the line a `\ No newline` marker belongs to
  let oldLeft = 0
  let newLeft = 0

  for (const row of rows) {
    if (hunk && (oldLeft > 0 || newLeft > 0)) {
      // Inside a hunk the counts decide: a line that looks like a header is content here.
      const c = row[0]
      if (c === '\\') {
        if (last) last.noEol = true
        continue
      }
      const kind: LineKind = c === '+' ? 'add' : c === '-' ? 'del' : c === ' ' || row === '' ? 'context' : 'other'
      last = { kind, text: kind === 'other' ? row : row.slice(1) }
      hunk.lines.push(last)
      if (kind !== 'add') oldLeft--
      if (kind !== 'del') newLeft--
      if (kind === 'add') cur!.added++
      if (kind === 'del') cur!.removed++
      continue
    }
    const combined = row.startsWith('diff --cc ') ? 'diff --cc ' : row.startsWith('diff --combined ') ? 'diff --combined ' : ''
    if (combined) {
      cur = newFile()
      cur.oldPath = cur.newPath = unquotePath(row.slice(combined.length))
      files.push(cur)
      hunk = undefined
      last = undefined
      raw = true
      continue
    }
    if (row.startsWith('diff --git ')) {
      cur = newFile()
      raw = false
      const [oldPath, newPath] = headerPaths(row.slice('diff --git '.length))
      cur.oldPath = oldPath
      cur.newPath = newPath
      files.push(cur)
      hunk = undefined
      last = undefined
      continue
    }
    if (!cur) {
      cur = newFile()
      cur.kind = 'other'
      files.push(cur)
      raw = true
    }
    if (raw) {
      cur.lines.push({ kind: 'other', text: row })
      continue
    }
    const m = HUNK.exec(row)
    if (m) {
      hunk = { header: row, lines: [] }
      cur.hunks.push(hunk)
      last = undefined
      oldLeft = m[1] === undefined ? 1 : Number(m[1])
      newLeft = m[2] === undefined ? 1 : Number(m[2])
    } else if (row[0] === '\\') {
      if (last) last.noEol = true
    } else if (row.startsWith('--- ')) {
      cur.oldPath = sidePath(row.slice(4), 'a/')
      if (cur.oldPath === '') upgrade(cur, 'added')
    } else if (row.startsWith('+++ ')) {
      cur.newPath = sidePath(row.slice(4), 'b/')
      if (cur.newPath === '') upgrade(cur, 'deleted')
    } else if (row.startsWith('new file mode ')) {
      upgrade(cur, 'added')
      cur.oldPath = ''
    } else if (row.startsWith('deleted file mode ')) {
      upgrade(cur, 'deleted')
      cur.newPath = ''
    } else if (row.startsWith('old mode ')) {
      cur.oldMode = row.slice(9)
    } else if (row.startsWith('new mode ')) {
      cur.newMode = row.slice(9)
    } else if (row.startsWith('rename from ')) {
      cur.oldPath = unquotePath(row.slice(12))
      upgrade(cur, 'renamed')
    } else if (row.startsWith('rename to ')) {
      cur.newPath = unquotePath(row.slice(10))
      upgrade(cur, 'renamed')
    } else if (/^Binary files .* differ$/.test(row)) {
      upgrade(cur, 'binary')
    } else if (!/^(dis)?similarity index /.test(row)) {
      cur.lines.push({ kind: 'other', text: row })
    }
  }
  for (const f of files) {
    if (f.kind === 'modified' && f.hunks.length === 0 && f.oldMode && f.newMode) f.kind = 'mode'
  }
  if (truncated && files.length > 0) files[files.length - 1]!.partial = true
  return files
}
