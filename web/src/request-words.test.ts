import { describe, expect, it } from "vitest";

import access from "../../pkg/assist/access.go?raw";
import actions from "../../pkg/assist/actions.go?raw";
import reverses from "../../pkg/assist/reverses.json";
import { consequenceOf } from "./consequences";
import { buttonWord, delayedWords, headline, started } from "./request-words";
import type { AssistantRequest, Preview } from "./requests-api";

const constants = new Map([...`${actions}${access}`.matchAll(/(Action\w+)\s*=\s*"(\w+)"/gu)].map((m) => [m[1], m[2]]));

// Every action that can wait for an approval. A withdrawal never does.
const changing = [...actions.matchAll(/Name: (?:"(\w+)"|(Action\w+)), Category: \w+,[^\n]*Effect: (?!Reads)\w+/gu)]
  .map((m) => m[1] ?? constants.get(m[2]) ?? "")
  .filter((name) => name !== "withdraw_request");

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

describe("a request's words", () => {
  it.each(changing)("say which way %s goes", (action) => {
    expect(Object.keys(reverses)).toContain(action);
    const forward = request(action, {});
    expect(buttonWord(forward)).not.toBe("Approve");
    const ways: { change?: string; new: string; button: string }[] = reverses[action as keyof typeof reverses];
    for (const way of ways) {
      const back = request(action, { changes: [{ name: way.change ?? "a", new: way.new }] });
      expect(buttonWord(back)).toBe(way.button);
      expect(buttonWord(back)).not.toBe(buttonWord(forward));
      expect(headline(back, [])).not.toBe(headline(forward, []));
      expect(consequenceOf(back, [])).toBe(action === "change_credential" ? "What uses it stops working." : undefined);
      expect(started(back)).toBe(false);
    }
  });

  it.each(changing)("say %s waits, not that it deletes", (action) => {
    const ways: { change?: string; new: string }[] = reverses[action as keyof typeof reverses] ?? [];
    for (const changes of [[], ...ways.map((w) => [{ name: w.change ?? "a", new: w.new }])]) {
      const q = request(action, { changes });
      expect(delayedWords(q)).toStrictEqual(
        action === "delete_cluster"
          ? ["Delete now", "Cancel deletion", "Deletes itself in"]
          : [`${buttonWord(q)} now`, "Cancel", "Runs in"],
      );
    }
  });

  it("list no action that is not there", () => {
    expect(Object.keys(reverses).toSorted()).toStrictEqual(changing.toSorted());
  });
});
