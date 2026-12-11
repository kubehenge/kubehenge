import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { fakeServer } from "./fake-server";
import { Palette, type Command } from "./Palette";
import { RunProgress } from "./RunPage";
import { RunStages } from "./RunStages";
import { SignIn } from "./SignIn";
import type { RunInfo, Session } from "./types";
import { UpgradeScreen } from "./UpgradeScreen";

describe("sign-in", () => {
  it("puts the focus on the first empty field, flagged invalid, when Sign in finds one", async () => {
    fakeServer({ "GET /api/realms": { body: [{ realm: "pve", type: "pve", default: true }] } });
    const user = userEvent.setup({ delay: null });
    render(<SignIn over={false} onSignedIn={vi.fn<(s: Session) => void>()} />);
    const name = await screen.findByLabelText("User name");
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(name).toHaveFocus());
    expect(name).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("Enter a user name")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Use API token" }));
    const id = await screen.findByLabelText("Token ID");
    await user.click(screen.getByLabelText("Secret"));
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(id).toHaveFocus());
    expect(id).toHaveAttribute("aria-invalid", "true");
  });
});

describe("command palette", () => {
  it("keeps the highlighted option in view as the arrow keys move it", async () => {
    const scroll = vi.fn<(arg: ScrollIntoViewOptions) => void>();
    Element.prototype.scrollIntoView = scroll;
    const commands: Command[] = ["one", "two", "three"].map((id) => ({
      id,
      label: id,
      kind: "Page",
      run: vi.fn<() => void>(),
    }));
    const user = userEvent.setup({ delay: null });
    render(<Palette commands={commands} onClose={vi.fn<() => void>()} />);
    await user.keyboard("{ArrowDown}");
    expect(scroll).toHaveBeenLastCalledWith({ block: "nearest" });
    expect(scroll.mock.contexts.at(-1)).toBe(screen.getByRole("option", { name: /two/u }));
  });
});

describe("progress announcements", () => {
  it("keeps the steps of a run in a polite live region", () => {
    render(<RunStages label="Steps" stages={[{ name: "Accepted", state: "done" }]} />);
    expect(screen.getByRole("list", { name: "Steps" })).toHaveAttribute("aria-live", "polite");
  });

  it("announces the outcome heading of the upgrade screen", async () => {
    fakeServer({ "GET /api/upgrade": { body: { version: "0.1.0", state: "updating", to: "0.2.0" } } });
    render(<UpgradeScreen from="0.1.0" onLeave={vi.fn<() => void>()} />);
    const heading = await screen.findByRole("heading", { name: "Upgrading to 0.2.0" });
    expect(heading).toHaveAttribute("aria-live", "polite");
  });

  it("announces a run's state word, apart from its ticking clock", () => {
    const run: RunInfo = {
      id: "r1",
      kind: "backup",
      what: "Backup",
      state: "running",
      started: new Date().toISOString(),
    };
    render(<RunProgress run={run} />);
    expect(screen.getByRole("status")).toHaveTextContent(/^Running$/u);
  });
});
