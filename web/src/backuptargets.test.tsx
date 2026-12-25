import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { BackupTargets, targetProblems } from "./BackupTargets";
import type { BackupTarget } from "./types";

describe("backup targets editor", () => {
  it("adds a target only once it is complete, so no blank entry reaches the settings", async () => {
    const onChange = vi.fn<(v: BackupTarget[]) => void>();
    const user = userEvent.setup({ delay: null });
    render(<BackupTargets initial={[]} onChange={onChange} />);
    await user.click(screen.getByRole("button", { name: "Add backup target" }));
    expect(screen.getByRole("button", { name: "Add target" })).toHaveAttribute("aria-disabled", "true");
    expect(onChange).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText("Name"), "offsite");
    expect(screen.getByRole("button", { name: "Add target" })).toHaveAttribute("aria-disabled", "true");
    await user.type(screen.getByLabelText("Bucket"), "backups");
    await user.click(screen.getByRole("button", { name: "Add target" }));
    expect(onChange).toHaveBeenCalledExactlyOnceWith([{ name: "offsite", bucket: "backups" }]);
    expect(screen.getByText("offsite: backups at AWS S3")).toBeVisible();
  });

  it("refuses the endpoints and prefixes the chart's schema refuses", () => {
    const t = { name: "s", bucket: "backups" };
    const problems = (x: Partial<BackupTarget>): string[] => targetProblems([{ ...t, ...x }]);
    expect(problems({ endpoint: "https://s3.example.org/a b", prefix: "site/a" })).toStrictEqual([]);
    for (const endpoint of [
      "HTTPS://h.example",
      "https://h.example?",
      "https://h.example#",
      `https://h.example/${"a".repeat(2048)}`,
    ]) {
      expect(problems({ endpoint })).toHaveLength(1);
    }
    for (const prefix of [".hidden", "a/../b", "a/.b"]) {
      expect(problems({ prefix })).toHaveLength(1);
    }
  });

  it("drops a discarded draft without a trace", async () => {
    const onChange = vi.fn<(v: BackupTarget[]) => void>();
    const user = userEvent.setup({ delay: null });
    render(<BackupTargets initial={[]} onChange={onChange} />);
    await user.click(screen.getByRole("button", { name: "Add backup target" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByText("No backup targets")).toBeVisible();
    expect(onChange).not.toHaveBeenCalled();
  });
});
