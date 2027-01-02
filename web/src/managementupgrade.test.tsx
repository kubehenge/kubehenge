import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { ApplianceUpgrades } from "./ApplianceUpgrades";
import { fakeServer, type Answer, type Route } from "./fake-server";
import { PlanScope } from "./ManagementPlan";
import { offered } from "./settings-fixture";
import { ApplyDialog } from "./Setup";
import { ScheduleEdit } from "./TemplateSchedule";
import type { SetupStatus } from "./types";
import { StatePassphrase } from "./ui";

const saved = {
  nodes: ["pve1"],
  imageDatastore: "local",
  vmDatastore: "local-lvm",
  bridge: "vmbr0",
  nodeAddresses: ["192.0.2.11/24"],
  apiAddress: "192.0.2.10",
  gateway: "192.0.2.1",
  dnsServers: ["192.0.2.1"],
  workloadDatastores: ["local-lvm"],
  workloadBridges: ["vmbr0"],
  bootstrapDatastore: "local",
};

const behind = {
  applied: "0.1.0",
  carried: "0.2.0",
  behind: true,
  changes: [
    { component: "talos", from: "v1.14.4", to: "v1.15.0" },
    { component: "cluster_api", from: "v1.14.3", to: "v1.15.0" },
  ],
};

const none = (): void => undefined;

const administrationPage = (setup: unknown): Record<string, Route> => ({
  "GET /api/session": { body: { user: "root@pam", csrf: "c1" } },
  "GET /api/setup": { body: setup },
  "GET /api/appliance/upgrades": {
    body: { version: "0.2.0", available: [], settings: { policy: "off", hour: 3, timeZone: "UTC" } },
  },
  "GET /api/templates": { body: { templates: [] } },
  "GET /api/runs": { body: [] },
  "GET /api/clusters": { body: [] },
  "GET /api/fleet/health": { body: [] },
});

