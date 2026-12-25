import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { poolNameProblem } from "./AddPool";
import { App } from "./App";
import { applyStaged, fakeServer, type Call } from "./fake-server";
import { sizeProblem } from "./pool-machine";
import type { Cluster } from "./types";

const web: Cluster = {
  namespace: "default",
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
  workers: { desired: 2, ready: 2, available: 2, upToDate: 2 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 2 }],
  variables: {
    controlPlaneMachine: { cores: 2, memoryMiB: 4096, diskGiB: 30 },
    workerMachine: { cores: 2, memoryMiB: 8192, diskGiB: 40 },
  },
  pool: "/pool/kubehenge/default.web",
  allowed: { change: true, kubeconfig: false },
  machines: [],
};

// md-0 has labels and a taint of its own. md-1 takes the cluster's labels.
const tagged: Cluster = {
  ...web,
  workerPools: [
    {
      name: "md-0",
      class: "worker",
      replicas: 2,
      nodes: {
        labels: [
          { key: "team", value: "a" },
          { key: "zone", value: "" },
        ],
        taints: [{ key: "dedicated", value: "db", effect: "NoSchedule" }],
      },
    },
    { name: "md-1", class: "worker", replicas: 1 },
  ],
  variables: { ...web.variables, workerNodes: { labels: [{ key: "team", value: "cluster" }], taints: [] } },
};

const classes = [
  {
    name: "kubehenge-k3s",
    distribution: "k3s",
    controlPlaneTimeouts: { nodeDrainTimeoutSeconds: 3600 },
    variables: [
      {
        name: "workerMachine",
        required: false,
        schema: {
          type: "object",
          properties: { cores: { minimum: 2 }, memoryMiB: { minimum: 4096 }, diskGiB: { minimum: 20 } },
        },
      },
    ],
  },
];

const tags = (pool: string): (string | null)[] =>
  within(screen.getByRole("row", { name: new RegExp(`^${pool}`, "u") }))
    .getAllByRole("listitem")
    .map((i) => i.textContent);

async function machinesView(shown: Cluster = web): Promise<{ calls: Call[]; user: UserEvent }> {
  window.history.replaceState(null, "", "/clusters/default/web/machines");
  const calls = fakeServer({
    "GET /api/session": { body: { user: "alice@pve", csrf: "c1" } },
    "GET /api/clusters/default/web": { body: shown },
    "GET /api/classes": { body: classes },
    "GET /api/proxmox/nodes": { body: [] },
    "PATCH /api/clusters/default/web": { body: shown },
  });
  render(<App />);
  await screen.findByRole("region", { name: "Pools" });
  return { calls, user: userEvent.setup({ delay: null }) };
}

const sent = (calls: Call[]): unknown => calls.findLast((c) => c.key === "PATCH /api/clusters/default/web")?.body;

