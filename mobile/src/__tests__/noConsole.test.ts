import { offences, sourceFiles } from "../../test/scan";

// A token or pairing code in a log line leaks; the mobile client never logs (MA-4, S-MA-5).
const rules = [{ name: "console.*", re: /\bconsole\s*\./ }];

describe("no console in non-test source", () => {
  it("scans real files", () => {
    expect(sourceFiles().length).toBeGreaterThan(0);
  });

  it("finds none", () => {
    expect(offences(sourceFiles(), rules)).toEqual([]);
  });
});
