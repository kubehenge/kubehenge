import { describe, expect, it } from "vitest";

import access from "../../pkg/assist/access.go?raw";
import actions from "../../pkg/assist/actions.go?raw";
import reverses from "../../pkg/assist/reverses.json";
import { consequenceOf } from "./consequences";
import { buttonWord, delayedWords, headline, started } from "./request-words";
import type { AssistantRequest, Preview } from "./requests-api";

const constants = new Map(
  [...`${actions}${access}`.matchAll(/(?<key>Action\w+)\s*=\s*"(?<name>\w+)"/gu)].map((m) => [
    m.groups?.["key"],
    m.groups?.["name"],
  ]),
);

// Every action that can wait for an approval. A withdrawal never does.
const changing = [
  ...actions.matchAll(/Name: (?:"(?<name>\w+)"|(?<key>Action\w+)), Category: \w+,[^\n]*Effect: (?!Reads)\w+/gu),
]
  .map((m) => m.groups?.["name"] ?? constants.get(m.groups?.["key"]) ?? "")
  .filter((name) => name !== "withdraw_request");

const listed: Partial<Record<string, { change?: string; new: string; button: string }[]>> = reverses;

// What the way back still warns of.
const warns: Partial<Record<string, string>> = { change_credential: "What uses it stops working." };

const request = (action: string, preview: Partial<Preview>): AssistantRequest => ({
  id: "r1",
  assistant: "laptop",
  person: "dev@pve",
  action,
  title: action,
  clusters: ["default/web"],
  state: "done",
  digest: "d1",
  created: new Date().toISOString(),
  preview: { touched: [{ kind: "Machine", name: "web-1" }], ...preview },
});

const waits = (q: AssistantRequest): string[] =>
  q.action === "delete_cluster"
    ? ["Delete now", "Cancel deletion", "Will be deleted in"]
    : [`${buttonWord(q)} now`, "Cancel", "Runs in"];

const back = changing.flatMap((action) =>
  (listed[action] ?? []).map((way) => ({
    action,
    button: way.button,
    preview: { changes: [{ name: way.change ?? "a", new: way.new }] },
  })),
);

const both = [...changing.map((action) => ({ action, preview: {} })), ...back];

describe("a request's words", () => {
  it.each(changing)("name %s and its way back", (action) => {
    expect(Object.keys(reverses)).toContain(action);
    expect(buttonWord(request(action, {}))).not.toBe("Approve");
  });

  it.each(back)("say which way $action goes: $button", ({ action, button, preview }) => {
    const forward = request(action, {});
    const reversed = request(action, preview);
    expect(buttonWord(reversed)).toBe(button);
    expect(buttonWord(reversed)).not.toBe(buttonWord(forward));
    expect(headline(reversed, [])).not.toBe(headline(forward, []));
    expect(consequenceOf(reversed, [])).toBe(warns[action]);
    expect([started(reversed)]).toStrictEqual([false]);
  });

  it.each(both)("say $action waits, not that it deletes", ({ action, preview }) => {
    const q = request(action, preview);
    expect(delayedWords(q)).toStrictEqual(waits(q));
  });

  it("list no action that is not there", () => {
    expect(Object.keys(reverses).toSorted()).toStrictEqual(changing.toSorted());
  });
});
