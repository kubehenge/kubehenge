import { describe, expect, it } from "vitest";

import cases from "../../pkg/appliance/testdata/settingsmerge.json";
import { ApiError, sendAgain } from "./api";
import { rebase, rebaseList } from "./draft";

describe("merging a form with what was saved meanwhile", () => {
  it.each(cases)("$name", ({ opened, typed, saved, merged, clashes }) => {
    expect(rebase<object>(opened, typed, saved)).toStrictEqual({ merged, clashes });
  });
});

const p = { name: "p", bucket: "one" };
const q = { name: "q", bucket: "two" };
const edited = { ...p, bucket: "edited" };
const renamed = { ...p, name: "r" };

describe("merging a list entry by entry", () => {
  it.each([
    { name: "add and add", opened: [], typed: [p], saved: [q], merged: [q, p], clashes: [] },
    { name: "untouched empty form, other adds", opened: [], typed: [], saved: [q], merged: [q], clashes: [] },
    { name: "emptied form, other adds", opened: [p], typed: [], saved: [p, q], merged: [q], clashes: [] },
    { name: "same removal", opened: [p, q], typed: [q], saved: [q], merged: [q], clashes: [] },
    { name: "own order kept", opened: [p, q], typed: [q, p], saved: [p, q], merged: [q, p], clashes: [] },
    {
      name: "edit and remove",
      opened: [p],
      typed: [edited],
      saved: [],
      merged: [edited],
      clashes: [{ key: "p", theirs: undefined, change: "removed" }],
    },
    {
      name: "remove and edit",
      opened: [p],
      typed: [],
      saved: [edited],
      merged: [],
      clashes: [{ key: "p", theirs: edited, change: "changed" }],
    },
    {
      name: "rename and edit",
      opened: [p],
      typed: [renamed],
      saved: [edited],
      merged: [renamed],
      clashes: [{ key: "p", theirs: edited, change: "changed" }],
    },
    {
      name: "same name added differently",
      opened: [],
      typed: [p],
      saved: [edited],
      merged: [p],
      clashes: [{ key: "p", theirs: edited, change: "added" }],
    },
  ])("$name", ({ opened, typed, saved, merged, clashes }) => {
    expect(rebaseList({ opened, typed, saved }, (entry) => entry.name)).toStrictEqual({ merged, clashes });
  });
});

describe("sending again", () => {
  it("sends a refused write again, at most three times", async () => {
    let sent = 0;
    const refused = (): Promise<never> => {
      sent++;
      return Promise.reject(new ApiError(412, "changed"));
    };
    await expect(sendAgain(refused)).rejects.toThrow("changed");
    expect(sent).toBe(4);
  });
});
