import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { scrollerOf } from "./ClusterList";
import { fakeServer, held, type Route } from "./fake-server";
import { ranked, standing, upgradeHeldCondition } from "./fleet";
import { score } from "./Palette";
import { runView } from "./Runs";
import type { Cluster, FleetHealth, RunInfo } from "./types";

// The runs drawer starts folded. These tests read it, so they render with it open.
const renderOpen = (): ReturnType<typeof render> => {
  localStorage.setItem("kubehenge-runs", "shown");
  return render(<App />);
};

const minutesAgo = (n: number): string => new Date(Date.now() - n * 60_000).toISOString();

const steady = { desired: 2, ready: 2, available: 2, upToDate: 2 };

const base: Cluster = {
  namespace: "default",
  name: "web",
  class: "kubehenge-rke2",
  distribution: "rke2",
  version: "v1.36.5+rke2r1",
  generation: 1,
  created: minutesAgo(600),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [{ type: "Available", status: "True", since: minutesAgo(590) }],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: steady,
  workerPools: [{ name: "md-0", class: "worker", replicas: 2 }],
  variables: {},
  pool: "/pool/kubehenge/default.web",
  allowed: { change: true, kubeconfig: false },
  machines: [],
};

const failedTalos: Cluster = {
  ...base,
  name: "edge",
  distribution: "talos",
  talos: { version: "v1.15.1", failed: "edge-w-1 to v1.15.1 at 2026-10-25T19:41:11Z: no answer" },
};
const upgrading: Cluster = {
  ...base,
  name: "db",
  conditions: [
    ...base.conditions,
    { type: "TopologyReconciled", status: "False", reason: "ClusterUpgrading", since: minutesAgo(5) },
  ],
};
const creating: Cluster = {
  ...base,
  name: "ci",
  available: false,
  phase: "Provisioning",
  created: minutesAgo(8),
  conditions: [],
  controlPlane: { desired: 3, ready: 1, available: 1, upToDate: 1 },
};
const fleet = [base, upgrading, failedTalos, creating];

describe("the fleet", () => {
  it("says where each cluster stands and why", () => {
    expect(standing(base)).toStrictEqual({
      group: "healthy",
      state: "ok",
      reason: "RKE2 v1.36.5",
      view: "",
      verdict: "Available",
    });
    expect(standing(failedTalos)).toStrictEqual({
      group: "needs",
      state: "error",
      reason: "Talos upgrade failed on edge-w-1",
      view: "",
      verdict: "Upgrade failed",
    });
    expect(standing(upgrading)).toMatchObject({
      group: "running",
      reason: "Upgrading to v1.36.5",
      verdict: "Upgrading",
    });
    const heldBy = (reason: string): Cluster => ({
      ...upgrading,
      conditions: [
        ...upgrading.conditions,
        { type: upgradeHeldCondition, status: "True", reason, message: "the hold", since: minutesAgo(5) },
      ],
    });
    for (const reason of ["RancherKubernetes", "RancherElsewhere"]) {
      expect(standing(heldBy(reason))).toStrictEqual({
        group: "needs",
        state: "warning",
        reason: "Upgrade held for Rancher",
        view: "health",
        verdict: "Upgrade held",
      });
    }
    expect(standing(heldBy("TalosUpgrade"))).toMatchObject({
      group: "running",
      state: "progress",
      reason: "Upgrade waits for Talos",
      verdict: "Upgrading",
    });
    expect(standing(creating)).toMatchObject({
      group: "running",
      reason: "Creating: 1 of 3 control planes",
      verdict: "Creating",
    });
    expect(standing({ ...creating, created: minutesAgo(120) })).toMatchObject({
      group: "needs",
      reason: "Not available",
      verdict: "Not available",
    });
    expect(standing({ ...base, deleting: true })).toMatchObject({
      group: "running",
      state: "deleting",
      verdict: "Deleting",
    });
    // An available cluster on its way somewhere is not shown as Available.
    expect(standing({ ...base, workers: { ...steady, upToDate: 1 } })).toMatchObject({
      group: "running",
      state: "progress",
      reason: "Workers: 1 of 2 replaced",
      verdict: "Updating",
    });
    expect(
      standing({
        ...base,
        machines: [{ name: "web-w-9", role: "worker", phase: "Failed", ready: false, created: "" }],
      }),
    ).toMatchObject({ group: "needs", reason: "Machine web-w-9 failed" });
    expect(standing({ ...upgrading, controllerError: "Proxmox VE task UPID:pve1 failed: no space" })).toStrictEqual({
      group: "needs",
      state: "error",
      reason: "Controller error",
      view: "",
      verdict: "Error",
    });
    expect(standing({ ...creating, stalled: "ci-cp-1: VM template not found" })).toStrictEqual({
      group: "needs",
      state: "warning",
      reason: "Machines stuck for 20 minutes",
      view: "machines",
      verdict: "Stuck",
    });
  });

  it("takes why a cluster needs someone from its health page, when the cluster itself says nothing", () => {
    const read = minutesAgo(0);
    const crashing: FleetHealth = {
      namespace: "default",
      name: "web",
      read,
      verdict: "degraded",
      attention: [
        { severity: "error", section: "nodes", what: "Pod shop/api: CrashLoopBackOff" },
        { severity: "warning", section: "addons", what: "Add-on ingress: pending-install" },
      ],
      more: 3,
    };
    expect(standing(base, crashing)).toStrictEqual({
      group: "needs",
      state: "error",
      reason: "Pod shop/api: CrashLoopBackOff and 4 more",
      view: "health",
      verdict: "Degraded",
    });
    expect(standing(base, { ...crashing, verdict: "unreachable", attention: [] })).toMatchObject({
      group: "needs",
      reason: "API server unreachable",
      verdict: "Unreachable",
    });
    expect(
      standing(base, {
        ...crashing,
        attention: [{ severity: "progress", section: "addons", what: "Add-on x installing" }],
        more: 0,
      }),
    ).toMatchObject({ group: "running", reason: "Add-on x installing" });
    expect(standing(base, { ...crashing, verdict: "healthy", attention: [] })).toMatchObject({ group: "healthy" });
    // A workload's pods are listed on the health page and do not move the cluster.
    expect(
      standing(base, {
        ...crashing,
        verdict: "healthy",
        attention: [{ severity: "error", section: "pods", what: "Pod shop/api: CrashLoopBackOff" }],
        more: 0,
      }),
    ).toMatchObject({ group: "healthy", verdict: "Available" });
    // The backups view, not the health page, says why backups need a look.
    expect(
      standing(base, {
        ...crashing,
        attention: [{ severity: "error", section: "backups", what: "Last backup failed" }],
        more: 0,
      }),
    ).toStrictEqual({
      group: "needs",
      state: "error",
      reason: "Last backup failed",
      view: "backups",
      verdict: "Degraded",
    });
    // What is under way says more than the errors a rollout passes through.
    expect(standing(upgrading, { ...crashing, name: "db" })).toMatchObject({ group: "running" });
  });

  it("sends a run's reader to the page where its kind of work is started", () => {
    expect(runView(run("template"))).toStrictEqual({ to: "/administration/templates", place: "Open templates" });
    expect(runView(run("template-refresh"))).toStrictEqual({
      to: "/administration/templates",
      place: "Open templates",
    });
    expect(runView(run("management-cluster"))).toStrictEqual({
      to: "/administration/management",
      place: "Open Administration",
    });
    expect(runView({ ...run("restore"), namespace: "default", cluster: "web" })).toStrictEqual({
      to: "/clusters/default/web/backups",
      place: "Open backups",
    });
  });

  it("ranks those that need someone first, then the running, then the healthy", () => {
    expect(ranked(fleet).map((r) => r.cluster.name)).toStrictEqual(["edge", "ci", "db", "web"]);
  });

  it("matches the typed words whole, a word's start counting more, never scattered letters", () => {
    expect(score("db op", "db: Options")).toBeGreaterThan(score("db op", "db: Develop"));
    expect(score("upg", "clusters/web: Upgrade")).toBeGreaterThan(score("upg", "web: Setup group"));
    expect(score("upg", "Administration: Appliance, Certificates and Backups")).toBe(-1);
    expect(score("dbop", "db: Options")).toBe(-1);
    expect(score("", "anything")).toBe(0);
  });
});