const savedSince = (settings: unknown) =>
  fakeServer({
    ...offered,
    "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings, settingsStamp: "b" } },
    "POST /api/setup": {
      status: 202,
      body: { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running" },
    },
  });

const sentBy = (calls: ReturnType<typeof fakeServer>) => calls.findLast((c) => c.key === "POST /api/setup");

describe("settings saved by someone else meanwhile", () => {
  it("are what an apply of the saved settings sends, with their version", async () => {
    const calls = savedSince({ ...saved, mtu: 1450 });
    const user = userEvent.setup({ delay: null });
    render(
      <StatePassphrase value={false}>
        <ApplyDialog title="Apply settings again" action="Apply" settings={saved} onClose={none} onStarted={none} />
      </StatePassphrase>,
    );
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(sentBy(calls)?.body).toStrictEqual({ settings: { ...saved, mtu: 1450 }, passphrase: "" }),
    );
    expect(sentBy(calls)?.headers.get("X-Kubehenge-Settings")).toBe("b");
  });

  const status: SetupStatus = { appliance: true, ready: true, allowed: true, settings: saved };
  const schedule = async (): Promise<ReturnType<typeof userEvent.setup>> => {
    const user = userEvent.setup({ delay: null });
    render(
      <StatePassphrase value={false}>
        <PlanScope status={status} reload={() => Promise.resolve()}>
          <ScheduleEdit status={status}>Off</ScheduleEdit>
        </PlanScope>
      </StatePassphrase>,
    );
    await user.click(screen.getByRole("button", { name: "Switch on" }));
    await user.selectOptions(screen.getByLabelText("Day"), "Sat");
    await user.click(screen.getByRole("button", { name: "Review plan" }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Apply" }));
    return user;
  };
  const refresh = { enabled: true, weekday: "Sat", time: "01:00" };

  it("stay when the refresh schedule is applied", async () => {
    const calls = savedSince({ ...saved, mtu: 1450 });
    await schedule();
    await waitFor(() =>
      expect(sentBy(calls)?.body).toMatchObject({
        settings: { ...saved, mtu: 1450, templateRefresh: refresh },
        passphrase: "",
      }),
    );
    expect(sentBy(calls)?.headers.get("X-Kubehenge-Settings")).toBe("b");
  });

  it("stop an apply over another schedule once", async () => {
    const calls = savedSince({ ...saved, templateRefresh: { ...refresh, weekday: "Mon" } });
    const user = await schedule();
    const review = within(screen.getByRole("dialog"));
    await expect(review.findByText(/^Changed to Mon/u)).resolves.toBeVisible();
    expect(calls.map((c) => c.key)).not.toContain("POST /api/setup");
    await user.click(review.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(sentBy(calls)?.body).toMatchObject({ settings: { templateRefresh: refresh } }));
  });
});

describe("the management cluster behind the appliance", () => {
  it("says so and upgrades it with the passphrase, saying what changes", async () => {
    window.history.replaceState(null, "", "/administration/management");
    const calls = fakeServer({
      ...administrationPage({
        appliance: true,
        ready: true,
        allowed: true,
        passphrase: true,
        settings: saved,
        upgrade: behind,
      }),
      "POST /api/setup": {
        status: 202,
        body: { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running", log: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await expect(screen.findByText("Running 0.1.0. 0.2.0 is ready.", { exact: false })).resolves.toBeInTheDocument();
    expect(screen.getByText("Kubehenge 0.1.0")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Upgrade…" }));
    const dialog = within(screen.getByRole("dialog", { name: "Upgrade management cluster" }));
    expect(dialog.getByRole("row", { name: "Component Now After" })).toBeInTheDocument();
    const talos = dialog.getByRole("row", { name: "Talos v1.14.4 v1.15.0" });
    expect(talos).toBeInTheDocument();
    expect(dialog.getByRole("row", { name: "Cluster API v1.14.3 v1.15.0" })).toBeInTheDocument();
    expect(dialog.getByRole("button", { name: "Upgrade" })).toHaveAttribute("aria-disabled", "true");

    await user.type(dialog.getByLabelText("State passphrase"), "correct horse battery staple");
    await user.click(dialog.getByRole("button", { name: "Upgrade" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "POST /api/setup")?.body).toStrictEqual({
        settings: saved,
        passphrase: "correct horse battery staple",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("names the busy clusters before an upgrade", async () => {
    window.history.replaceState(null, "", "/administration/management");
    fakeServer(
      administrationPage({
        appliance: true,
        ready: true,
        allowed: true,
        settings: saved,
        upgrade: behind,
        busyClusters: ["db", "web"],
      }),
    );
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("button", { name: "Upgrade…" }));
    const dialog = within(screen.getByRole("dialog", { name: "Upgrade management cluster" }));
    expect(dialog.getByText("Busy clusters: db, web. This may disturb them.")).toBeInTheDocument();
  });

  it("says nothing while it runs what this appliance carries", async () => {
    window.history.replaceState(null, "", "/administration/management");
    fakeServer(
      administrationPage({
        appliance: true,
        ready: true,
        allowed: true,
        settings: saved,
        upgrade: { applied: "0.2.0", carried: "0.2.0", behind: false },
      }),
    );
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Management cluster" })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Upgrade…" })).not.toBeInTheDocument();
  });

  it("tells of a failed automatic upgrade, and that it is tried again", async () => {
    window.history.replaceState(null, "", "/administration/management");
    const job = {
      user: "kubehenge-upgrader@pve",
      automatic: true,
      kind: "apply",
      started: "2026-10-14T04:00:00Z",
      finished: "2026-10-14T04:12:00Z",
      state: "failed",
      error: "tofu apply: exit status 1",
      log: ["Error: no such node"],
    };
    fakeServer(
      administrationPage({ appliance: true, ready: true, allowed: true, settings: saved, upgrade: behind, job }),
    );
    render(<App />);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/Automatic upgrade failed.*It retries at the next upgrade hour\./u);
    expect(alert).toHaveTextContent("tofu apply: exit status 1");
    expect(screen.getByText(/Running 0\.1\.0\. The automatic upgrade to 0\.2\.0 failed\./u)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Upgrade…" })).toBeInTheDocument();
  });
});

const upgrades = (management: unknown, policy = "off"): Answer => ({
  body: { version: "0.2.0", available: [], settings: { policy, hour: 3, timeZone: "UTC" }, management },
});

describe("automatic upgrades of the management cluster", () => {
  it("switch on with the state passphrase inline, and off again", async () => {
    const browser = new Intl.DateTimeFormat().resolvedOptions().timeZone;
    const off = { possible: true, on: false, user: "kubehenge-upgrader@pve" };
    const on = { ...off, on: true, by: "root@pam", since: "2026-10-22T09:00:00Z", imageStorage: "local" };
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": upgrades(off),
      "PUT /api/appliance/upgrades/management": () => {
        routes["GET /api/appliance/upgrades"] = upgrades(on);
        return { body: on };
      },
      "DELETE /api/appliance/upgrades/management": () => {
        routes["GET /api/appliance/upgrades"] = upgrades(off);
        return { body: off };
      },
      "PUT /api/appliance/upgrades/settings": (settings) => ({ body: settings }),
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<ApplianceUpgrades />);

    const select = await screen.findByLabelText("Management cluster");
    expect(select).toHaveValue("off");
    expect(screen.queryByLabelText("Hour")).not.toBeInTheDocument();

    await user.selectOptions(select, "on");
    expect(screen.getByRole("button", { name: "Save" })).toHaveAttribute("aria-disabled", "true");
    await user.selectOptions(select, "off");
    expect(screen.queryByLabelText("State passphrase")).not.toBeInTheDocument();
    expect(calls.map((c) => c.key)).not.toContain("PUT /api/appliance/upgrades/management");

    await user.selectOptions(select, "on");
    await user.type(screen.getByLabelText("State passphrase"), "correct horse battery staple");
    const leaving = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(leaving);
    expect(leaving).toHaveProperty("defaultPrevented", true);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PUT /api/appliance/upgrades/management")?.body).toStrictEqual({
        passphrase: "correct horse battery staple",
      }),
    );
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PUT /api/appliance/upgrades/settings")?.body).toStrictEqual({
        policy: "off",
        hour: 3,
        timeZone: browser,
      }),
    );
    await waitFor(() => expect(screen.getByLabelText("Management cluster")).toHaveValue("on"));
    expect(screen.getByText(/On since .* by root@pam/u)).toBeInTheDocument();
    expect(screen.getByText("Also writes VM templates on local.")).toBeInTheDocument();
    expect(screen.queryByLabelText("State passphrase")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Hour")).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("Management cluster"), "off");
    expect(calls.map((c) => c.key)).not.toContain("DELETE /api/appliance/upgrades/management");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("DELETE /api/appliance/upgrades/management"));
    await waitFor(() => expect(screen.getByLabelText("Management cluster")).toHaveValue("off"));
  });

  it("switch on at once where the state needs no passphrase", async () => {
    const calls = fakeServer({
      "GET /api/appliance/upgrades": upgrades({ possible: true, on: false, user: "kubehenge-upgrader@pve" }, "patch"),
      "PUT /api/appliance/upgrades/management": { body: { possible: true, on: true, user: "kubehenge-upgrader@pve" } },
    });
    const user = userEvent.setup({ delay: null });
    render(
      <StatePassphrase value={false}>
        <ApplianceUpgrades />
      </StatePassphrase>,
    );
    await user.selectOptions(await screen.findByLabelText("Management cluster"), "on");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PUT /api/appliance/upgrades/management")?.body).toStrictEqual({
        passphrase: "",
      }),
    );
    expect(screen.queryByLabelText("State passphrase")).not.toBeInTheDocument();
  });

  it("show a wrong passphrase", async () => {
    fakeServer({
      "GET /api/appliance/upgrades": upgrades({ possible: true, on: false, user: "kubehenge-upgrader@pve" }, "patch"),
      "PUT /api/appliance/upgrades/management": {
        status: 403,
        body: { error: "the passphrase does not open the management cluster's state" },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<ApplianceUpgrades />);
    await user.selectOptions(await screen.findByLabelText("Management cluster"), "on");
    await user.type(screen.getByLabelText("State passphrase"), "the wrong passphrase entirely");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await expect(
      screen.findByText("the passphrase does not open the management cluster's state", { exact: false }),
    ).resolves.toBeInTheDocument();
    expect(screen.getByLabelText("Management cluster")).toHaveValue("on");
    expect(screen.getByLabelText("State passphrase")).toHaveValue("the wrong passphrase entirely");
  });

  it("say why an apply could not switch them on", async () => {
    const failed =
      "Off: kubehenge-upgrader@pve could not be made (forbidden). Apply again as a Proxmox VE administrator.";
    fakeServer({
      "GET /api/appliance/upgrades": upgrades({ possible: true, on: false, user: "kubehenge-upgrader@pve", failed }),
    });
    render(<ApplianceUpgrades />);
    await expect(screen.findByText(failed)).resolves.toBeInTheDocument();
  });

  it("renew in one click when a restore left their key behind", async () => {
    const calls = fakeServer({
      "GET /api/appliance/upgrades": upgrades(
        {
          possible: true,
          on: true,
          by: "root@pam",
          since: "2026-10-22T09:00:00Z",
          user: "kubehenge-upgrader@pve",
          keyLost: true,
        },
        "patch",
      ),
      "PUT /api/appliance/upgrades/management": { body: { possible: true, on: true, user: "kubehenge-upgrader@pve" } },
    });
    const user = userEvent.setup({ delay: null });
    render(
      <StatePassphrase value={false}>
        <ApplianceUpgrades />
      </StatePassphrase>,
    );
    await expect(
      screen.findByText("Automatic upgrades are off. Their API token is gone."),
    ).resolves.toBeInTheDocument();
    expect(screen.getByLabelText("Management cluster")).toHaveValue("on");
    await user.click(screen.getByRole("button", { name: "Renew token" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("PUT /api/appliance/upgrades/management"));
  });

  it("replace their token in one click, and show a refusal", async () => {
    const on = {
      possible: true,
      on: true,
      by: "root@pam",
      since: "2026-10-22T09:00:00Z",
      user: "kubehenge-upgrader@pve",
    };
    const replace = "POST /api/appliance/upgrades/management/token";
    const routes: Record<string, Route> = {
      "GET /api/appliance/upgrades": upgrades(on, "patch"),
      [replace]: () => {
        routes[replace] = { body: { ...on, left: "kubehenge-upgrader@pve!apply" } };
        return { status: 502, body: { error: "the new API token does not sign in" } };
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<ApplianceUpgrades />);
    await user.click(await screen.findByRole("button", { name: "Renew token" }));
    await expect(screen.findByText(/does not sign in/u)).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Renew token" }));
    await waitFor(() =>
      expect(calls.filter((c) => c.key === "POST /api/appliance/upgrades/management/token")).toHaveLength(2),
    );
    await waitFor(() => expect(screen.queryByText(/does not sign in/u)).not.toBeInTheDocument());
    await expect(screen.findByText(/kubehenge-upgrader@pve!apply is left/u)).resolves.toBeInTheDocument();
  });

  it("keep their token while a run may use it, and say why", async () => {
    fakeServer({
      "GET /api/appliance/upgrades": upgrades(
        {
          possible: true,
          on: true,
          by: "root@pam",
          since: "2026-10-22T09:00:00Z",
          user: "kubehenge-upgrader@pve",
          tokenBlocked: "The management cluster is being applied or removed.",
        },
        "patch",
      ),
    });
    render(<ApplianceUpgrades />);
    await expect(screen.findByRole("button", { name: "Renew token" })).resolves.toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(screen.getByText("The management cluster is being applied or removed.")).toBeInTheDocument();
  });

  it("renew in one click when Proxmox VE refuses their token", async () => {
    const failed = "Automatic upgrades token is refused by Proxmox VE (authentication failure).";
    const calls = fakeServer({
      "GET /api/appliance/upgrades": upgrades(
        { possible: true, on: true, user: "kubehenge-upgrader@pve", refused: true, failed },
        "patch",
      ),
      "PUT /api/appliance/upgrades/management": { body: { possible: true, on: true, user: "kubehenge-upgrader@pve" } },
    });
    const user = userEvent.setup({ delay: null });
    render(
      <StatePassphrase value={false}>
        <ApplianceUpgrades />
      </StatePassphrase>,
    );
    await expect(screen.findByText(failed)).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Renew token" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("PUT /api/appliance/upgrades/management"));
  });

  it("say why a due run has not started", async () => {
    const waiting = "Waits until every management node answers: kubehenge-cp-1 does not.";
    fakeServer({
      "GET /api/appliance/upgrades": upgrades(
        {
          possible: true,
          on: true,
          by: "root@pam",
          since: "2026-10-22T09:00:00Z",
          user: "kubehenge-upgrader@pve",
          waiting,
        },
        "patch",
      ),
    });
    render(<ApplianceUpgrades />);
    await expect(screen.findByText(waiting)).resolves.toBeInTheDocument();
  });

  it("are not offered before there is a management cluster", async () => {
    fakeServer({
      "GET /api/appliance/upgrades": upgrades({ possible: false, on: false, user: "kubehenge-upgrader@pve" }),
    });
    render(<ApplianceUpgrades />);
    await expect(screen.findByLabelText("Kubehenge")).resolves.toBeInTheDocument();
    expect(screen.queryByLabelText("Management cluster")).not.toBeInTheDocument();
  });
});
