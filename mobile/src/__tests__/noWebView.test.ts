import fs from "node:fs";
import path from "node:path";
import { offences, sourceFiles } from "../../test/scan";

// Remote data renders as plain Text; no markup sinks, no web views, and secrets stay out of AsyncStorage (MA-5, S-MA-6, S-MA-3).
const rules = [
  { name: "WebView", re: /WebView/ },
  { name: "dangerouslySetInnerHTML", re: /dangerouslySetInnerHTML/ },
  { name: "innerHTML", re: /\binnerHTML\b/ },
  { name: "AsyncStorage", re: /AsyncStorage/ },
];

describe("no markup sinks in non-test source", () => {
  it("finds none", () => {
    expect(offences(sourceFiles(), rules)).toEqual([]);
  });

  it("declares no web view or async-storage dependency", () => {
    const pkg = JSON.parse(fs.readFileSync(path.resolve(__dirname, "../../package.json"), "utf8"));
    const names = Object.keys({ ...pkg.dependencies, ...pkg.devDependencies });
    expect(names.filter((n) => /webview|async-storage/i.test(n))).toEqual([]);
  });
});
