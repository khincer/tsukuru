import fs from "node:fs";
import path from "node:path";

export const srcDir = path.resolve(__dirname, "..", "src");

const testFile = /\.test\.[jt]sx?$/;

// Non-test source files under src/ (anything in a __tests__ folder or named *.test.* is a test).
export function sourceFiles(dir = srcDir): string[] {
  return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) return e.name === "__tests__" ? [] : sourceFiles(p);
    return /\.[jt]sx?$/.test(e.name) && !testFile.test(e.name) ? [p] : [];
  });
}

export type Rule = { name: string; re: RegExp };

// Returns "file:line rule" for every offending line; comments are not exempt on purpose.
export function offences(files: string[], rules: Rule[]): string[] {
  return files.flatMap((f) =>
    fs
      .readFileSync(f, "utf8")
      .split("\n")
      .flatMap((line, i) =>
        rules.filter((r) => r.re.test(line)).map((r) => `${path.relative(srcDir, f)}:${i + 1} ${r.name}`),
      ),
  );
}
