import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { ApplianceUpgrades, SetupUpgrades } from "./ApplianceUpgrades";
import { fakeServer, type Answer, type Route } from "./fake-server";

const upgrades = (settings: unknown): Answer => ({
  body: { version: "0.1.0", available: ["0.1.4", "0.2.0"], settings },
});

describe("appliance upgrades", () => {
  it("upgrades to the newest release and sets the automatic policy", async () => {
    const browser = new Intl.DateTimeFormat().resolvedOptions().timeZone;
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": upgrades({ policy: "off", hour: 3, timeZone: "UTC" }),
      "POST /api/appliance/upgrades": { status: 202 },
      "PUT /api/appliance/upgrades/settings": (settings) => {
        routes["GET /api/appliance/upgrades"] = upgrades(settings);
        return { body: settings };
      },
    };
    const calls = fakeServer(routes);
    const saved = (): unknown => calls.findLast((c) => c.key === "PUT /api/appliance/upgrades/settings")?.body;
    const user = userEvent.setup({ delay: null });
    render(<ApplianceUpgrades />);

    await expect(
      screen.findByRole("option", { name: "Patches without rebuilds (0.1.x)" }),
    ).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Upgrade to 0.2.0" }));
    expect(calls.map((c) => c.key)).not.toContain("POST /api/appliance/upgrades");
    await user.click(
      within(screen.getByRole("dialog", { name: "Upgrade Kubehenge to 0.2.0" })).getByRole("button", {
        name: "Upgrade",
      }),
    );
    await waitFor(() =>
      expect(calls.find((c) => c.key === "POST /api/appliance/upgrades")?.body).toStrictEqual({ version: "0.2.0" }),
    );
    await expect(screen.findByText("Upgrading to 0.2.0")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Upgrade to/u })).not.toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("Kubehenge"), "patch");
    expect(saved()).toBeUndefined();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saved()).toStrictEqual({ policy: "patch", hour: 3, timeZone: browser }));
    await expect(screen.findByText("Saved")).resolves.toBeInTheDocument();
    await user.selectOptions(await screen.findByLabelText("Hour"), "4");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saved()).toStrictEqual({ policy: "patch", hour: 4, timeZone: browser }));
    await user.selectOptions(screen.getByLabelText("Upgrade time zone"), "Asia/Tokyo");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saved()).toStrictEqual({ policy: "patch", hour: 4, timeZone: "Asia/Tokyo" }));
  });

  it("keeps what someone else saved, and asks only where the same field changed", async () => {
    const opened = { policy: "patch", hour: 3, timeZone: "UTC" };
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": upgrades(opened),
      "PUT /api/appliance/upgrades/settings": (settings) => ({ body: settings }),
    };
    const calls = fakeServer(routes);
    const sent = (): unknown[] =>
      calls.filter((c) => c.key === "PUT /api/appliance/upgrades/settings").map((c) => c.body);
    const user = userEvent.setup({ delay: null });
    render(<ApplianceUpgrades />);

    await user.selectOptions(await screen.findByLabelText("Hour"), "4");
    routes["GET /api/appliance/upgrades"] = upgrades({ ...opened, hour: 5, timeZone: "Asia/Tokyo" });
    await user.click(screen.getByRole("button", { name: "Save" }));
    await expect(screen.findByRole("alert")).resolves.toHaveTextContent("Changed to 05:00 meanwhile");
    expect(screen.getByRole("button", { name: "Use 05:00" })).toBeEnabled();
    expect(sent()).toStrictEqual([]);
    expect(screen.getByLabelText("Hour")).toHaveValue("4");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent()).toStrictEqual([{ ...opened, hour: 4, timeZone: "Asia/Tokyo" }]));
  });

  it("says a release waits because it may rebuild machines", async () => {
    fakeServer({
      "GET /api/appliance/upgrades": {
        body: {
          appliance: true,
          version: "0.1.0",
          available: ["0.1.4"],
          rebuilds: "0.1.4",
          settings: { policy: "keep-machines", hour: 3, timeZone: "UTC" },
        },
      },
    });
    render(<ApplianceUpgrades />);
    await expect(
      screen.findByText("Upgrading to 0.1.4 may rebuild cluster machines, so it waits."),
    ).resolves.toBeInTheDocument();
  });

  it("offers the automatic upgrades during set-up with the default filled in", async () => {
    const browser = new Intl.DateTimeFormat().resolvedOptions().timeZone;
    const calls = fakeServer({
      "GET /api/appliance/upgrades": {
        body: {
          appliance: true,
          version: "0.1.0",
          available: [],
          settings: { policy: "keep-machines", hour: 3, timeZone: "UTC" },
        },
      },
      "PUT /api/appliance/upgrades/settings": (settings) => ({ body: settings }),
    });
    const user = userEvent.setup({ delay: null });
    render(<SetupUpgrades />);
    await expect(screen.findByLabelText("Kubehenge")).resolves.toHaveValue("keep-machines");
    await user.selectOptions(screen.getByLabelText("Kubehenge"), "off");
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PUT /api/appliance/upgrades/settings")?.body).toStrictEqual({
        policy: "off",
        hour: 3,
        timeZone: browser,
      }),
    );
  });

  it("offers nothing when the installed release is the newest", async () => {
    fakeServer({
      "GET /api/appliance/upgrades": {
        body: { version: "0.2.0", available: [], settings: { policy: "off", hour: 3, timeZone: "UTC" } },
      },
    });
    render(<ApplianceUpgrades />);
    await expect(screen.findByText("Up to date")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Upgrade to/u })).not.toBeInTheDocument();
  });

  it("shows a first check as checking, and the answer by itself", async () => {
    const settings = { policy: "off", hour: 3, timeZone: "UTC" };
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": { body: { version: "0.1.0", available: [], checking: true, settings } },
    };
    fakeServer(routes);
    render(<ApplianceUpgrades />);
    await expect(screen.findByText("Checking")).resolves.toBeInTheDocument();
    expect(screen.queryByText("Up to date")).not.toBeInTheDocument();
    routes["GET /api/appliance/upgrades"] = { body: { version: "0.1.0", available: ["0.2.0"], settings } };
    await expect(screen.findByText("0.2.0 available", {}, { timeout: 4000 })).resolves.toBeInTheDocument();
  });

  it("says an upgrade was rolled back, and why", async () => {
    const error = "release 0.2.0 did not start: the interface did not answer within 2m0s; rolled back to 0.1.0";
    const status = { state: "failed", from: "0.1.0", to: "0.2.0", time: "2027-03-01T12:00:00Z", error };
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": {
        body: {
          version: "0.1.0",
          available: ["0.2.0"],
          settings: { policy: "off", hour: 3, timeZone: "UTC" },
          status: { ...status, rolledBack: true },
        },
      },
    };
    fakeServer(routes);
    const { unmount } = render(<ApplianceUpgrades />);
    await expect(screen.findByText(/Rolled back to 0\.1\.0/u)).resolves.toBeInTheDocument();
    expect(
      screen.getByText("release 0.2.0 did not start: the interface did not answer within 2 min"),
    ).toBeInTheDocument();
    unmount();

    routes["GET /api/appliance/upgrades"] = {
      body: { version: "0.1.0", available: [], settings: { policy: "off", hour: 3, timeZone: "UTC" }, status },
    };
    render(<ApplianceUpgrades />);
    await expect(screen.findByText("Upgrade to 0.2.0 failed")).resolves.toBeInTheDocument();
  });

  it("marks a failed release check as a fault, says when it looked, and looks again", async () => {
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": {
        body: {
          version: "0.1.0",
          available: [],
          settings: { policy: "off", hour: 3, timeZone: "UTC" },
          error: "fetching the release index: dial tcp: lookup releases.example: no such host",
          checked: "2027-03-01T12:00:00Z",
          steps: [],
        },
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<ApplianceUpgrades />);
    await expect(screen.findByText("Check failed")).resolves.toBeInTheDocument();
    expect(screen.getByText(/^Checked /u)).toBeInTheDocument();
    expect(screen.getByText(/no such host/u)).toBeInTheDocument();
    routes["GET /api/appliance/upgrades"] = upgrades({ policy: "off", hour: 3, timeZone: "UTC" });
    const before = calls.filter((c) => c.key === "GET /api/appliance/upgrades").length;
    await user.click(screen.getByRole("button", { name: "Check again" }));
    await waitFor(() =>
      expect(calls.filter((c) => c.key === "GET /api/appliance/upgrades").length).toBeGreaterThan(before),
    );
    await expect(screen.findByRole("button", { name: "Upgrade to 0.2.0" })).resolves.toBeInTheDocument();
  });

  it("shows that the saved automatic upgrade settings could not be read", async () => {
    fakeServer({
      "GET /api/appliance/upgrades": {
        body: {
          version: "0.1.0",
          available: [],
          settings: { policy: "off", hour: 3, timeZone: "UTC" },
          settingsError: "the saved upgrade settings cannot be read, so automatic upgrades are off",
          steps: [],
        },
      },
    });
    render(<ApplianceUpgrades />);
    await expect(screen.findByText(/saved upgrade settings cannot be read/u)).resolves.toBeInTheDocument();
  });

  it("names the steps of an upgrade under way, with the one it is in", async () => {
    fakeServer({
      "GET /api/appliance/upgrades": {
        body: {
          version: "0.1.0",
          available: ["0.2.0"],
          settings: { policy: "off", hour: 3, timeZone: "UTC" },
          steps: ["Downloading", "Verifying", "Installing", "Restarting"],
          status: { state: "updating", from: "0.1.0", to: "0.2.0", time: "2027-03-01T12:00:00Z", step: "Verifying" },
        },
      },
    });
    render(<ApplianceUpgrades />);
    await expect(screen.findByText("Upgrading to 0.2.0")).resolves.toBeInTheDocument();
    const steps = within(screen.getByRole("list", { name: "Upgrade steps" })).getAllByRole("listitem");
    expect(steps.map((s) => s.className)).toStrictEqual([
      "stage stage-done",
      "stage stage-running",
      "stage stage-waiting",
      "stage stage-waiting",
    ]);
  });
});
