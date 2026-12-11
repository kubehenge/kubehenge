import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { fakeServer } from "./fake-server";
import { setShortcuts } from "./shortcut-setting";

function serve(): void {
  setShortcuts(true);
  window.history.replaceState(null, "", "/");
  fakeServer({
    "GET /api/session": { body: { user: "alice@pve", csrf: "c1" } },
    "GET /api/clusters": { body: [] },
    "GET /api/runs": { body: [] },
    "GET /api/setup": { body: { appliance: true, ready: true, allowed: true } },
    "GET /api/proxmox/nodes": { body: [] },
    "GET /api/fleet/health": { body: [] },
  });
}

describe("the keyboard shortcuts setting", () => {
  it("works with it on: a printable key and Ctrl K", async () => {
    serve();
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const toggle = await screen.findByRole("checkbox", { name: "Keyboard shortcuts" });
    expect(toggle).toBeChecked();
    await screen.findByText("No clusters yet");
    await user.keyboard("?");
    const keys = await screen.findByRole("dialog", { name: "Keyboard shortcuts" });
    await user.click(within(keys).getByRole("button", { name: "Done" }));
    await user.keyboard("{Control>}k{/Control}");
    await screen.findByRole("combobox");
  });

  it("leaves only Ctrl K with it off, and keeps the choice", async () => {
    serve();
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const toggle = await screen.findByRole("checkbox", { name: "Keyboard shortcuts" });
    await screen.findByText("No clusters yet");
    await user.click(toggle);
    expect(localStorage.getItem("kubehenge-shortcuts")).toBe("off");
    // Focus leaves the checkbox, since keys typed in a field are ignored anyway.
    toggle.blur();
    await user.keyboard("?");
    expect(screen.queryByRole("dialog", { name: "Keyboard shortcuts" })).toBeNull();
    await user.keyboard("{Control>}k{/Control}");
    await screen.findByRole("combobox");
  });
});
