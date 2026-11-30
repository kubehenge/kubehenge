import { readFileSync } from "node:fs";

import { describe, expect, it } from "vitest";

const styles = readFileSync(`${process.cwd()}/src/styles.css`, "utf8");

// body is the declarations of the first rule that has this selector.
const body = (selector: string): string => {
  const start = styles.indexOf(`\n${selector} {`);
  return start === -1 ? "" : styles.slice(start, styles.indexOf("}", start));
};

describe("the layout of a wide window", () => {
  it("keeps a template's node OS on one line", () => {
    expect(body('.grid.templates td[data-label="Node OS"]')).toContain("white-space: nowrap");
  });
});
