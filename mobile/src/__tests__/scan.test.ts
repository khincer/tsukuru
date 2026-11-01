import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { offences } from "../../test/scan";

// Guards the guard: the rules must actually flag offending lines.
it("reports file, line and rule for an offending file", () => {
  const f = path.join(fs.mkdtempSync(path.join(os.tmpdir(), "scan-")), "bad.ts");
  fs.writeFileSync(f, 'const a = 1;\nconsole.log(a);\nel.innerHTML = "x";\n');
  const out = offences([f], [
    { name: "console.*", re: /\bconsole\s*\./ },
    { name: "innerHTML", re: /\binnerHTML\b/ },
  ]);
  expect(out).toEqual([expect.stringMatching(/:2 console\.\*$/), expect.stringMatching(/:3 innerHTML$/)]);
});
