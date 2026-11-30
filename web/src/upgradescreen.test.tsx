import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { setUpgradingHandler } from "./api";
import { App } from "./App";
import { ApplianceUpgrades } from "./ApplianceUpgrades";
import { fakeServer, type Route } from "./fake-server";
import type { UpgradeState } from "./types";
import { outcomeOf, UpgradeGate, UpgradeScreen } from "./UpgradeScreen";

const idle = (version: string): UpgradeState => ({ version, state: "idle" });

describe("upgrade screen", () => {
  it("tells how an upgrade ended", () => {
    expect(outcomeOf({ version: "0.1.0", state: "updating" }, "0.1.0")).toBeUndefined();
    expect(outcomeOf(idle("0.2.0"), "0.1.0")).toBe("upgraded");
    expect(outcomeOf({ version: "0.1.0", state: "failed" }, "0.1.0")).toBe("failed");
    expect(outcomeOf(idle("0.1.0"), "0.1.0")).toBe("stopped");
    expect(outcomeOf(idle("0.2.0"), undefined)).toBe("upgraded");
  });

  it("shows the stage and goes to sign-in once the new release answers", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const state: { body: UpgradeState } = {
      body: { version: "0.1.0", state: "updating", to: "0.2.0", step: "Download the release" },
    };
    fakeServer({ "GET /api/upgrade": () => state });
    const leave = vi.fn<() => void>();
    render(<UpgradeScreen from="0.1.0" onLeave={leave} />);
    await expect(screen.findByRole("heading", { name: "Upgrading to 0.2.0" })).resolves.toBeInTheDocument();
    expect(screen.getByText("From 0.1.0 to 0.2.0")).toBeInTheDocument();
    const list = await screen.findByRole("list", { name: "Upgrade steps" });
    expect(within(list).getByText("Download the release").closest("li")).toHaveClass("stage-running");
    expect(within(list).getByText("Read the release index").closest("li")).toHaveClass("stage-done");
    expect(screen.getByText("0:00")).toBeInTheDocument();

    // The interface is down while it restarts, and the screen waits.
    state.body = { version: "0.1.0", state: "updating", to: "0.2.0", step: "Restart the interface" };
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    await waitFor(() => expect(screen.getByText("Restart the interface").closest("li")).toHaveClass("stage-running"));
    expect(leave).not.toHaveBeenCalled();

    state.body = idle("0.2.0");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    await expect(screen.findByRole("heading", { name: "Upgraded to 0.2.0" })).resolves.toBeInTheDocument();
    expect(screen.getByText("Opening sign-in")).toBeInTheDocument();
    expect(leave).not.toHaveBeenCalled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(leave).toHaveBeenCalledOnce();
    vi.useRealTimers();
  });

  it("stays on the failure until the reader signs in", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    fakeServer({
      "GET /api/upgrade": {
        body: {
          version: "0.1.0",
          state: "failed",
          step: "Install",
          rolledBack: true,
          error: "install failed: no space left. The package manager said more",
        },
      },
    });
    const leave = vi.fn<() => void>();
    render(<UpgradeScreen from="0.1.0" to="0.2.0" onLeave={leave} />);
    await expect(screen.findByRole("heading", { name: "Upgrade to 0.2.0 failed" })).resolves.toBeInTheDocument();
    expect(screen.getByText("Rolled back to 0.1.0")).toBeInTheDocument();
    expect(screen.getByText("Install failed: no space left.")).toBeInTheDocument();
    expect(screen.getByText("install failed: no space left. The package manager said more")).toBeInTheDocument();
    expect(screen.getByText("Install").closest("li")).toHaveClass("stage-failed");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(leave).not.toHaveBeenCalled();
    await userEvent
      .setup({ advanceTimers: vi.advanceTimersByTime })
      .click(screen.getByRole("button", { name: "Sign in" }));
    expect(leave).toHaveBeenCalledOnce();
    vi.useRealTimers();
  });

  it("says where it stands when the updater gave up", async () => {
    fakeServer({ "GET /api/upgrade": { body: idle("0.1.0") } });
    render(<UpgradeScreen from="0.1.0" to="0.2.0" onLeave={vi.fn<() => void>()} />);
    await expect(screen.findByRole("heading", { name: "Upgrade to 0.2.0 failed" })).resolves.toBeInTheDocument();
    expect(screen.getByText("Still on 0.1.0")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Sign in" })).toBeInTheDocument();
  });

  it("replaces the app when an upgrade is asked for", async () => {
    const asked = vi.fn<(to: string | undefined, from: string | undefined) => void>();
    setUpgradingHandler(asked);
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": {
        body: {
          version: "0.1.0",
          available: ["0.2.0"],
          settings: { policy: "off", hour: 3, timeZone: "UTC" },
        },
      },
      "POST /api/appliance/upgrades": { status: 202 },
    };
    fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<ApplianceUpgrades />);
    await user.click(await screen.findByRole("button", { name: "Upgrade to 0.2.0" }));
    await user.click(
      within(screen.getByRole("dialog", { name: "Upgrade Kubehenge to 0.2.0" })).getByRole("button", {
        name: "Upgrade",
      }),
    );
    await waitFor(() => expect(asked).toHaveBeenCalledWith("0.2.0", undefined));
  });

  it("drops a tab whose session ended in an upgrade to the screen", async () => {
    fakeServer({
      "GET /api/session": { status: 401, body: { error: "Kubehenge is upgrading. Sign in once it finishes" } },
      "GET /api/upgrade": { body: { version: "0.1.0", state: "updating", to: "0.2.0", step: "Install" } },
    });
    render(
      <UpgradeGate>
        <App />
      </UpgradeGate>,
    );
    await expect(screen.findByRole("heading", { name: "Upgrading to 0.2.0" })).resolves.toBeInTheDocument();
    await expect(screen.findByRole("list", { name: "Upgrade steps" })).resolves.toBeInTheDocument();
  });

  it("shows the sign-in page when no upgrade is under way", async () => {
    fakeServer({
      "GET /api/session": { status: 401, body: { error: "not signed in" } },
      "GET /api/upgrade": { body: idle("0.1.0") },
      "GET /api/realms": { body: [] },
    });
    render(
      <UpgradeGate>
        <App />
      </UpgradeGate>,
    );
    await expect(screen.findByRole("button", { name: /Sign in/u })).resolves.toBeInTheDocument();
  });
});
