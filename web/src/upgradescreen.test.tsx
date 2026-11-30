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
    await expect(screen.findByText("Upgrading Kubehenge to 0.2.0")).resolves.toBeInTheDocument();
    await expect(screen.findByText("Downloading")).resolves.toBeInTheDocument();
    expect(screen.getByText("0:00")).toBeInTheDocument();

    // The interface is down while it restarts, and the screen waits.
    state.body = { version: "0.1.0", state: "updating", to: "0.2.0", step: "Restart the interface" };
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    await expect(screen.findByText("Restarting")).resolves.toBeInTheDocument();
    expect(leave).not.toHaveBeenCalled();

    state.body = idle("0.2.0");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    await expect(screen.findByText("Upgraded")).resolves.toBeInTheDocument();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(leave).toHaveBeenCalledOnce();
    vi.useRealTimers();
  });

  it("says so when the updater failed or gave up", async () => {
    fakeServer({ "GET /api/upgrade": { body: { version: "0.1.0", state: "failed" } } });
    const { unmount } = render(<UpgradeScreen from="0.1.0" to="0.2.0" onLeave={vi.fn<() => void>()} />);
    await expect(screen.findByText("Upgrade failed")).resolves.toBeInTheDocument();
    unmount();

    fakeServer({ "GET /api/upgrade": { body: idle("0.1.0") } });
    render(<UpgradeScreen from="0.1.0" to="0.2.0" onLeave={vi.fn<() => void>()} />);
    await expect(screen.findByText("Not upgraded")).resolves.toBeInTheDocument();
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
    await expect(screen.findByText("Upgrading Kubehenge to 0.2.0")).resolves.toBeInTheDocument();
    await expect(screen.findByText("Installing")).resolves.toBeInTheDocument();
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
