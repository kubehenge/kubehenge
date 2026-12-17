import { within } from "@testing-library/react";
import axe from "axe-core";
import { expect } from "vitest";

const readable = /[\p{L}\p{N}]/u;

const htmlExcerpt = 200;

// axe's dialog-name skips happy-dom's native dialog, and its button-name takes a symbol such as "×".
function unnamed(container: HTMLElement): string[] {
  const scope = within(container);
  const missing = (role: "dialog" | "button") => {
    const named = new Set(scope.queryAllByRole(role, { name: readable }));
    return scope
      .queryAllByRole(role)
      .filter((element) => !named.has(element))
      .map((element) => `${role} without a readable name: ${element.outerHTML.slice(0, htmlExcerpt)}`);
  };
  return [...missing("dialog"), ...missing("button")];
}

const unavailable: Record<string, string> = {
  "color-contrast-enhanced": "needs AAA, which the interface does not keep to",
};

const rules = Object.fromEntries(axe.getRules().map(({ ruleId }) => [ruleId, { enabled: !(ruleId in unavailable) }]));

export async function expectNoViolations(
  container: HTMLElement,
  where: string,
  parts?: readonly Element[],
): Promise<void> {
  expect(unnamed(container).join("\n"), `unnamed dialogs and buttons on ${where}`).toBe("");
  const result = await axe.run(parts === undefined ? container : [...parts], {
    rules,
    resultTypes: ["violations"],
  });
  const report = result.violations
    .map(
      (v) =>
        `${v.id} (${v.impact ?? "n/a"}): ${v.help}\n${v.nodes.map((n) => `  ${n.html}\n    ${n.failureSummary?.replaceAll("\n", " ") ?? ""}`).join("\n")}`,
    )
    .join("\n");
  expect(report, `axe violations on ${where}`).toBe("");
}