describe("the pools", () => {
  it("show each pool's nodes and size", async () => {
    await machinesView();
    const rows = within(screen.getByRole("region", { name: "Pools" })).getAllByRole("row");
    expect(rows.map((r) => r.textContent)).toStrictEqual([
      "PoolNodesCoresMemoryDiskActions",
      "Control plane124 GiB30 GiBAdded to the planResize…Timeouts…",
      "Workers228 GiB40 GiBAdded to the planResize…Timeouts…Labels and taints…Delete…",
    ]);
  });

  it("set the control plane's timeouts, in minutes sent as seconds", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Control plane timeouts" }));
    const dialog = screen.getByRole("dialog", { name: "Control plane timeouts" });
    expect(within(dialog).getByLabelText("Drain (minutes)")).toHaveAccessibleDescription("Default 60, 0 for no limit");
    expect(within(dialog).getByLabelText("Drain (minutes)")).not.toHaveAttribute("placeholder");
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    await user.type(within(dialog).getByLabelText("Drain (minutes)"), "30");
    await user.type(within(dialog).getByLabelText("Node removal (minutes)"), "0");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() =>
      expect(sent(calls)).toStrictEqual({
        controlPlaneTimeouts: { nodeDrainTimeoutSeconds: 1800, nodeDeletionTimeoutSeconds: 0 },
      }),
    );
  });

  it("show each pool's labels and taints, its own or the cluster's", async () => {
    await machinesView(tagged);
    expect(tags("Workers")).toStrictEqual(["team=a", "zone=", "dedicated=db:NoSchedule"]);
    expect(tags("md-1")).toStrictEqual(["team=cluster"]);
  });

  it("show a pool's labels and taints, and send them when saved", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Edit pool Workers nodes" }));
    const dialog = screen.getByRole("dialog", { name: "Workers labels and taints" });
    expect(within(dialog).queryByText(/replaces this pool's nodes/u)).not.toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    await user.click(within(dialog).getByRole("button", { name: "Add label" }));
    const label = within(dialog).getByRole("group", { name: "Label 1" });
    await user.type(within(label).getByLabelText("Key"), "team");
    await user.type(within(label).getByLabelText("Value"), "a");
    expect(
      within(dialog).getByText("Changing labels or taints replaces this pool's nodes, one at a time."),
    ).toBeVisible();
    await user.click(within(dialog).getByRole("button", { name: "Add taint" }));
    const taint = within(dialog).getByRole("group", { name: "Taint 1" });
    await user.type(within(taint).getByLabelText("Key"), "dedicated");
    await user.type(within(taint).getByLabelText("Value"), "db");
    await user.selectOptions(within(taint).getByLabelText("Effect"), "NoExecute");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() =>
      expect(sent(calls)).toStrictEqual({
        pools: {
          "md-0": {
            nodes: {
              labels: [{ key: "team", value: "a" }],
              taints: [{ key: "dedicated", value: "db", effect: "NoExecute" }],
            },
          },
        },
      }),
    );
  });

  it("set a pool's timeouts and refuse one out of range", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Pool Workers timeouts" }));
    const dialog = screen.getByRole("dialog", { name: "Pool Workers timeouts" });
    const detach = within(dialog).getByLabelText("Volume detach (minutes)");
    await user.type(detach, "5000");
    expect(detach).toHaveAccessibleDescription(/0 to 1440 minutes/u);
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    await user.clear(detach);
    await user.type(detach, "20");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() =>
      expect(sent(calls)).toStrictEqual({ pools: { "md-0": { timeouts: { nodeVolumeDetachTimeoutSeconds: 1200 } } } }),
    );
  });

  it("show a problem with a field only once it was touched", async () => {
    const { user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Edit pool Workers nodes" }));
    const dialog = screen.getByRole("dialog", { name: "Workers labels and taints" });
    await user.click(within(dialog).getByRole("button", { name: "Add label" }));
    const label = within(dialog).getByRole("group", { name: "Label 1" });
    const key = within(label).getByLabelText("Key");
    expect(key).not.toHaveAccessibleDescription(/Enter a key/u);
    expect(within(label).queryByText("Enter a key")).not.toBeInTheDocument();
    // A row with nothing in it is left out, so the key is asked for once there is a value.
    await user.type(within(label).getByLabelText("Value"), "x");
    await user.click(key);
    await user.tab();
    expect(key).toHaveAccessibleDescription("Enter a key");
    await user.type(key, "k8s.io/x");
    expect(key).toHaveAccessibleDescription(/The kubelet refuses labels in kubernetes.io and k8s.io/u);
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    await user.click(within(dialog).getByRole("button", { name: "Add label" }));
    const second = within(dialog).getByRole("group", { name: "Label 2" });
    await user.type(within(second).getByLabelText("Key"), "k8s.io/x");
    expect(within(second).getByLabelText("Key")).toHaveAccessibleDescription(/kubelet refuses/u);
    await user.click(within(dialog).getByRole("button", { name: "Add taint" }));
    expect(within(within(dialog).getByRole("group", { name: "Taint 1" })).queryByText("Enter a key")).toBeNull();
  });

  it("take the cluster's labels and taints again", async () => {
    const { calls, user } = await machinesView(tagged);
    await user.click(screen.getByRole("button", { name: "Edit pool Workers nodes" }));
    const dialog = screen.getByRole("dialog", { name: "Workers labels and taints" });
    expect(within(dialog).getByRole("group", { name: "Label 2" })).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Use the cluster's" }));
    expect(within(dialog).getByText(/replaces this pool's nodes/u)).toBeVisible();
    expect(within(dialog).queryByRole("group", { name: "Label 2" })).not.toBeInTheDocument();
    expect(within(dialog).getByLabelText("Value")).toHaveValue("cluster");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() => expect(sent(calls)).toStrictEqual({ pools: { "md-0": { nodes: null } } }));
  });

  it("add a pool of its own size", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Add pool…" }));
    const dialog = screen.getByRole("dialog", { name: "Add pool to web" });
    await user.type(within(dialog).getByLabelText("Name"), "gpu");
    const memory = within(dialog).getByLabelText("Memory (GiB)");
    await user.clear(memory);
    await user.type(memory, "2");
    expect(memory).toHaveAccessibleDescription(/At least 4 GiB of memory/u);
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    await user.clear(memory);
    await user.type(memory, "16");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() =>
      expect(sent(calls)).toStrictEqual({
        pools: { gpu: { add: true, replicas: 1, machine: { cores: 2, memoryMiB: 16_384, diskGiB: 40 } } },
      }),
    );
  });

  it("add a pool with labels and taints of its own", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Add pool…" }));
    const dialog = screen.getByRole("dialog", { name: "Add pool to web" });
    await user.type(within(dialog).getByLabelText("Name"), "gpu");
    expect(within(dialog).queryByText(/replaces this pool's nodes/u)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Add label" }));
    const label = within(dialog).getByRole("group", { name: "Label 1" });
    await user.type(within(label).getByLabelText("Key"), "team");
    await user.type(within(label).getByLabelText("Value"), "a");
    await user.click(within(dialog).getByRole("button", { name: "Add taint" }));
    const taint = within(dialog).getByRole("group", { name: "Taint 1" });
    await user.type(within(taint).getByLabelText("Key"), "dedicated");
    await user.type(within(taint).getByLabelText("Value"), "gpu");
    expect(within(dialog).queryByText(/replaces this pool's nodes/u)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() =>
      expect(sent(calls)).toStrictEqual({
        pools: {
          gpu: {
            add: true,
            replicas: 1,
            machine: { cores: 2, memoryMiB: 8192, diskGiB: 40 },
            nodes: {
              labels: [{ key: "team", value: "a" }],
              taints: [{ key: "dedicated", value: "gpu", effect: "NoSchedule" }],
            },
          },
        },
      }),
    );
  });

  it("refuse the default pool's label as a new pool's name where it is typed", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Add pool…" }));
    const dialog = screen.getByRole("dialog", { name: "Add pool to web" });
    await user.type(within(dialog).getByLabelText("Name"), "workers");
    expect(within(dialog).getByLabelText("Name")).toHaveAccessibleDescription("workers is the default pool's name");
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    expect(calls.filter((c) => c.key.startsWith("PATCH"))).toStrictEqual([]);
  });

  it("show a new pool's node problem only once a field was touched", async () => {
    const { user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Add pool…" }));
    const dialog = screen.getByRole("dialog", { name: "Add pool to web" });
    await user.type(within(dialog).getByLabelText("Name"), "gpu");
    await user.click(within(dialog).getByRole("button", { name: "Add label" }));
    const label = within(dialog).getByRole("group", { name: "Label 1" });
    const key = within(label).getByLabelText("Key");
    await user.type(within(label).getByLabelText("Value"), "x");
    expect(key).not.toHaveAccessibleDescription(/Enter a key/u);
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    await user.click(key);
    await user.tab();
    expect(key).toHaveAccessibleDescription("Enter a key");
  });

  it("resize the control plane", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Resize the control plane" }));
    const dialog = screen.getByRole("dialog", { name: "Resize web's control plane" });
    // GiB here as in Add pool, so a number typed means the same in both.
    expect(within(dialog).getByLabelText("Memory (GiB)")).toHaveValue(4);
    const cores = within(dialog).getByLabelText("Cores");
    await user.clear(cores);
    await user.type(cores, "4");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() =>
      expect(sent(calls)).toStrictEqual({
        variables: { controlPlaneMachine: { cores: 4, memoryMiB: 4096, diskGiB: 30 } },
      }),
    );
  });

  it("delete a pool", async () => {
    const { calls, user } = await machinesView();
    await user.click(screen.getByRole("button", { name: "Delete pool Workers" }));
    await user.click(
      within(screen.getByRole("dialog", { name: "Delete pool Workers" })).getByRole("button", { name: "Add to plan" }),
    );
    await applyStaged(user);
    await waitFor(() => expect(sent(calls)).toStrictEqual({ pools: { "md-0": null } }));
  });

  it("count the node name prefix beside the pool's name", () => {
    const prefixed = { ...web, variables: { ...web.variables, nodeNamePrefix: "a".repeat(40) } };
    expect(poolNameProblem(prefixed, "pool-1")).toBe("At most 4 characters with this cluster's node name prefix");
    expect(poolNameProblem(prefixed, "gpu")).toBeUndefined();
  });

  it("refuse control-plane as a new pool's name", () => {
    expect(poolNameProblem(web, "control-plane")).toBe("Pool name control-plane is taken.");
  });

  it("show the cluster's labels a new pool takes, and refuse more workers than addresses", async () => {
    const network = { addresses: ["10.0.0.21-10.0.0.24"], prefix: 24, gateway: "10.0.0.1" };
    const { user } = await machinesView({
      ...tagged,
      variables: { ...tagged.variables, network },
    });
    await user.click(screen.getByRole("button", { name: "Add pool…" }));
    const dialog = screen.getByRole("dialog", { name: "Add pool to web" });
    await user.type(within(dialog).getByLabelText("Name"), "gpu");
    expect(within(dialog).getByText("From the cluster: team=cluster")).toBeInTheDocument();
    const workers = within(dialog).getByLabelText("Workers");
    await user.clear(workers);
    await user.type(workers, "9");
    expect(workers).toHaveAccessibleDescription(/Needs \d+ node addresses, but there are 4/u);
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
  });

  it("refuse a name the server would", () => {
    expect(poolNameProblem(web, "GPU")).toBe("Lowercase letters, digits and dashes, from a letter");
    expect(poolNameProblem(web, "md-0")).toBe("A pool has this name");
    // The default pool goes by Workers, so a new pool of that name would change it instead.
    expect(poolNameProblem(web, "workers")).toBe("workers is the default pool's name");
    const withWorkers: Cluster = {
      ...web,
      workerPools: [...web.workerPools, { name: "workers", class: "worker", replicas: 1 }],
    };
    expect(poolNameProblem(withWorkers, "workers")).toBe("A pool has this name");
    expect(poolNameProblem(web, "p".repeat(42))).toBe("At most 41 characters for this cluster");
    expect(poolNameProblem(web, "gpu-2")).toBeUndefined();
  });

  it("hold a size to the class's least", () => {
    const min = { cores: 2, memoryMiB: 4096, diskGiB: 20 };
    expect(sizeProblem({ cores: 1, memoryMiB: 4096, diskGiB: 20 }, min)).toBe("At least 2 cores");
    expect(sizeProblem({ cores: 2, memoryMiB: 4100, diskGiB: 20 }, min)).toBe(
      "At least 4 GiB of memory, in steps of 8 MiB",
    );
    expect(sizeProblem({ cores: 2, memoryMiB: 4096, diskGiB: 10 }, min)).toBe("At least 20 GiB of disk");
    expect(sizeProblem(min, min)).toBeUndefined();
  });
});
