import { readFileSync } from "node:fs";

import { describe, expect, it } from "vitest";

const css = readFileSync(`${process.cwd()}/src/styles.css`, "utf8").replaceAll("\r\n", "\n");

const long = (hex: string): string => hex.replace(/^#(?<r>.)(?<g>.)(?<b>.)$/u, "#$<r>$<r>$<g>$<g>$<b>$<b>");

const pair = (name: string): [string, string] => {
  const m = new RegExp(`--${name}: light-dark\\((#[0-9a-f]{3,6}), (#[0-9a-f]{3,6})\\)`, "u").exec(css);
  return [long(m?.[1] ?? ""), long(m?.[2] ?? "")];
};
const luminance = (hex: string): number => {
  const [r = 0, g = 0, b = 0] = [1, 3, 5].map((i) => {
    const v = Number.parseInt(hex.slice(i, i + 2), 16) / 255;
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
};
const ratio = (a: string, b: string): number => {
  const [hi = 0, lo = 0] = [luminance(a), luminance(b)].toSorted((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
};
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  return css.slice(at, css.indexOf("}", at));
};

const minimumBoundary = 3;

describe("accessible styles", () => {
  it("draws the skip link and the reason tip on a colour the theme defines", () => {
    expect(css).not.toContain("var(--panel)");
  });

  it("draws a field's border at 3:1 against what it sits on, in both themes", () => {
    const border = "dim";
    expect(rule("input,\nselect,\ntextarea")).toContain(`border: 1px solid var(--${border})`);
    for (const on of ["input-bg", "bg", "surface"]) {
      expect(ratio(pair(border)[0], pair(on)[0])).toBeGreaterThanOrEqual(minimumBoundary);
      expect(ratio(pair(border)[1], pair(on)[1])).toBeGreaterThanOrEqual(minimumBoundary);
    }
  });

  it("keeps a switch's popover at its own padding", () => {
    const setup = readFileSync(`${process.cwd()}/src/setup.css`, "utf8");
    const indented = [...setup.matchAll(/(?<selector>[^{}]*)\{[^}]*padding-inline-start[^}]*\}/gu)]
      .map((m) => String(m.groups?.["selector"]))
      .filter((s) => s.includes(".switch-row >"));
    expect(indented).not.toHaveLength(0);
    expect(indented.join("\n")).not.toContain(".info-text");
  });

  it("leaves an add-on's cost unfaded", () => {
    expect(css).not.toMatch(/\.addon-cost \{[^}]*opacity/u);
  });

  it("greys the cost of an add-on that is not chosen", () => {
    expect(rule(".addon-cost")).toContain("var(--dim)");
    expect(rule(".addon-card.chosen .addon-cost")).toContain("var(--text)");
  });

  it("gives a fault's title room for the usual length, so the details line up", () => {
    expect(rule(".fault-what > :first-child,\n.silenced-alerts .fault-line > :first-child")).toContain(
      "min-inline-size: 18rem",
    );
  });

  it("leaves an option's value column room in a narrow box", () => {
    expect(css).toContain("inline-size: min(200px, 40cqi);");
  });

  it("scrolls a long list of choices in place", () => {
    expect(rule(".kinds-list")).toContain("max-block-size: 20em");
    expect(rule(".kinds-list")).toContain("overflow-y: auto");
  });

  it("marks a stale glance without fading its text", () => {
    expect(css).not.toMatch(/\.glance-stale \{[^}]*opacity/u);
  });
});
