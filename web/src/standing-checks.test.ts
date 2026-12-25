import { describe, expect, it } from "vitest";

import { backupCheck } from "./standing-checks";

describe("the backup check", () => {
  it("keeps an unread Velero in the detail beside a found snapshot", () => {
    const unread = ["Velero could not be read"];
    expect(backupCheck({ found: ["1 h ago"], unread })).toStrictEqual({
      what: "Backup",
      state: "ok",
      text: "1 h ago",
      detail: unread,
    });
  });
});
