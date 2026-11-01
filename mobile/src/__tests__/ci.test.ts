import fs from "node:fs";
import path from "node:path";

// S-MA-15: the CI workflow carries a `mobile` job with the agreed steps.
const ci = fs.readFileSync(path.resolve(__dirname, "../../../.github/workflows/ci.yml"), "utf8");
const job = ci.split(/^ {2}(?=\w[\w-]*:)/m).find((s) => s.startsWith("mobile:")) ?? "";

describe("ci mobile job", () => {
  it.each([
    "runs-on: ubuntu-latest",
    "working-directory: mobile",
    "node-version: 24",
    "cache-dependency-path: mobile/package-lock.json",
    "npm ci",
    "npm run gen:types && git diff --exit-code -- src/api/schema.d.ts",
    "npm run typecheck",
    "npm test",
  ])("has %s", (needle) => {
    expect(job).toContain(needle);
  });
});
