import { readFileSync } from "node:fs";

import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { docsLink, settingsDocs } from "./docs";
import { Dialog } from "./ui";

// slug writes a heading as the documentation's anchors do: GitHub's.
const slug = (heading: string): string =>
  heading
    .toLowerCase()
    .replaceAll(/[^\p{L}\p{N} -]/gu, "")
    .replaceAll(" ", "-");

const headings = new Set(
  readFileSync(`${process.cwd()}/../docs/clusters.md`, "utf8")
    .split("\n")
    .filter((l) => /^#{2,6} /u.test(l))
    .map((l) => slug(l.replace(/^#+ /u, ""))),
);

describe("the documentation links of the Options dialogs", () => {
  it("point at headings the documentation has", () => {
    for (const section of Object.values(settingsDocs)) {
      expect([...headings]).toContain(section);
    }
  });

  it("show in a dialog that has a section", () => {
    render(
      <Dialog title="Edit pod security" onClose={vi.fn<() => void>()} actions={null}>
        body
      </Dialog>,
    );
    expect(screen.getByRole("link", { name: "Docs" })).toHaveAttribute("href", docsLink("Edit pod security"));
  });

  it("stay out of a dialog that has none", () => {
    render(
      <Dialog title="Delete web" onClose={vi.fn<() => void>()} actions={null}>
        body
      </Dialog>,
    );
    expect(screen.queryByRole("link", { name: "Docs" })).not.toBeInTheDocument();
  });
});
