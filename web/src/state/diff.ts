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

// Stub until batch 1.4 (C-quoted paths).
export function unquotePath(p: string): string {
  return p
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
      cur.oldPath = cur.newPath = row.slice(combined.length)
      files.push(cur)
      hunk = undefined
      last = undefined
      raw = true
      continue
    }
    if (row.startsWith('diff --git ')) {
      cur = newFile()
      raw = false
      const half = row.slice('diff --git '.length)
      const mid = (half.length - 1) / 2
      cur.oldPath = half.slice(2, mid)
      cur.newPath = half.slice(mid + 3)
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
    } else if (!/^(---|\+\+\+) /.test(row)) {
      cur.lines.push({ kind: 'other', text: row })
    }
  }
  if (truncated && files.length > 0) files[files.length - 1]!.partial = true
  return files
}
