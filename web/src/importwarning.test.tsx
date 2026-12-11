import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { fakeServer } from "./fake-server";
import { ImportBox } from "./ManagementRecovery";

describe("restoring from an export", () => {
  it("says that an older export leaves specs closed, then finishes", async () => {
    const warning =
      "This export predates the last key replacement, so 2 stored specs cannot be opened. A newer export is needed.";
    fakeServer({
      "POST /api/appliance/import": { body: { targets: [], keysStored: false, specWarning: warning } },
    });
    const done = vi.fn<() => void>();
    const user = userEvent.setup({ delay: null });
    render(<ImportBox onImported={() => done()} />);

    await user.click(screen.getByRole("button", { name: "Restore export…" }));
    await user.upload(screen.getByLabelText("File"), new File(["x"], "state.age"));
    await user.type(screen.getByLabelText("Passphrase"), "correct horse battery staple");
    await user.click(screen.getByRole("button", { name: "Restore" }));

    await expect(screen.findByText(warning)).resolves.toBeVisible();
    expect(done).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(done).toHaveBeenCalledOnce();
  });
});
