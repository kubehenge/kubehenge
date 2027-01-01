import { describe, expect, it } from "vitest";

import cases from "../../pkg/appliance/testdata/settingsmerge.json";
import { ApiError, sendAgain } from "./api";
import { rebase } from "./draft";

describe("merging a form with what was saved meanwhile", () => {
  it.each(cases)("$name", ({ opened, typed, saved, merged, clashes }) => {
    expect(rebase<object>(opened, typed, saved)).toStrictEqual({ merged, clashes });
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
