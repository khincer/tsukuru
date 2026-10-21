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

export function parseDiff(text: string, truncated = false): DiffFile[] {
  if (text.trim() === '') return []
  const files: DiffFile[] = []
  let cur: DiffFile | undefined
  for (const line of text.split('\n')) {
    if (line.startsWith('diff --git ')) {
      cur = newFile()
      const half = line.slice('diff --git '.length)
      const mid = (half.length - 1) / 2
      cur.oldPath = half.slice(2, mid)
      cur.newPath = half.slice(mid + 3)
      files.push(cur)
    }
  }
  return files
}
