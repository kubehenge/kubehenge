import { describe, expect, it } from "vitest";

import { duration } from "./ui";

describe("clock text", () => {
  it("reads like a clock at every size", () => {
    expect(duration(45_000)).toBe("45 s");
    expect(duration(125_000)).toBe("2 min 5 s");
    expect(duration(120_000)).toBe("2 min");
    expect(duration((3 * 60 + 4) * 60_000 + 7000)).toBe("3 h 4 min");
    expect(duration(69_603 * 60_000)).toBe("48 d 8 h");
  });
});
