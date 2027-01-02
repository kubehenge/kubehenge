import { describe, expect, it } from "vitest";

import readme from "../../README.md?raw";
import home from "../../website/index.md?raw";
import { adminViews } from "./admin-views";

const docs = import.meta.glob<string>(["../../docs/*.md", "!../../docs/changelog.md"], {
  eager: true,
  query: "?raw",
  import: "default",
});
const pages = Object.entries({ "README.md": readme, "website/index.md": home, ...docs });
const labels = new Set<string>(adminViews.map((v) => v.label));

const found = (pattern: RegExp): { file: string; name: string }[] =>
  pages.flatMap(([file, text]) => [...text.matchAll(pattern)].map((m) => ({ file, name: m.groups?.["page"] ?? m[0] })));

describe("the pages the docs send a reader to", () => {
  it("exist in Administration", () => {
    const named = found(/\*\*Administration > (?<page>[^*]+)\*\*/gu);
    expect(named).not.toStrictEqual([]);
    expect(named.filter(({ name }) => !labels.has(name))).toStrictEqual([]);
  });

  it("are all named the one way, **Administration > Page**", () => {
    expect(
      found(/Administration(?:\*\*)?,\s+(?:\*\*)?[A-Z]|Administration page\b|(?<!\*\*)Administration >/gu),
    ).toStrictEqual([]);
  });
});
