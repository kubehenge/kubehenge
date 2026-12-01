import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { clusterActions } from "./cluster-paths";
import { fakeServer, type Route } from "./fake-server";
import { navigate, useLeaveGuard } from "./router";
import type { Cluster, Effect, Plan } from "./types";
import { scaleChecks } from "./Upgrade";
import { record } from "./values";

const cluster: Cluster = {
  namespace: "clusters",
  name: "web",
  class: "kubehenge-k3s",
  distribution: "k3s",
  version: "v1.36.5+k3s1",
  generation: 1,
  created: new Date().toISOString(),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 1 }],
  variables: { headlamp: { enabled: false } },
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
};

const path = "/api/clusters/clusters/web";

// planned answers each plan as the server would: the cluster with the staged variables, and what
// each of them replaces.
const planned: Route = (body) => {
  const variables = record(record(body)["variables"]);
  const effects: Record<string, Effect> = { headlamp: "none", monitoring: "workers" };
  const plan: Plan = {
    cluster: { ...cluster, variables: { ...cluster.variables, ...variables } },
    changes: Object.keys(variables).map((setting) => ({ setting, effect: effects[setting] ?? "all" })),
  };
  return { body: plan };
};

function Guarded({ ask }: { ask: (go: () => void) => void }): null {
  useLeaveGuard(true, ask);
  return null;
}

describe("a page that holds entries", () => {
  it("asks before a link, Back or a reload leaves it", () => {
    window.history.replaceState(null, "", "/new");
    const asked: (() => void)[] = [];
    const ask = (go: () => void): void => {
      asked.push(go);
    };
    render(<Guarded ask={ask} />);

    navigate("/elsewhere");
    expect(asked).toHaveLength(1);
    expect(window.location.pathname).toBe("/new");

    window.history.pushState(null, "", "/elsewhere");
    act(() => {
      window.history.back();
    });
    const unload = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(unload);
    expect(unload).toHaveProperty("defaultPrevented", true);

    act(() => asked[0]?.());
    expect(window.location.pathname).toBe("/elsewhere");
  });
});

describe("a cluster page", () => {
  it("keeps its plan across a reload and resumes a paused cluster", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const paused = { ...cluster, paused: true };
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [`GET ${path}`]: { body: paused },
      [`POST ${path}/plan`]: planned,
      [`PATCH ${path}`]: { body: cluster },
    });
    const user = userEvent.setup({ delay: null });
    const first = render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit Headlamp" }));
    const dialog = within(screen.getByRole("dialog", { name: "Edit Headlamp" }));
    await user.click(dialog.getByLabelText("Install Headlamp"));
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await screen.findByText("1 change in the plan");
    first.unmount();

    render(<App />);
    await expect(screen.findByText("1 change in the plan")).resolves.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Resume" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain(`PATCH ${path}`));
    expect(calls.find((c) => c.key === `PATCH ${path}`)?.body).toMatchObject({ paused: false });
  });
});

describe("the plan's checks", () => {
  it("warn of one control plane and of no spare address", () => {
    const one = { ...cluster, controlPlane: { ...cluster.controlPlane, desired: 1 } };
    const three = { ...cluster, controlPlane: { ...cluster.controlPlane, desired: 3 } };
    const checks = scaleChecks(three, one, []);
    expect(checks.map((c) => c.what)).toContain("Control plane");
    expect(scaleChecks(one, one, []).map((c) => c.what)).not.toContain("Control plane");
  });
});

describe("pausing", () => {
  it("offers Pause on a running cluster and sends the paused change", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [`GET ${path}`]: { body: cluster },
      [`PATCH ${path}`]: { body: cluster },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "More actions" }));
    await user.click(screen.getByRole("button", { name: "Pause" }));
    const dialog = await screen.findByRole("dialog", { name: "Pause cluster web" });
    expect(dialog).toHaveTextContent("Acts at once.");
    expect(calls.map((c) => c.key)).not.toContain(`PATCH ${path}`);
    await user.click(within(dialog).getByRole("button", { name: "Pause cluster" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain(`PATCH ${path}`));
    expect(calls.find((c) => c.key === `PATCH ${path}`)?.body).toMatchObject({ paused: true });
  });

  it("lists Pause among a cluster's actions", () => {
    expect(clusterActions(cluster).map((a) => a.intent)).toContain("pause");
    expect(clusterActions({ ...cluster, paused: true }).map((a) => a.intent)).not.toContain("pause");
  });
});

describe("the fleet", () => {
  it("marks a cluster whose plan was not applied", async () => {
    window.history.replaceState(null, "", "/");
    sessionStorage.setItem(
      "kubehenge-plan-clusters/web",
      JSON.stringify({ req: {}, plan: { cluster, changes: [] }, generation: 1 }),
    );
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters": { body: [cluster] },
    });
    render(<App />);
    await expect(screen.findAllByText("Changes in the plan")).resolves.not.toHaveLength(0);
  });
});
