import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { fakeServer, type Route } from "./fake-server";
import { TakeOver } from "./ManagementRecovery";

describe("taking the management cluster over", () => {
  it("takes over on Enter only once the words are typed", async () => {
    const routes: Record<string, Route> = { "POST /api/setup/take-over": { status: 204 } };
    const calls = fakeServer(routes);
    const done = vi.fn<() => void>();
    const user = userEvent.setup({ delay: null });
    render(<TakeOver stale={{ local: 2, cluster: 3 }} onDone={done} />);

    await user.click(screen.getByRole("button", { name: "Take over…" }));
    const dialog = screen.getByRole("dialog", { name: "Take over management" });
    expect(dialog).toHaveTextContent("The cluster is at apply 3 and this state at apply 2.");
    await user.type(screen.getByLabelText("State passphrase"), "correct horse battery staple{Enter}");
    expect(calls.filter((c) => c.key === "POST /api/setup/take-over")).toHaveLength(0);

    await user.type(screen.getByLabelText("Type overwrite to confirm"), "overwrite{Enter}");
    await waitFor(() => expect(done).toHaveBeenCalledWith());
    expect(calls.filter((c) => c.key === "POST /api/setup/take-over").map((c) => c.body)).toStrictEqual([
      { passphrase: "correct horse battery staple" },
    ]);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("shows both releases when they differ", async () => {
    fakeServer({});
    const user = userEvent.setup({ delay: null });
    render(
      <TakeOver
        stale={{ local: 2, cluster: 3, localRelease: "0.2.0", clusterRelease: "0.1.0" }}
        onDone={vi.fn<() => void>()}
      />,
    );
    await user.click(screen.getByRole("button", { name: "Take over…" }));
    expect(screen.getByRole("dialog")).toHaveTextContent(
      "This appliance runs Kubehenge 0.2.0. The cluster was last applied by 0.1.0.",
    );
  });

  it("says why it was refused and stays open", async () => {
    fakeServer({
      "POST /api/setup/take-over": {
        status: 403,
        body: { error: "the passphrase does not open the management cluster's state" },
      },
    });
    const done = vi.fn<() => void>();
    const user = userEvent.setup({ delay: null });
    render(<TakeOver stale={{ local: 0, cluster: 5 }} onDone={done} />);
    await user.click(screen.getByRole("button", { name: "Take over…" }));
    await user.type(screen.getByLabelText("State passphrase"), "not the passphrase of this state");
    await user.type(screen.getByLabelText("Type overwrite to confirm"), "overwrite{Enter}");
    await expect(screen.findByText(/does not open the management cluster's state/u)).resolves.toBeInTheDocument();
    expect(done).not.toHaveBeenCalled();
  });
});
