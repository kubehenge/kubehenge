import { readFileSync } from "node:fs";

import { describe, expect, it } from "vitest";

const styles = readFileSync(`${process.cwd()}/src/styles.css`, "utf8");

// body is the declarations of the first rule that has this selector.
const body = (selector: string): string => {
  const start = styles.indexOf(`\n${selector} {`);
  return start === -1 ? "" : styles.slice(start, styles.indexOf("}", start));
};

describe("the layout of a wide window", () => {
  it("keeps an option's button near its value", () => {
    expect(body(".option-groups")).toMatch(/max-inline-size: \d+rem/u);
  });

  it("keeps the cluster header's buttons beside the title, so that the facts keep their line", () => {
    expect(styles).toMatch(/@media \(width < 1600px\) \{\s+\.page-actions \{[^}]*max-inline-size/u);
  });

  it("keeps a template's node OS on one line", () => {
    expect(body('.grid.templates td[data-label="Node OS"]')).toContain("white-space: nowrap");
  });
});
