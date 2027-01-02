import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { EtcdDialog } from "./EtcdSize";
import { acceptProblems, fakeServer, type Route } from "./fake-server";
import { merged } from "./Staging";
import type { Cluster, Effect, Plan } from "./types";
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

const planned: Route = (body) => {
  const variables = record(record(body)["variables"]);
  const effects: Record<string, Effect> = { headlamp: "none", monitoring: "workers" };
  const plan: Plan = {
    cluster: { ...cluster, variables: { ...cluster.variables, ...variables } },
    changes: Object.keys(variables).map((setting) => ({ setting, effect: effects[setting] ?? "all" })),
  };
  return { body: plan };
};

const patched = (calls: ReturnType<typeof fakeServer>): (string | null)[] =>
  calls.filter((c) => c.key === `PATCH ${path}`).map((c) => c.headers.get("X-Kubehenge-Generation"));

const close = vi.fn<() => void>();

describe("a cluster changed while a dialog is open", () => {
  const opened: Cluster = { ...cluster, variables: { etcd: { quotaGiB: 8 } } };
  const typed = async (
    now: Cluster,
  ): Promise<{ calls: ReturnType<typeof fakeServer>; user: ReturnType<typeof userEvent.setup> }> => {
    const calls = fakeServer({ [`PATCH ${path}`]: { body: now } });
    const user = userEvent.setup({ delay: null });
    const shown = render(<EtcdDialog cluster={opened} onClose={close} />);
    await user.clear(screen.getByLabelText("Database limit (GiB)"));
    await user.type(screen.getByLabelText("Database limit (GiB)"), "4");
    shown.rerender(<EtcdDialog cluster={now} onClose={close} />);
    await user.click(screen.getByRole("button", { name: "Add to plan", hidden: true }));
    return { calls, user };
  };

  it("is not overwritten without saying so, and takes the next press", async () => {
    const { calls, user } = await typed({ ...opened, generation: 2, variables: { etcd: { quotaGiB: 6 } } });
    await expect(screen.findByRole("alert", { hidden: true })).resolves.toHaveTextContent(
      "The cluster changed meanwhile. Press again to use yours.",
    );
    expect(patched(calls)).toStrictEqual([]);
    expect(screen.getByLabelText("Database limit (GiB)")).toHaveValue(4);
    await user.click(screen.getByRole("button", { name: "Add to plan", hidden: true }));
    await waitFor(() => expect(patched(calls)).toStrictEqual(["2"]));
  });

  it("takes the first press where the dialog's settings are untouched", async () => {
    const { calls } = await typed({ ...opened, generation: 2, paused: true });
    await waitFor(() => expect(patched(calls)).toStrictEqual(["2"]));
  });
});

const meanwhile = async (
  theirs: Partial<Cluster>,
): Promise<{ calls: ReturnType<typeof fakeServer>; user: ReturnType<typeof userEvent.setup> }> => {
  window.history.replaceState(null, "", "/clusters/clusters/web/options");
  let shown = cluster;
  let patches = 0;
  const routes: Record<string, Route> = {
    "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
    "GET /api/runs": { body: [] },
    "GET /api/clusters": { body: [] },
    "GET /api/classes": { body: [] },
    "GET /api/fleet/health": { body: [] },
    [`GET ${path}`]: () => ({ body: shown }),
    [`POST ${path}/plan`]: planned,
    [`PATCH ${path}`]: () => {
      patches++;
      return patches > 1
        ? { body: shown }
        : { status: 412, body: { error: "the cluster changed meanwhile; reload and try again" } };
    },
  };
  const calls = fakeServer(routes);
  const user = userEvent.setup({ delay: null });
  render(<App />);

  await user.click(await screen.findByRole("switch", { name: "Headlamp" }));
  await user.click(
    within(await screen.findByRole("dialog", { name: "Edit Headlamp" })).getByRole("button", { name: "Add to plan" }),
  );
  await screen.findByRole("region", { name: "Plan" });
  shown = { ...cluster, ...theirs, generation: 2 };
  await user.click(screen.getByRole("button", { name: "Review plan" }));
  await acceptProblems(user);
  await user.click(within(screen.getByRole("dialog", { name: "Review plan" })).getByRole("button", { name: "Apply" }));
  return { calls, user };
};