const run = (kind: RunInfo["kind"]): RunInfo => ({ id: kind, kind, what: kind, state: "failed" });

// names are the clusters the fleet table lists, in its order.
const names = (): (string | null)[] =>
  [...screen.getByRole("table").querySelectorAll(".fleet-name a")].map((l) => l.textContent);

function serve(): Record<string, Route> {
  const routes: Record<string, Route> = {
    "GET /api/session": { body: { user: "alice@pve", csrf: "c1" } },
    "GET /api/clusters": { body: fleet },
    "GET /api/runs": { body: [] },
    "GET /api/proxmox/nodes": { body: [] },
    "GET /api/fleet/health": {
      body: fleet.map((c) => ({
        namespace: c.namespace,
        name: c.name,
        read: minutesAgo(0),
        verdict: "healthy",
        attention: [],
      })),
    },
  };
  for (const c of fleet) {
    routes[`GET /api/clusters/default/${c.name}`] = { body: c };
  }
  fakeServer(routes);
  return routes;
}

const machineReads = (): (AbortSignal | null | undefined)[] =>
  vi
    .mocked(fetch)
    .mock.calls.filter(([path]) => typeof path === "string" && /\/clusters\/default\/a\d$/u.test(path))
    .map(([, init]) => init?.signal);

describe("the console", () => {
  it("shows the running version, and the newest release for those who may upgrade", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    routes["GET /api/session"] = { body: { user: "alice@pve", csrf: "c1", version: "0.5.9" } };
    renderOpen();
    await expect(screen.findByText("Version 0.5.9")).resolves.toBeInTheDocument();
    expect(screen.queryByText(/available$/u)).not.toBeInTheDocument();
  });

  it("links the newest release to the appliance page for those who may set Kubehenge up", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    routes["GET /api/session"] = { body: { user: "alice@pve", csrf: "c1", version: "0.5.9" } };
    routes["GET /api/setup"] = { body: { appliance: true, ready: true, allowed: true } };
    routes["GET /api/appliance/upgrades"] = {
      body: { version: "0.5.9", available: ["0.6.0", "0.6.1"], settings: { policy: "off", hour: 3, timeZone: "UTC" } },
    };
    renderOpen();
    const note = await screen.findByRole("link", { name: "0.6.1 available" });
    expect(note).toHaveAttribute("href", "/administration");
    expect(screen.getByText("Version 0.5.9")).toBeInTheDocument();
  });

  it("shows the fleet rail on every page, the home page included, with a toggle for a narrow screen", async () => {
    window.history.replaceState(null, "", "/");
    serve();
    renderOpen();
    const main = within(await screen.findByRole("main"));
    await expect(main.findByRole("row", { name: /^web/u })).resolves.toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Clusters" })).toBeInTheDocument();
    const toggle = screen.getByRole("button", { name: "Fleet" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");

    window.history.pushState(null, "", "/clusters/default/web");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await expect(screen.findByRole("navigation", { name: "Clusters" })).resolves.toBeInTheDocument();
  });

  it("says in the rail, shortly, that the fleet was not read", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    routes["GET /api/clusters"] = { status: 502, body: { error: "the management cluster did not answer" } };
    renderOpen();
    const rail = within(await screen.findByRole("navigation", { name: "Clusters" }));
    await expect(rail.findByText("Not answering")).resolves.toHaveAttribute(
      "title",
      "the management cluster did not answer",
    );
    expect(rail.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("holds back creating a cluster, in the rail and the palette, while the management cluster does not answer", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    routes["GET /api/clusters"] = { status: 502, body: { error: "the management cluster did not answer" } };
    renderOpen();
    const rail = within(await screen.findByRole("navigation", { name: "Clusters" }));
    await rail.findByText("Not answering");
    const add = rail.getByRole("button", { name: "Create cluster" });
    expect(add).toHaveAttribute("aria-disabled", "true");
    expect(add).toHaveAccessibleDescription("Management cluster not answering");
    const user = userEvent.setup({ delay: null });
    await user.keyboard("{Control>}k{/Control}");
    const palette = screen.getByRole("dialog", { name: "Go to or run" });
    await user.type(within(palette).getByRole("combobox"), "create");
    const row = await within(palette).findByRole("option", { name: /Create cluster/u });
    expect(row).toHaveAttribute("aria-disabled", "true");
    expect(row).toHaveTextContent("Management cluster not answering");
  });

  it("greys the fleet out while reading it again fails, until a read succeeds", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    vi.useFakeTimers({ shouldAdvanceTime: true });
    renderOpen();
    const rail = await screen.findByRole("navigation", { name: "Clusters" });
    await waitFor(() => expect(within(rail).getAllByRole("link")).toHaveLength(4));
    expect(rail).not.toHaveClass("rail-stale");

    routes["GET /api/clusters"] = { status: 502, body: { error: "the management cluster does not answer" } };
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    await waitFor(() => expect(rail).toHaveClass("rail-stale"));
    expect(within(rail).getByText(/^Stale/u)).toHaveAttribute("title", "the management cluster does not answer");
    expect(within(rail).getAllByRole("link")).toHaveLength(4);

    routes["GET /api/clusters"] = { body: fleet };
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    await waitFor(() => expect(rail).not.toHaveClass("rail-stale"));
    vi.useRealTimers();
  });

  it("greys the fleet out once reading it again hangs, until a read answers", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    vi.useFakeTimers({ shouldAdvanceTime: true });
    renderOpen();
    const rail = await screen.findByRole("navigation", { name: "Clusters" });
    await waitFor(() => expect(within(rail).getAllByRole("link")).toHaveLength(4));

    routes["GET /api/clusters"] = held().route;
    await act(() => vi.advanceTimersByTimeAsync(90_000));
    expect(rail).toHaveClass("rail-stale");
    expect(within(rail).getAllByRole("link")).toHaveLength(4);

    routes["GET /api/clusters"] = { body: fleet };
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    await waitFor(() => expect(rail).not.toHaveClass("rail-stale"));
    vi.useRealTimers();
  });

  it("does not grey the fleet out for the time its tab was hidden", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    vi.useFakeTimers({ shouldAdvanceTime: true });
    renderOpen();
    const rail = await screen.findByRole("navigation", { name: "Clusters" });
    await waitFor(() => expect(within(rail).getAllByRole("link")).toHaveLength(4));

    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    document.dispatchEvent(new Event("visibilitychange"));
    await act(() => vi.advanceTimersByTimeAsync(300_000));
    expect(rail).not.toHaveClass("rail-stale");

    // Shown again, the read it asks for hangs. Only the time since then counts.
    routes["GET /api/clusters"] = held().route;
    hidden.mockReturnValue(false);
    document.dispatchEvent(new Event("visibilitychange"));
    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(rail).not.toHaveClass("rail-stale");
    await act(() => vi.advanceTimersByTimeAsync(90_000));
    expect(rail).toHaveClass("rail-stale");
    hidden.mockRestore();
    vi.useRealTimers();
  });

  it("says when it reads the clusters again while the management cluster does not answer", async () => {
    window.history.replaceState(null, "", "/clusters");
    const routes = serve();
    routes["GET /api/clusters"] = { status: 502, body: { error: "the management cluster did not answer" } };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const main = within(await screen.findByRole("main"));
    await expect(main.findByText("The management cluster did not answer.")).resolves.toBeInTheDocument();
    expect(main.getByText(/^Trying again in \d+ s$/u)).toBeInTheDocument();
    expect(main.queryByRole("link", { name: "Management cluster" })).not.toBeInTheDocument();

    routes["GET /api/clusters"] = { body: fleet };
    await user.click(main.getByRole("button", { name: "Try now" }));
    await expect(main.findByRole("row", { name: /^web/u })).resolves.toBeInTheDocument();
    expect(main.queryByText(/^Trying again/u)).not.toBeInTheDocument();
  });

  it("lists the fleet by where each cluster stands, with why, and follows the running work", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    serve();
    renderOpen();
    const rail = await screen.findByRole("navigation", { name: "Clusters" });
    await waitFor(() => expect(within(rail).getAllByRole("link")).toHaveLength(4));
    const needs = within(rail).getByRole("region", { name: "Needs you" });
    expect(within(needs).getByRole("link")).toHaveTextContent("edgeTalos upgrade failed on edge-w-1");
    const healthy = within(rail).getByRole("region", { name: "Healthy" });
    expect(within(healthy).getByRole("link")).toHaveAttribute("aria-current", "page");

    const runs = within(screen.getByRole("complementary", { name: "Runs" })).getByRole("region", {
      name: "Runs running",
    });
    expect(
      within(runs)
        .getAllByRole("link")
        .map((l) => l.textContent),
    ).toStrictEqual(["ciCreating: 1 of 3 control planes", "dbUpgrading to v1.36.5"]);
  });

  it("follows the snapshots, backups and the appliance's work, a failure's error on its own page", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "backup/default/web/daily-1",
          kind: "backup",
          namespace: "default",
          cluster: "web",
          what: "Scheduled backup",
          state: "running",
          phase: "120 of 300 items",
        },
        {
          id: "appliance-upgrade",
          kind: "appliance-upgrade",
          what: "Upgrade appliance to 0.3.1",
          state: "failed",
          finished: minutesAgo(5),
          error: "the release's checksum does not match",
        },
        {
          id: "etcd-snapshot/default/db",
          kind: "etcd-snapshot",
          namespace: "default",
          cluster: "db",
          what: "Take etcd snapshot",
          state: "succeeded",
          finished: minutesAgo(12),
        },
      ],
    };
    renderOpen();
    const runs = await screen.findByRole("complementary", { name: "Runs" });
    const running = await within(runs).findByRole("link", { name: /^web Scheduled backup/u });
    expect(running).toHaveAttribute("href", "/runs/backup/default/web/daily-1");
    expect(running).toHaveTextContent("webScheduled backup120 of 300 items");
    const failed = within(within(runs).getByRole("region", { name: "Runs failed" })).getByRole("link");
    expect(failed).toHaveAttribute("href", "/runs/appliance-upgrade");
    expect(failed).toHaveTextContent("Upgrade appliance to 0.3.1 failed, 5m ago");
    expect(failed).not.toHaveTextContent("checksum");
    expect(within(within(runs).getByRole("region", { name: "Runs done" })).getByRole("link")).toHaveTextContent(
      "dbTake etcd snapshot, 12m ago",
    );
    expect(screen.getByRole("button", { name: /^Running 3/u })).toBeInTheDocument();
    expect(within(runs).getByRole("button", { name: "Hide runs" })).toHaveAttribute("title", "Hide runs (T R)");

    const user = userEvent.setup({ delay: null });
    await user.click(failed);
    await expect(screen.findByRole("heading", { name: /^Upgrade appliance to 0\.3\.1/u })).resolves.toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("Errorthe release's checksum does not match");
    expect(screen.getByRole("link", { name: "Open upgrades" })).toHaveAttribute("href", "/administration");
    // The run does not say which release it was for, so it cannot be started again.
    expect(screen.queryByRole("button", { name: "Try again" })).not.toBeInTheDocument();
  });

  it("starts a failed backup again from its run page, then shows the cluster's backups", async () => {
    window.history.replaceState(null, "", "/runs/backup/default/web/manual-1");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "backup/default/web/manual-1",
          kind: "backup",
          namespace: "default",
          cluster: "web",
          what: "Back up",
          state: "failed",
          started: minutesAgo(9),
          finished: minutesAgo(8),
          error: "the bucket refused the upload: access denied",
          steps: [
            { name: "Snapshot volumes", state: "done" },
            { name: "Upload", state: "failed" },
          ],
        },
      ],
    };
    routes["POST /api/clusters/default/web/backups"] = { status: 403, body: { error: "backing up needs VM.Allocate" } };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const again = await screen.findByRole("button", { name: "Try again" });
    expect(screen.getByText("1 of 2 steps done. Try again starts over.")).toBeInTheDocument();
    await user.click(again);
    await expect(screen.findByText("Backing up needs VM.Allocate.")).resolves.toBeInTheDocument();
    expect(window.location.pathname).toBe("/runs/backup/default/web/manual-1");

    routes["POST /api/clusters/default/web/backups"] = { status: 202, body: { name: "manual-2" } };
    await user.click(again);
    await waitFor(() => expect(window.location.pathname).toBe("/clusters/default/web/backups"));
  });

  it("starts a failed restore again with the choices it had, then shows the cluster's backups", async () => {
    window.history.replaceState(null, "", "/runs/restore/default/web/daily-1-a");
    const routes = serve();
    const choices = {
      backup: "daily-1",
      excludedNamespaces: ["cache"],
      resources: ["deployments.apps"],
      excludedResources: ["pods"],
      volumeData: false,
    };
    routes["GET /api/runs"] = {
      body: [
        {
          id: "restore/default/web/daily-1-a",
          kind: "restore",
          namespace: "default",
          cluster: "web",
          what: "Restore from daily-1",
          state: "failed",
          finished: minutesAgo(3),
          error: "PartiallyFailed",
          restore: choices,
        },
      ],
    };
    const sent: unknown[] = [];
    routes["POST /api/clusters/default/web/restores"] = (body) => {
      sent.push(body);
      return { status: 201, body: { name: "daily-1-b", backup: "daily-1", phase: "New" } };
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await user.click(await screen.findByRole("button", { name: "Try again" }));
    await waitFor(() => expect(window.location.pathname).toBe("/clusters/default/web/backups"));
    expect(sent).toStrictEqual([choices]);
  });

  it("builds a failed template again with its choices and an upgrade again to its release, staying on the run", async () => {
    window.history.replaceState(null, "", "/runs/template");
    const routes = serve();
    const choices = {
      distribution: "talos",
      talosVersion: "v1.12.0",
      node: "pve1",
      storage: "local-lvm",
      importStorage: "local",
      bridge: "vmbr0",
    };
    routes["GET /api/runs"] = {
      body: [
        {
          id: "template",
          kind: "template",
          what: "Build template",
          state: "failed",
          error: "no storage",
          template: choices,
        },
        {
          id: "appliance-upgrade",
          kind: "appliance-upgrade",
          what: "Upgrade appliance to 0.3.1",
          state: "failed",
          release: "0.3.1",
        },
      ],
    };
    const sent: unknown[] = [];
    routes["POST /api/templates"] = (body) => {
      sent.push(body);
      return { status: 202, body: { user: "alice@pve", kind: "template", started: minutesAgo(0), state: "running" } };
    };
    routes["POST /api/appliance/upgrades"] = (body) => {
      sent.push(body);
      return { status: 202 };
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await user.click(await screen.findByRole("button", { name: "Try again" }));
    await waitFor(() => expect(sent).toStrictEqual([choices]));
    expect(window.location.pathname).toBe("/runs/template");

    window.history.pushState(null, "", "/runs/appliance-upgrade");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await expect(screen.findByRole("heading", { name: /^Upgrade appliance to 0\.3\.1/u })).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(sent).toStrictEqual([choices, { version: "0.3.1" }]));
    expect(window.location.pathname).toBe("/runs/appliance-upgrade");
  });

  it("names the busy clusters when a failed apply of the management cluster is tried again", async () => {
    window.history.replaceState(null, "", "/runs/management-cluster");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "management-cluster",
          kind: "management-cluster",
          action: "apply",
          what: "Apply management cluster",
          state: "failed",
          error: "timed out waiting for the API",
        },
      ],
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const again = await screen.findByRole("button", { name: "Try again" });
    const settings = { nodes: ["pve1"], namespaces: ["default"] };
    routes["GET /api/setup"] = { body: { settings, busyClusters: ["db", "web"] } };
    const sent: unknown[] = [];
    routes["POST /api/setup"] = (body) => {
      sent.push(body);
      return { status: 202, body: { user: "alice@pve", kind: "apply", started: minutesAgo(0), state: "running" } };
    };
    await user.click(again);
    const dialog = await screen.findByRole("dialog", { name: "Apply management cluster" });
    expect(within(dialog).getByText("Busy clusters: db, web. This may disturb them.")).toBeInTheDocument();
  });

  it("applies the management cluster again with its saved settings, asking no passphrase the appliance keeps", async () => {
    window.history.replaceState(null, "", "/runs/management-cluster");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "management-cluster",
          kind: "management-cluster",
          action: "apply",
          what: "Apply management cluster",
          state: "failed",
          error: "timed out waiting for the API",
        },
      ],
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const again = await screen.findByRole("button", { name: "Try again" });
    const settings = { nodes: ["pve1"], namespaces: ["default"] };
    routes["GET /api/setup"] = { body: { settings } };
    const sent: unknown[] = [];
    routes["POST /api/setup"] = (body) => {
      sent.push(body);
      return { status: 202, body: { user: "alice@pve", kind: "apply", started: minutesAgo(0), state: "running" } };
    };
    await user.click(again);
    const dialog = await screen.findByRole("dialog", { name: "Apply management cluster" });
    expect(within(dialog).queryByLabelText("State passphrase")).not.toBeInTheDocument();
    expect(within(dialog).queryByText(/Busy clusters/u)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(sent).toStrictEqual([{ settings, passphrase: "" }]);
    expect(window.location.pathname).toBe("/runs/management-cluster");
  });

  it("names the busy clusters when a failed restore of the management cluster is tried again", async () => {
    window.history.replaceState(null, "", "/runs/management-cluster");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "management-cluster",
          kind: "management-cluster",
          action: "etcd-restore",
          snapshot: "mgmt-20261030.db.age",
          what: "Restore management cluster etcd",
          state: "failed",
        },
      ],
    };
    routes["GET /api/appliance/etcd-backups/snapshots"] = {
      body: { snapshots: [{ name: "mgmt-20261030.db.age", time: minutesAgo(60) }] },
    };
    const sent: unknown[] = [];
    routes["POST /api/appliance/etcd-backups/snapshots/mgmt-20261030.db.age/restore"] = (body) => {
      sent.push(body);
      return {
        status: 202,
        body: { user: "alice@pve", kind: "etcd-restore", started: minutesAgo(0), state: "running" },
      };
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const again = await screen.findByRole("button", { name: "Try again" });
    routes["GET /api/setup"] = { body: { busyClusters: ["db", "web"] } };
    await user.click(again);
    const dialog = within(await screen.findByRole("dialog", { name: "Restore etcd snapshot" }));
    expect(dialog.getByText("Busy clusters: db, web. They lose their changes.")).toBeInTheDocument();
    expect(dialog.getByRole("button", { name: "Restore" })).toBeDisabled();
    await user.click(dialog.getByLabelText("Restore anyway"));
    await user.click(dialog.getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(sent).toStrictEqual([{ passphrase: "", confirm: true }]));
  });

  it("starts a failed restore of the management cluster again at once when no cluster is busy", async () => {
    window.history.replaceState(null, "", "/runs/management-cluster");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "management-cluster",
          kind: "management-cluster",
          action: "etcd-restore",
          snapshot: "mgmt-20261030.db.age",
          what: "Restore management cluster etcd",
          state: "failed",
        },
      ],
    };
    routes["GET /api/appliance/etcd-backups/snapshots"] = {
      body: { snapshots: [{ name: "mgmt-20261030.db.age", time: minutesAgo(60) }] },
    };
    const sent: unknown[] = [];
    routes["POST /api/appliance/etcd-backups/snapshots/mgmt-20261030.db.age/restore"] = (body) => {
      sent.push(body);
      return {
        status: 202,
        body: { user: "alice@pve", kind: "etcd-restore", started: minutesAgo(0), state: "running" },
      };
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const again = await screen.findByRole("button", { name: "Try again" });
    routes["GET /api/setup"] = { body: {} };
    await user.click(again);
    const dialog = within(await screen.findByRole("dialog", { name: "Restore etcd snapshot" }));
    expect(dialog.queryByText(/Busy clusters/u)).not.toBeInTheDocument();
    await user.click(dialog.getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(sent).toStrictEqual([{ passphrase: "", confirm: false }]));
  });

  it("says so when the snapshot a failed restore of the management cluster used is gone", async () => {
    window.history.replaceState(null, "", "/runs/management-cluster");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "management-cluster",
          kind: "management-cluster",
          action: "etcd-restore",
          snapshot: "mgmt-20261030.db.age",
          what: "Restore management cluster etcd",
          state: "failed",
        },
      ],
    };
    routes["GET /api/appliance/etcd-backups/snapshots"] = {
      body: { snapshots: [{ name: "mgmt-20261031.db.age", time: minutesAgo(60) }] },
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await user.click(await screen.findByRole("button", { name: "Try again" }));
    await expect(screen.findByText("Snapshot mgmt-20261030.db.age is no longer there.")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    routes["GET /api/appliance/etcd-backups/snapshots"] = {
      body: { snapshots: [{ name: "mgmt-20261030.db.age", time: minutesAgo(60) }] },
    };
    routes["GET /api/setup"] = { body: {} };
    await user.click(screen.getByRole("button", { name: "Try again" }));
    await expect(screen.findByRole("dialog", { name: "Restore etcd snapshot" })).resolves.toBeInTheDocument();
  });

  it("restores a cluster's etcd again only for those who may, once its name is typed", async () => {
    window.history.replaceState(null, "", "/runs/etcd-restore/default/web");
    const routes = serve();
    const failedRestore: RunInfo = {
      id: "etcd-restore/default/web",
      kind: "etcd-restore",
      namespace: "default",
      cluster: "web",
      what: "Restore etcd from s1.db.age",
      state: "failed",
      error: "the guest agent did not answer",
      snapshot: "s1.db.age",
    };
    routes["GET /api/runs"] = { body: [failedRestore] };
    renderOpen();
    await expect(screen.findByRole("heading", { name: /^Restore etcd from s1/u })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Try again" })).not.toBeInTheDocument();
  });

  it("restores a cluster's etcd again from the same snapshot once its name is typed", async () => {
    window.history.replaceState(null, "", "/runs/etcd-restore/default/web");
    const routes = serve();
    const web = { ...base, allowed: { change: true, kubeconfig: true } };
    routes["GET /api/clusters"] = { body: [web] };
    routes["GET /api/clusters/default/web"] = { body: web };
    routes["GET /api/runs"] = {
      body: [
        {
          id: "etcd-restore/default/web",
          kind: "etcd-restore",
          namespace: "default",
          cluster: "web",
          what: "Restore etcd from s1.db.age",
          state: "failed",
          snapshot: "s1.db.age",
        },
      ],
    };
    routes["GET /api/clusters/default/web/etcd-snapshots"] = {
      body: {
        enabled: true,
        requested: false,
        automatic: true,
        snapshots: [{ name: "s1.db.age", time: minutesAgo(90) }],
      },
    };
    const sent: unknown[] = [];
    routes["POST /api/clusters/default/web/etcd-restores"] = (body) => {
      sent.push(body);
      return { status: 202 };
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await user.click(await screen.findByRole("button", { name: "Try again" }));
    const dialog = await screen.findByRole("dialog", { name: /^Restore etcd from/u });
    const restore = within(dialog).getByRole("button", { name: "Restore" });
    expect(restore).toBeDisabled();
    await user.type(within(dialog).getByLabelText("Confirm name"), "web");
    await user.click(restore);
    await waitFor(() => expect(sent).toStrictEqual([{ snapshot: "s1.db.age", confirm: "web" }]));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("shows the controller's events of an etcd restore since it started", async () => {
    window.history.replaceState(null, "", "/runs/etcd-restore/default/web");
    const routes = serve();
    const started = minutesAgo(20);
    routes["GET /api/runs"] = {
      body: [
        {
          id: "etcd-restore/default/web",
          kind: "etcd-restore",
          namespace: "default",
          cluster: "web",
          what: "Restore etcd from s1.db.age",
          state: "failed",
          started,
          eventsSince: started,
          error: "the guest agent did not answer",
          snapshot: "s1.db.age",
        },
      ],
    };
    const event = (minutes: number, message: string, action: string) => ({
      source: "management",
      type: "Normal",
      reason: "EtcdRestore",
      message,
      object: "Cluster web",
      count: 1,
      last: minutesAgo(minutes),
      action,
    });
    routes[`GET /api/clusters/default/web/events?since=${encodeURIComponent(started)}`] = {
      body: [
        event(10, "restore from s1.db.age: fetching the snapshot", "RestoreEtcd"),
        event(5, "snapshot taken", "SnapshotEtcd"),
        event(2, "restore from s1.db.age: stopping etcd", "RestoreEtcd"),
      ],
    };
    renderOpen();
    const log = await screen.findByRole("table", { name: "Events" });
    const text = log.textContent;
    expect(text).toMatch(
      /Cluster webrestore from s1\.db\.age: fetching the snapshot.*Cluster webrestore from s1\.db\.age: stopping etcd$/u,
    );
    expect(text).not.toContain("snapshot taken");
  });

  it("shows the end of a finished restore's log to those who may read the cluster's logs", async () => {
    window.history.replaceState(null, "", "/runs/restore/default/web/daily-1-a");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "restore/default/web/daily-1-a",
          kind: "restore",
          namespace: "default",
          cluster: "web",
          what: "Restore from daily-1",
          state: "failed",
          finished: minutesAgo(8),
          error: "Velero could not restore 2 items",
        },
      ],
    };
    routes["GET /api/clusters/default/web/restores/daily-1-a/log"] = {
      body: { lines: ['level=info msg="restoring shop"', 'level=error msg="widgets.example.org: no such kind"'] },
    };
    const { unmount } = renderOpen();
    await expect(screen.findByRole("heading", { name: /^Restore from daily-1/u })).resolves.toBeInTheDocument();
    expect(screen.queryByLabelText("Log")).not.toBeInTheDocument();
    unmount();

    routes["GET /api/clusters"] = {
      body: [{ ...base, allowed: { change: true, kubeconfig: true } }, ...fleet.slice(1)],
    };
    renderOpen();
    await expect(screen.findByLabelText("Log")).resolves.toHaveTextContent(
      'level=info msg="restoring shop" level=error msg="widgets.example.org: no such kind"',
    );
  });

  it("follows a change made here by its steps, in place of the cluster's standing", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    routes["GET /api/runs"] = {
      body: [
        {
          id: "change/default/db",
          kind: "change",
          namespace: "default",
          cluster: "db",
          what: "Change cluster",
          state: "running",
          by: "dev@pve",
          started: minutesAgo(6),
          phase: "Replace control planes: 1 of 3 replaced",
          settings: ["version", "podSecurity"],
          steps: [
            { name: "Accepted", state: "done" },
            { name: "Start rollout", state: "done" },
            { name: "Replace control planes", state: "running", detail: "1 of 3 replaced" },
            { name: "Cluster ready", state: "waiting" },
          ],
        },
      ],
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const runs = within(await screen.findByRole("complementary", { name: "Runs" }));
    const change = await runs.findByRole("link", { name: /^db Change/u });
    expect(change).toHaveTextContent(
      "dbChange Kubernetes version, Pod securityReplace control planes: 1 of 3 replaced",
    );
    expect(runs.queryByRole("link", { name: /Upgrading to/u })).not.toBeInTheDocument();

    await user.click(change);
    await expect(
      screen.findByRole("heading", { name: /^Change Kubernetes version, Pod security/u }),
    ).resolves.toBeInTheDocument();
    expect(
      within(screen.getByRole("list", { name: "Steps" }))
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toStrictEqual([
      "AcceptedDone",
      "Start rolloutDone",
      "Replace control planesRunning1 of 3 replaced",
      "Cluster readyWaiting",
    ]);
    expect(screen.getByText("by dev@pve")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open cluster" })).toHaveAttribute("href", "/clusters/default/db");
  });

  it("filters, groups and sorts the fleet list, and keeps the view in the address", async () => {
    window.history.replaceState(null, "", "/");
    serve();
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await waitFor(() => expect(names()).toStrictEqual(["edge", "ci", "db", "web"]));

    await user.click(screen.getByRole("button", { name: "Cluster" }));
    expect(names()).toStrictEqual(["ci", "db", "edge", "web"]);
    expect(screen.getByRole("columnheader", { name: /Cluster/u })).toHaveAttribute("aria-sort", "ascending");
    await user.click(screen.getByRole("button", { name: /Cluster/u }));
    expect(names()).toStrictEqual(["web", "edge", "db", "ci"]);
    expect(window.location.search).toBe("?sort=name&order=desc");

    const show = within(screen.getByRole("group", { name: "Show" }));
    await user.click(show.getByRole("button", { name: "In progress 2" }));
    expect(names()).toStrictEqual(["db", "ci"]);

    await user.click(show.getByRole("button", { name: "All 4" }));
    await user.type(screen.getByLabelText("Name, state, node"), "upgrading");
    expect(names()).toStrictEqual(["db"]);
    await user.clear(screen.getByLabelText("Name, state, node"));
    await user.type(screen.getByLabelText("Name, state, node"), "dge");
    expect(names()).toStrictEqual(["edge"]);
    expect(screen.getByText("1 of 4")).toBeInTheDocument();
    expect(screen.getByText("1 of 4 clusters").tagName).toBe("OUTPUT");
    await user.type(screen.getByLabelText("Name, state, node"), "zz");
    expect(screen.getByText("No clusters match")).toBeInTheDocument();
    expect(screen.getByText("0 of 4 clusters").tagName).toBe("OUTPUT");
    await user.click(screen.getByRole("button", { name: "Clear filter" }));
    expect(names()).toHaveLength(4);
    expect(window.location.search).toBe("?sort=name&order=desc");
  });

  it("draws a long fleet a page at a time", async () => {
    window.history.replaceState(null, "", "/clusters");
    const routes = serve();
    const many = Array.from({ length: 250 }, (_, i) => ({ ...base, name: `c${String(i).padStart(3, "0")}` }));
    routes["GET /api/clusters"] = { body: many };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const table = await screen.findByRole("table");
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(101));
    await user.click(screen.getByRole("button", { name: "Show 100 more" }));
    expect(within(table).getAllByRole("row")).toHaveLength(201);
    await user.click(screen.getByRole("button", { name: "Show 50 more" }));
    expect(within(table).getAllByRole("row")).toHaveLength(251);
    expect(within(table).getAllByRole("row").at(-1)).toHaveTextContent("c249");
    expect(screen.queryByRole("button", { name: /^Show \d+ more$/u })).not.toBeInTheDocument();
  });

  it("watches for the end of the table in the box that scrolls it up and down, not the one beside it", () => {
    const page = document.createElement("div");
    page.style.overflowY = "auto";
    Object.defineProperty(page, "scrollHeight", { value: 4000 });
    Object.defineProperty(page, "clientHeight", { value: 900 });
    const sideways = document.createElement("div");
    sideways.style.overflowX = "auto";
    sideways.style.overflowY = "auto";
    Object.defineProperty(sideways, "scrollHeight", { value: 3000 });
    Object.defineProperty(sideways, "clientHeight", { value: 3000 });
    const end = document.createElement("div");
    sideways.append(end);
    page.append(sideways);
    document.body.append(page);
    expect(scrollerOf(end)).toBe(page);
    page.remove();
  });

  it("marks a cluster's tabs that hold something to look at, keeping the tabs' names", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    const failing = {
      ...base,
      machines: [{ name: "web-w-9", role: "worker" as const, phase: "Failed", ready: false, created: minutesAgo(9) }],
    };
    routes["GET /api/clusters/default/web"] = { body: failing };
    routes["GET /api/fleet/health"] = {
      body: [
        {
          namespace: "default",
          name: "web",
          read: minutesAgo(0),
          verdict: "degraded",
          attention: [
            { severity: "warning", section: "addons", what: "Add-on ingress: pending-install" },
            { severity: "progress", section: "addons", what: "Add-on x installing" },
          ],
          more: 1,
          problems: 2,
        },
      ],
    };
    renderOpen();
    const tabs = within(await screen.findByRole("navigation", { name: "web's views" }));
    await waitFor(() => expect(tabs.getByRole("link", { name: "Health" })).toHaveAccessibleDescription("2 to look at"));
    expect(tabs.getByRole("link", { name: "Machines" })).toHaveAccessibleDescription("1 failed");
    expect(tabs.getByRole("link", { name: "Summary" })).not.toHaveAttribute("aria-describedby");
    // Only the count shows on a tab, so a shortcut key never reads as a second count.
    const health = tabs.getByRole("link", { name: "Health" });
    expect(health.querySelector("kbd")).toBeNull();
    expect(health.lastElementChild).toHaveTextContent("2");
    expect(health.lastElementChild?.tagName).toBe("SPAN");

    // The worst of it shows on every view but Health, which lists it all.
    const strip = within(screen.getByRole("region", { name: "Needs attention" }));
    expect(strip.getByText("Add-on ingress: pending-install")).toHaveClass("status-warning");
    expect(strip.getByRole("link", { name: "Health, 1 more" })).toHaveAttribute("href", "/clusters/default/web/health");
    const user = userEvent.setup({ delay: null });
    await user.click(tabs.getByRole("link", { name: "Health" }));
    expect(screen.queryByRole("region", { name: "Needs attention" })).not.toBeInTheDocument();
  });

  it("leads from what needs attention to where it is acted on: the machine's row, or the backups", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    const failing = {
      ...base,
      machines: [
        { name: "web-w-1", role: "worker" as const, phase: "Running", ready: true, created: minutesAgo(9) },
        { name: "web-w-2", role: "worker" as const, phase: "Running", ready: false, created: minutesAgo(9) },
      ],
    };
    routes["GET /api/clusters/default/web"] = { body: failing };
    const found = (attention: unknown[]) => ({
      body: [{ namespace: "default", name: "web", read: minutesAgo(0), verdict: "degraded", attention }],
    });
    routes["GET /api/fleet/health"] = found([
      { severity: "error", section: "nodes", what: "Worker web-w-2 failed health check", machine: "web-w-2" },
    ]);
    const user = userEvent.setup({ delay: null });
    const { unmount } = renderOpen();
    const strip = within(await screen.findByRole("region", { name: "Needs attention" }));
    expect(strip.queryByRole("link", { name: "Health" })).not.toBeInTheDocument();
    await user.click(strip.getByRole("link", { name: "Machine" }));
    expect(window.location.pathname + window.location.search).toBe("/clusters/default/web/machines?machine=web-w-2");
    const row = await screen.findByRole("row", { name: /^web-w-2/u });
    expect(row).toHaveAttribute("aria-current", "true");
    expect(screen.getByRole("row", { name: /^web-w-1/u })).not.toHaveAttribute("aria-current");
    unmount();

    window.history.replaceState(null, "", "/clusters/default/web");
    routes["GET /api/fleet/health"] = found([{ severity: "error", section: "backups", what: "Last backup failed" }]);
    renderOpen();
    // The page shows the health the tab kept first, then this read's.
    await waitFor(() =>
      expect(
        within(screen.getByRole("region", { name: "Needs attention" })).getByRole("link", { name: "Backups" }),
      ).toHaveAttribute("href", "/clusters/default/web/backups"),
    );
    const backups = within(screen.getByRole("region", { name: "Needs attention" }));
    expect(backups.queryByRole("link", { name: "Health" })).not.toBeInTheDocument();
  });

  it("says on a cluster's page that it does not answer", async () => {
    window.history.replaceState(null, "", "/clusters/default/web/options");
    const routes = serve();
    routes["GET /api/fleet/health"] = {
      body: [
        {
          namespace: "default",
          name: "web",
          read: minutesAgo(0),
          verdict: "unreachable",
          workload: "The API server does not answer.",
          attention: [],
        },
      ],
    };
    renderOpen();
    const strip = within(await screen.findByRole("region", { name: "Needs attention" }));
    expect(strip.getByText("Unreachable")).toHaveClass("status-error");
    expect(strip.getByText("The API server does not answer.")).toBeInTheDocument();
  });

  it("shows a stalled change with what holds it up, and a stalled creation beside it", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    const why = "no machine has become ready since 2026-10-28T09:01:00Z; db-cp-4: VM template not found";
    routes["GET /api/clusters"] = {
      body: [base, { ...upgrading, stalled: why }, failedTalos, { ...creating, stalled: "ci-cp-1: no IP address" }],
    };
    routes["GET /api/runs"] = {
      body: [
        {
          id: "change/default/db",
          kind: "change",
          namespace: "default",
          cluster: "db",
          what: "Change the cluster",
          state: "stalled",
          started: minutesAgo(40),
          phase: "Replace the control-plane machines: 0 of 3",
          settings: ["version"],
          error: why,
          steps: [{ name: "Replace the control-plane machines", state: "running", detail: "0 of 3" }],
        },
      ],
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    const runs = within(await screen.findByRole("complementary", { name: "Runs" }));
    const stalledRuns = within(await runs.findByRole("region", { name: "Runs stalled" }));
    await waitFor(() => expect(stalledRuns.getAllByRole("link")).toHaveLength(2));
    // What holds a run up stays on its page, out of the narrow column.
    expect(stalledRuns.getByRole("link", { name: /^ci/u })).toHaveTextContent("Machines stuck for 20 minutes");
    const change = stalledRuns.getByRole("link", { name: /^db Change/u });
    expect(change).not.toHaveTextContent("VM template not found");

    await user.click(change);
    await expect(screen.findByText("Stalled", { selector: ".status" })).resolves.toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(`Held up by${why}`);
  });

  it("shows on the cluster's page the error the controller met and machines that are stuck", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    routes["GET /api/clusters/default/web"] = {
      body: {
        ...base,
        controllerError: "creating the cluster's Proxmox VE objects: no space",
        stalled: "web-w-3: no IP address",
      },
    };
    renderOpen();
    const failing = await screen.findByText("Controller error");
    expect(failing.closest(".error")).toHaveTextContent("creating the cluster's Proxmox VE objects: no space");
    const stuck = screen.getByText("Machines stuck for 20 minutes").closest(".warning");
    expect(stuck).toHaveTextContent("web-w-3: no IP address");
  });

  it("counts stalled runs beside running ones above the runs", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    routes["GET /api/clusters"] = { body: [base, { ...creating, stalled: "ci-cp-1: no IP address" }] };
    renderOpen();
    const runs = await screen.findByRole("complementary", { name: "Runs" });
    await waitFor(() =>
      expect(within(runs).getByRole("heading", { level: 2 })).toHaveTextContent("Runs 0 running, 1 stalled"),
    );
  });

  it("moves a cluster its health page finds trouble in to those needing you, linked to that page", async () => {
    window.history.replaceState(null, "", "/clusters/default/db");
    const routes = serve();
    routes["GET /api/fleet/health"] = {
      body: [
        {
          namespace: "default",
          name: "web",
          read: minutesAgo(0),
          verdict: "degraded",
          attention: [{ severity: "error", section: "nodes", what: "Pod shop/api: CrashLoopBackOff" }],
        },
      ],
    };
    renderOpen();
    const rail = await screen.findByRole("navigation", { name: "Clusters" });
    await waitFor(() =>
      expect(within(within(rail).getByRole("region", { name: "Needs you" })).getAllByRole("link")).toHaveLength(2),
    );
    const web = within(rail).getByRole("link", { name: /^web Pod shop/u });
    expect(web).toHaveAttribute("href", "/clusters/default/web/health");

    // The list says what the rail says, not that Cluster API finds the cluster available.
    window.history.pushState(null, "", "/");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await expect(
      within(screen.getByRole("main")).findByText("Pod shop/api: CrashLoopBackOff"),
    ).resolves.toBeInTheDocument();
    const row = within(screen.getByRole("main")).getByRole("row", { name: /^web/u });
    expect(within(row).getByText("Degraded")).toBeInTheDocument();
    expect(within(row).queryByText("Available")).not.toBeInTheDocument();
  });

  it("badges a cluster as the rail places it, also where its controller fails or a change is under way", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    const rolling = { ...base, name: "shop", workers: { ...base.workers, upToDate: 1 } };
    routes["GET /api/clusters"] = {
      body: [{ ...base, controllerError: "Proxmox VE task UPID:pve1 failed: no space" }, rolling],
    };
    renderOpen();
    const main = await screen.findByRole("main");
    const web = await within(main).findByRole("row", { name: /^web/u });
    expect(within(web).getByText("Error")).toBeInTheDocument();
    expect(within(web).queryByText("Available")).not.toBeInTheDocument();
    const shop = within(main).getByRole("row", { name: /^shop/u });
    expect(within(shop).getByText("Updating")).toBeInTheDocument();
    expect(within(shop).queryByText("Available")).not.toBeInTheDocument();
  });

  it("goes anywhere from the palette, by a few letters typed", async () => {
    window.history.replaceState(null, "", "/");
    serve();
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findAllByRole("link", { name: /^db/u });

    await user.keyboard("{Control>}k{/Control}");
    const palette = screen.getByRole("dialog", { name: "Go to or run" });
    const field = within(palette).getByRole("combobox");
    expect(field).toHaveFocus();
    await user.type(field, "db opt");
    expect(within(palette).getAllByRole("option")[0]).toHaveTextContent("db: Options");
    expect(within(palette).getByText(/^\d+ (?:match|matches)$/u).tagName).toBe("OUTPUT");
    await user.type(field, "zzzz");
    expect(within(palette).getByText("No matches").tagName).toBe("OUTPUT");
    await user.clear(field);
    await user.type(field, "db opt");
    await user.keyboard("{Enter}");

    expect(window.location.pathname).toBe("/clusters/default/db/options");
    expect(screen.queryByRole("dialog", { name: "Go to or run" })).not.toBeInTheDocument();
  });

  it("reads four clusters' machines at a time for search, and stops on close", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    const more = Array.from(["a1", "a2", "a3", "a4", "a5", "a6"], (name) => ({ ...base, name }));
    routes["GET /api/clusters"] = { body: [...fleet, ...more] };
    for (const c of more) {
      routes[`GET /api/clusters/default/${c.name}`] = held().route;
    }
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findAllByRole("link", { name: /^db/u });

    await user.keyboard("{Control>}k{/Control}");
    await waitFor(() => expect(machineReads()).toHaveLength(4));
    fireEvent(screen.getByRole("dialog", { name: "Go to or run" }), new Event("cancel", { cancelable: true }));

    expect(machineReads().map((s) => s?.aborted)).toStrictEqual([true, true, true, true]);
  });

  it("finds a machine by address and VM ID, and a Proxmox VE node by name", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    const [first] = fleet;
    const name = String(first?.name);
    routes["GET /api/clusters"] = { body: [{ ...first, hosts: ["pve3"] }, ...fleet.slice(1)] };
    routes[`GET /api/clusters/default/${name}`] = {
      body: {
        ...first,
        machines: [{ name: "worker-x1", role: "worker", vmid: 4711, addresses: ["192.0.2.77"], phase: "Running" }],
      },
    };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findAllByRole("link", { name: /^db/u });

    await user.keyboard("{Control>}k{/Control}");
    const palette = screen.getByRole("dialog", { name: "Go to or run" });
    const field = within(palette).getByRole("combobox");
    expect(within(palette).queryByRole("option", { name: /worker-x1/u })).not.toBeInTheDocument();
    const found = async (query: string): Promise<void> => {
      await user.clear(field);
      await user.type(field, query);
      await expect(within(palette).findByRole("option", { name: /worker-x1/u })).resolves.toBeInTheDocument();
    };
    await found("192.0.2.77");
    await found("4711");
    await user.clear(field);
    await user.type(field, "pve3");
    expect(within(palette).getByRole("option")).toHaveTextContent(`pve3: ${name} machines`);
    await user.clear(field);
    await user.type(field, "4711");
    await user.keyboard("{Enter}");
    expect(window.location.pathname + window.location.search).toBe(
      `/clusters/default/${name}/machines?machine=worker-x1`,
    );
  });

  it("starts a cluster's actions from the palette, only those the user may", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    serve();
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findAllByRole("link", { name: /^db/u });

    await user.keyboard("{Control>}k{/Control}");
    let palette = screen.getByRole("dialog", { name: "Go to or run" });
    await user.type(within(palette).getByRole("combobox"), "db upgr");
    expect(within(palette).getAllByRole("option")[0]).toHaveTextContent("db: Upgrade");
    await user.keyboard("{Enter}");
    const upgrade = await screen.findByRole("dialog", { name: "Upgrade db" });
    expect(window.location.pathname).toBe("/clusters/default/db");
    expect(window.location.search).toBe("");
    await user.click(within(upgrade).getByRole("button", { name: "Cancel" }));

    // Without the kubeconfig privilege there is no download to offer, nor to start from the address.
    await user.keyboard("{Control>}k{/Control}");
    palette = screen.getByRole("dialog", { name: "Go to or run" });
    await user.type(within(palette).getByRole("combobox"), "kubeconfig");
    expect(within(palette).queryByRole("option", { name: /Download kubeconfig/u })).not.toBeInTheDocument();
    await user.keyboard("{Escape}");
    window.history.replaceState(null, "", "/clusters/default/web?do=kubeconfig");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await waitFor(() => expect(window.location.search).toBe(""));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("lists each palette entry once, ranked by match, with the actions that are off shown with their reason", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    const routes = serve();
    const blocked = { scale: { why: "Template build under way", link: "/runs/template" } };
    routes["GET /api/clusters"] = { body: fleet.map((c) => ({ ...c, blocked })) };
    for (const c of fleet) {
      routes[`GET /api/clusters/default/${c.name}`] = { body: { ...c, blocked } };
    }
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findAllByRole("link", { name: /^db/u });

    await user.keyboard("{Control>}k{/Control}");
    const palette = screen.getByRole("dialog", { name: "Go to or run" });
    await user.type(within(palette).getByRole("combobox"), "web");
    const options = within(palette).getAllByRole("option");
    const labels = options.map((o) => o.textContent);
    expect(new Set(labels).size).toBe(labels.length);
    const off = options.map((o) => o.getAttribute("aria-disabled") === "true");
    expect(off).toContain(true);
    // With a query the entries rank by match, so the open cluster's come first even when they are off.
    expect(labels[0]).toMatch(/^web/u);
    expect(within(palette).getAllByText("Template build under way").length).toBeGreaterThan(0);
  });

  it("opens each of Administration's pages from the palette, for those who may set Kubehenge up", async () => {
    window.history.replaceState(null, "", "/");
    const routes = serve();
    routes["GET /api/setup"] = { body: { appliance: true, ready: true, allowed: true } };
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findByRole("link", { name: "Administration" });

    await user.keyboard("{Control>}k{/Control}");
    const palette = screen.getByRole("dialog", { name: "Go to or run" });
    await user.type(within(palette).getByRole("combobox"), "adm temp");
    expect(within(palette).getAllByRole("option")[0]).toHaveTextContent("Administration: Templates");
    await user.keyboard("{Enter}");
    expect(window.location.pathname).toBe("/administration/templates");
    expect(screen.getByRole("link", { name: "Administration" })).toHaveAttribute("aria-current", "page");
  });

  it("answers single keys outside fields: a cluster's views, the next cluster, the keys", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    serve();
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findByRole("heading", { name: /web/u });
    await waitFor(() =>
      expect(within(screen.getByRole("navigation", { name: "Clusters" })).getAllByRole("link")).toHaveLength(4),
    );

    await user.keyboard("3");
    expect(window.location.pathname).toBe("/clusters/default/web/machines");
    expect(screen.getByRole("link", { name: "Machines" })).toHaveAttribute("aria-current", "page");

    // web is the last in the rail's order, so the next one is the first, kept on the same view.
    await user.keyboard("]");
    expect(window.location.pathname).toBe("/clusters/default/edge/machines");

    // Leaving the page takes two keys, so a stray one does nothing.
    await user.keyboard("c");
    expect(window.location.pathname).toBe("/clusters/default/edge/machines");

    await user.keyboard("?");
    const keys = screen.getByRole("dialog", { name: "Keyboard shortcuts" });
    expect(within(keys).getByRole("rowheader", { name: "]" })).toBeInTheDocument();
    expect(within(keys).getByRole("rowheader", { name: "G C" })).toBeInTheDocument();
    // Keys pressed with a dialog open belong to the dialog.
    await user.keyboard("1");
    expect(window.location.pathname).toBe("/clusters/default/edge/machines");
    await user.click(within(keys).getByRole("button", { name: "Done" }));

    await user.keyboard("{Control>}k{/Control}");
    await user.type(screen.getByRole("combobox"), "c");
    expect(window.location.pathname).toBe("/clusters/default/edge/machines");
  });

  it("leaves the page only on two-key sequences", async () => {
    window.history.replaceState(null, "", "/clusters/default/web");
    serve();
    const user = userEvent.setup({ delay: null });
    renderOpen();
    await screen.findByRole("heading", { name: /web/u });
    await user.keyboard("c");
    expect(window.location.pathname).toBe("/clusters/default/web");
    // A first key that starts no sequence leaves the next key to itself.
    await user.keyboard("x3");
    expect(window.location.pathname).toBe("/clusters/default/web/machines");
    await user.keyboard("gc");
    expect(window.location.pathname).toBe("/");
  });
});
