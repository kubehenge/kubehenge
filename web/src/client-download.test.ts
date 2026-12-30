import { describe, expect, it } from "vitest";

import workflow from "../../.github/workflows/release.yml?raw";
import makefile from "../../Makefile?raw";
import { cliFile, releaseAddress } from "./client-download";

describe("the command line's download", () => {
  it("names the files the release builds", () => {
    expect(makefile).toContain(`name=${cliFile("$(VERSION)", `$\${os}_$\${p#*/}`)}; dir=dist/client/$$name`);
    expect(makefile).toContain(`../../${cliFile("$(VERSION)", "all.mcpb")} `);
  });

  it("names the release the workflow publishes them on", () => {
    expect(workflow).toContain(`"dist/${cliFile(`\${VERSION}`, "")}"*`);
    expect(workflow).toContain('gh release create "$GITHUB_REF_NAME"');
    expect(makefile).toContain(`--url ${releaseAddress("$(VERSION)").replace("/tag/", "/download/")}/`);
  });
});