async function stricterPlan(podCheck: object) {
  window.history.replaceState(null, "", "/clusters/clusters/web");
  const after: Cluster = {
    ...cluster,
    variables: { ...cluster.variables, podSecurity: { admission: "restricted" } },
  };
  const calls = fakeServer({
    "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
    [`GET ${path}`]: { body: cluster },
    [`PATCH ${path}`]: { body: after },
    [`GET ${path}/pod-security-check`]: { body: podCheck },
    [`POST ${path}/plan`]: {
      body: {
        cluster: after,
        changes: [{ setting: "podSecurity", effect: "control-plane" }],
        warnings: ["Pods: 1 would be refused: shop/web-1", "Running pods were not checked"],
      },
    },
  });
  const user = userEvent.setup({ delay: null });
  render(<App />);
  await user.click(await screen.findByRole("button", { name: "Scale" }));
  const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
  await user.clear(dialog.getByLabelText("Workers"));
  await user.type(dialog.getByLabelText("Workers"), "6");
  await user.click(dialog.getByRole("button", { name: "Add to plan" }));
  await user.click(await screen.findByRole("button", { name: "Review plan" }));
  return { user, calls, plan: within(screen.getByRole("dialog", { name: "Review plan" })) };
}

describe("staged changes", () => {
  it("wait in the bar until their plan is reviewed and applied together", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [`GET ${path}`]: { body: cluster },
      [`POST ${path}/plan`]: planned,
      [`PATCH ${path}`]: { body: cluster },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("switch", { name: "Headlamp" }));
    await user.click(
      within(await screen.findByRole("dialog", { name: "Edit Headlamp" })).getByRole("button", { name: "Add to plan" }),
    );
    const bar = within(await screen.findByRole("region", { name: "Plan" }));
    expect(bar.getByText("1 change in the plan")).toBeInTheDocument();
    expect(bar.getByText("Replaces no machine")).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /^Headlamp/u })).toHaveTextContent(
      /^HeadlampiA web dashboard for the cluster.*Planned/u,
    );

    await user.click(screen.getByRole("switch", { name: "Monitoring" }));
    const monitoring = within(screen.getByRole("dialog", { name: "Edit monitoring" }));
    await user.click(monitoring.getByRole("button", { name: "Add to plan" }));
    await waitFor(() => expect(bar.getByText("2 changes in the plan")).toBeInTheDocument());
    expect(bar.getByText("Replaces workers one by one")).toBeInTheDocument();
    expect(calls.map((c) => c.key)).not.toContain(`PATCH ${path}`);

    await user.click(bar.getByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    expect(plan.getByRole("row", { name: /^Headlamp/u })).toHaveTextContent("HeadlampOffOnReplaces no machine");
    expect(plan.getByRole("row", { name: /^Monitoring/u })).toHaveTextContent(
      "MonitoringOffOnReplaces workers one by one",
    );
    expect(plan.getByRole("button", { name: "Apply" })).toHaveAttribute("aria-disabled", "true");
    await acceptProblems(user);
    await user.click(plan.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.queryByRole("region", { name: "Plan" })).not.toBeInTheDocument());
    expect(calls.filter((c) => c.key === `PATCH ${path}`).map((c) => c.body)).toStrictEqual([
      { variables: { headlamp: { enabled: true }, monitoring: { enabled: true } } },
    ]);
    const against = (key: string): (string | null)[] =>
      calls.filter((c) => c.key === key).map((c) => c.headers.get("X-Kubehenge-Generation"));
    expect([...against(`POST ${path}/plan`), ...against(`PATCH ${path}`)]).toStrictEqual(["1", "1", "1"]);
  });

  it("are applied without a word when someone else changed another setting", async () => {
    const { calls } = await meanwhile({ paused: true });
    await waitFor(() => expect(screen.queryByRole("region", { name: "Plan" })).not.toBeInTheDocument());
    expect(patched(calls)).toStrictEqual(["1", "2"]);
  });

  it("stay, and show theirs, when someone else changed the same setting", async () => {
    const { calls, user } = await meanwhile({ variables: { headlamp: { enabled: false, ingress: true } } });
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    await expect(plan.findByRole("button", { name: "Use theirs" })).resolves.toBeEnabled();
    expect(patched(calls)).toStrictEqual(["1"]);
    await user.click(plan.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(patched(calls)).toStrictEqual(["1", "2"]));
  });

  it("are dropped by Discard without a change made", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [`GET ${path}`]: { body: cluster },
      [`POST ${path}/plan`]: planned,
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("switch", { name: "Headlamp" }));
    await user.click(
      within(await screen.findByRole("dialog", { name: "Edit Headlamp" })).getByRole("button", { name: "Add to plan" }),
    );
    const bar = within(await screen.findByRole("region", { name: "Plan" }));
    await user.click(bar.getByRole("button", { name: "Discard" }));
    const ask = within(screen.getByRole("dialog", { name: "Discard plan" }));
    await user.click(ask.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("region", { name: "Plan" })).toBeInTheDocument();
    await user.click(within(screen.getByRole("region", { name: "Plan" })).getByRole("button", { name: "Discard" }));
    await user.click(
      within(screen.getByRole("dialog", { name: "Discard plan" })).getByRole("button", { name: "Discard plan" }),
    );
    expect(screen.queryByRole("region", { name: "Plan" })).not.toBeInTheDocument();
    expect(screen.getByRole("row", { name: /^Headlamp/u })).not.toHaveTextContent(/Staged/u);
    expect(calls.map((c) => c.key)).not.toContain(`PATCH ${path}`);
  });

  it("list what an upgrade meets, and apply only once its problems are accepted", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const upgraded: Cluster = { ...cluster, version: "v1.37.1+k3s1" };
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [`GET ${path}`]: { body: cluster },
      "GET /api/versions/k3s": { body: { versions: ["v1.37.1+k3s1"] } },
      [`GET ${path}/health`]: {
        body: {
          verdict: "degraded",
          attention: [{ severity: "error", section: "nodes", what: "Node web-md-0-a not ready" }],
          nodes: { items: [] },
        },
      },
      [`GET ${path}/upgrade-checks?version=v1.37.1%2Bk3s1`]: {
        body: {
          removedAPIs: [{ api: "flowcontrol.apiserver.k8s.io/v1beta3 flowschemas", removedIn: "1.32" }],
          webhooks: [],
          unchecked: [],
          lines: [],
          basis: "requests",
        },
      },
      [`POST ${path}/plan`]: { body: { cluster: upgraded, changes: [{ setting: "version", effect: "all" }] } },
      [`PATCH ${path}`]: { body: upgraded },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("button", { name: "Upgrade" }));
    const dialog = within(screen.getByRole("dialog", { name: "Upgrade web" }));
    const change = await dialog.findByText("Replaces every machine one by one");
    expect(change).not.toHaveClass("status-ok");
    await dialog.findByText("1 problem");
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));

    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    await plan.findByText("In use");
    expect(plan.getByText("1 problem")).toBeInTheDocument();
    expect(plan.getByRole("button", { name: "Apply" })).toHaveAttribute("aria-disabled", "true");
    await user.click(plan.getByRole("checkbox", { name: "Upgrade despite Nodes, Removed APIs and Health" }));
    expect(plan.getByRole("button", { name: "Apply" })).not.toHaveAttribute("aria-disabled");
    await user.click(plan.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain(`PATCH ${path}`));
  });

  it("say the pods Pod Security would refuse once, and apply once they are accepted", async () => {
    const { user, calls, plan } = await stricterPlan({
      checked: 1,
      truncated: false,
      refused: [{ namespace: "shop", name: "web-1", reasons: "runs as root" }],
    });
    await expect(plan.findByText("1 would be refused")).resolves.toBeInTheDocument();
    expect(plan.queryByText("Pods: 1 would be refused: shop/web-1")).not.toBeInTheDocument();
    expect(plan.queryByText("Running pods were not checked")).not.toBeInTheDocument();
    expect(plan.getByRole("button", { name: "Apply" })).toHaveAttribute("aria-disabled", "true");
    await user.click(plan.getByRole("checkbox", { name: "Accept refused pods" }));
    await acceptProblems(user);
    await user.click(plan.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain(`PATCH ${path}`));
    const sent = calls.find((c) => c.key === `PATCH ${path}`);
    expect(JSON.stringify(sent)).toContain("acceptRefusedPods");
  });

  it("ask no tick when the pods could not be read", async () => {
    const { plan } = await stricterPlan({ checked: 0, truncated: false, refused: [], skipped: "Not reachable" });
    await expect(plan.findByText("Not checked")).resolves.toBeInTheDocument();
    expect(plan.queryByRole("checkbox", { name: "Accept refused pods" })).not.toBeInTheDocument();
  });

  it("show what the API server warns of, the memory the check already names left out", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const workerMachine = { cores: 4, memoryMiB: 8192, diskGiB: 40 };
    const before: Cluster = { ...cluster, variables: { ...cluster.variables, workerMachine } };
    const grown: Cluster = { ...before, workerPools: [{ name: "md-0", class: "worker", replicas: 6 }] };
    const ssh = "SSH does not go through the proxy.";
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true, memory: 0, maxMemory: 2 ** 32 }] },
      [`GET ${path}`]: { body: before },
      [`POST ${path}/plan`]: {
        body: {
          cluster: grown,
          changes: [{ setting: "workerPools", effect: "scales" }],
          warnings: ["These machines need 40.0 GiB and the Proxmox VE nodes have 4.0 GiB free.", ssh],
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.clear(dialog.getByLabelText("Workers"));
    await user.type(dialog.getByLabelText("Workers"), "6");
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    await expect(plan.findByText("Needs 40.0 GiB, 4.0 GiB free")).resolves.toBeInTheDocument();
    expect(plan.getByText(ssh)).toHaveClass("warning");
    expect(plan.queryByText(/^These machines need/u)).not.toBeInTheDocument();
  });

  it("hold Apply for the acknowledgement when the workers outgrow the addresses", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const network = { addresses: ["10.0.0.21-10.0.0.28"], prefix: 24, gateway: "10.0.0.1" };
    const before: Cluster = { ...cluster, variables: { ...cluster.variables, network } };
    const grown: Cluster = { ...before, workerPools: [{ name: "md-0", class: "worker", replicas: 20 }] };
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [`GET ${path}`]: { body: before },
      [`POST ${path}/plan`]: { body: { cluster: grown, changes: [{ setting: "workerPools", effect: "scales" }] } },
      [`PATCH ${path}`]: { body: grown },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.clear(dialog.getByLabelText("Workers"));
    await user.type(dialog.getByLabelText("Workers"), "6");
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    await expect(plan.findByText(/^None spare/u)).resolves.toHaveClass("status-error");
    expect(plan.getByRole("button", { name: "Apply" })).toHaveAttribute("aria-disabled", "true");
  });

  it("merge, a later change of a setting winning", () => {
    expect(
      merged(
        { version: "v1", workerPools: { a: 1 }, variables: { logs: 1, headlamp: 1 } },
        { workerPools: { b: 2 }, variables: { logs: 2 }, autoscaling: { a: null } },
      ),
    ).toStrictEqual({
      version: "v1",
      workerPools: { a: 1, b: 2 },
      autoscaling: { a: null },
      variables: { logs: 2, headlamp: 1 },
    });
  });
});
