import { parseLink } from "./parseLink";

describe("parseLink", () => {
  it.each([
    ["https://host.ts.net/#code=ABC1", "https://host.ts.net", "ABC1"],
    ["  https://host.ts.net:8443/#code=ab-12-CD  ", "https://host.ts.net:8443", "ab-12-CD"],
    ["https://host.ts.net#code=ABC1", "https://host.ts.net", "ABC1"],
    ["https://host.ts.net/?x=1#code=ABC1", "https://host.ts.net", "ABC1"],
  ])("extracts the base and the code from %s", (link, base, code) => {
    expect(parseLink(link)).toEqual({ ok: true, base, code });
  });

  it.each([
    ["http://host.ts.net/#code=ABC1", "not_https"],
    ["HTTP://host.ts.net/#code=ABC1", "not_https"],
    ["https://host.ts.net/", "no_code"],
    ["https://host.ts.net/#code=", "no_code"],
    ["https://host.ts.net/#code=AB", "no_code"],
    ["https://host.ts.net/#code=ABC1&x=1", "no_code"],
    ["https://user@host.ts.net/#code=ABC1", "invalid"],
    ["https:///#code=ABC1", "invalid"],
    ["not a link", "invalid"],
    ["", "invalid"],
  ])("rejects %j as %s", (link, reason) => {
    expect(parseLink(link)).toEqual({ ok: false, reason });
  });

  it("never echoes the input in the result", () => {
    const secret = "SENTINEL-CODE-9";
    expect(JSON.stringify(parseLink(`http://h/#code=${secret}`))).not.toContain(secret);
    expect(JSON.stringify(parseLink(`ftp://h/#code=${secret}`))).not.toContain(secret);
  });
});
