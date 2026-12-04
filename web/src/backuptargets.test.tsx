import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { BackupTargets } from "./BackupTargets";
import type { BackupTarget } from "./types";

describe("backup targets editor", () => {
  it("adds a target only once it is complete, so no blank entry reaches the settings", async () => {
    const onChange = vi.fn<(v: BackupTarget[]) => void>();
    const user = userEvent.setup({ delay: null });
    render(<BackupTargets initial={[]} onChange={onChange} />);
    await user.click(screen.getByRole("button", { name: "Add backup target" }));
    expect(screen.getByRole("button", { name: "Add target" })).toBeDisabled();
    expect(onChange).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText("Name"), "offsite");
    expect(screen.getByRole("button", { name: "Add target" })).toBeDisabled();
    await user.type(screen.getByLabelText("Bucket"), "backups");
    await user.click(screen.getByRole("button", { name: "Add target" }));
    expect(onChange).toHaveBeenCalledExactlyOnceWith([{ name: "offsite", bucket: "backups" }]);
    expect(screen.getByText("offsite (backups at AWS S3)")).toBeVisible();
  });

  it("drops a discarded draft without a trace", async () => {
    const onChange = vi.fn<(v: BackupTarget[]) => void>();
    const user = userEvent.setup({ delay: null });
    render(<BackupTargets initial={[]} onChange={onChange} />);
    await user.click(screen.getByRole("button", { name: "Add backup target" }));
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(screen.getByText("No backup targets")).toBeVisible();
    expect(onChange).not.toHaveBeenCalled();
  });
});
