import { act, render, screen, waitFor, within, type BoundFunctions, type queries } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { fakeServer, held, reads, type Route } from "./fake-server";
import { standing } from "./fleet";
import { HealthView } from "./Health";
import type { Cluster, ClusterHealth, FleetHealth, HealthNode, UnwellPod } from "./types";
import { localDates } from "./ui";

const minutesAgo = (n: number): string => new Date(Date.now() - n * 60_000).toISOString();

const cluster: Cluster = {
  namespace: "default",
  name: "web",
  class: "kubehenge-kubeadm",
  distribution: "kubeadm",
  version: "v1.36.1",
  generation: 1,
  created: minutesAgo(90),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [{ type: "Available", status: "True", since: minutesAgo(80) }],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 1 }],
  variables: {},
  pool: "/pool/kubehenge/default.web",
  allowed: { change: true, kubeconfig: true },
};

const crashing: UnwellPod = {
  namespace: "shop",
  name: "api-7d9f",
  node: "web-md-0-a",
  severity: "error",
  reason: "CrashLoopBackOff",
  message: "Exited with code 1, 4 minutes ago.",
  restarts: 7,
  since: minutesAgo(12),
  containers: ["api", "sidecar"],
};

const degraded: ClusterHealth = {
  read: new Date().toISOString(),
  verdict: "degraded",
  attention: [
    {
      severity: "error",
      section: "pods",
      what: "Pod shop/api-7d9f: CrashLoopBackOff",
      message: "Exited with code 1, 4 minutes ago.",
      since: minutesAgo(12),
      pod: { namespace: "shop", name: "api-7d9f" },
    },
    {
      severity: "warning",
      section: "addons",
      what: "Add-on ingress: pending-install",
      since: minutesAgo(3),
    },
    {
      severity: "warning",
      section: "backups",
      what: "Backups overdue",
      message: "No backup has completed yet.",
    },
    {
      severity: "warning",
      section: "nodes",
      what: "Worker web-md-0-a cordoned",
      machine: "web-md-0-a",
    },
  ],
  nodes: {
    items: [
      {
        name: "web-cp-a",
        machine: "web-cp-a",
        role: "control-plane",
        joined: true,
        ready: true,
        kubelet: "v1.36.1",
        cpu: { requested: 950, allocatable: 2000 },
        memory: { requested: 1_073_741_824, allocatable: 4_294_967_296 },
        pods: 14,
        memoryUse: { used: 2_147_483_648, max: 4_294_967_296, source: "Proxmox VE" },
        vm: {
          id: 101,
          node: "pve1",
          status: "running",
          cpu: 0.25,
          cores: 2,
          memory: 2_147_483_648,
          maxMemory: 4_294_967_296,
          uptime: 5400,
          load: [0.1, 0.2, null, 0.4],
        },
      },
      {
        name: "web-md-0-a",
        role: "worker",
        pool: "md-0",
        joined: true,
        ready: true,
        pressure: ["MemoryPressure"],
        pods: 9,
      },
    ],
  },
  pods: { items: [crashing] },
  volumes: {
    items: [
      {
        namespace: "shop",
        name: "data",
        storageClass: "local",
        since: minutesAgo(6),
      },
    ],
  },
  addons: {
    items: [
      {
        name: "web-cilium",
        release: "cilium",
        namespace: "kube-system",
        chart: "cilium",
        status: "deployed",
        ready: true,
      },
      {
        name: "web-ingress",
        release: "ingress",
        namespace: "ingress",
        chart: "ingress-nginx",
        status: "pending-install",
        ready: false,
      },
    ],
  },
  pools: {
    items: [
      {
        name: "md-0",
        desired: 1,
        ready: 1,
        available: 1,
        upToDate: 1,
        rollingOut: false,
      },
    ],
  },
  clusterConditions: [],
  controlPlane: {
    kind: "KubeadmControlPlane",
    conditions: [{ type: "EtcdClusterHealthy", status: "True", since: minutesAgo(80) }],
  },
  healthChecks: {
    items: [{ name: "web-md-0", expected: 1, healthy: 1, allowed: true }],
  },
  events: {
    items: [
      {
        source: "workload",
        type: "Warning",
        reason: "BackOff",
        message: "Back-off restarting failed container api",
        object: "Pod shop/api-7d9f",
        count: 7,
        last: minutesAgo(1),
      },
      {
        source: "management",
        type: "Normal",
        reason: "SuccessfulCreate",
        message: "Created machine web-md-0-a",
        object: "MachineSet web-md-0-x",
        count: 1,
        last: minutesAgo(40),
      },
      {
        source: "mixed",
        type: "Normal",
        reason: "Start-up",
        message: "23 start-up events, settled",
        object: "Node web-md-0-b",
        count: 23,
        last: minutesAgo(9),
        folded: [
          {
            source: "workload",
            type: "Warning",
            reason: "NetworkNotReady",
            message: "cni plugin not ready",
            object: "Node web-md-0-b",
            count: 23,
            last: minutesAgo(9),
          },
        ],
      },
    ],
  },
  logs: true,
};

// fault is a fault's line by its title, with its steps open.
async function lineOf(title: string): Promise<HTMLElement> {
  const heading = await screen.findByText(title);
  const item = heading.closest("li");
  if (item === null) {
    throw new Error(`no fault titled ${title}`);
  }
  return item;
}

async function fault(user: ReturnType<typeof userEvent.setup>, title: string): Promise<BoundFunctions<typeof queries>> {
  const item = await lineOf(title);
  await user.click(within(item).getByRole("button", { name: /^(?:Fix|Details)\b/u }));
  return within(item);
}

// faultLink is the link a fault's steps lead with.
async function faultLink(user: ReturnType<typeof userEvent.setup>, title: string): Promise<HTMLElement> {
  const steps = await fault(user, title);
  return steps.getByRole("link", { name: "Open it" });
}

const healthPath = "GET /api/clusters/default/web/health";
const logsPath = (container: string): string =>
  `GET /api/clusters/default/web/pods/shop/api-7d9f/logs?container=${container}`;

// machineOnly is a node as the server sends it when the cluster did not answer: only its machine.
const machineOnly = (name: string, role: "control-plane" | "worker") => ({
  name,
  machine: name,
  role,
  joined: false,
  ready: false,
});

const controlPlaneNode = (name: string, extra: object): HealthNode => ({
  name,
  machine: name,
  role: "control-plane",
  joined: true,
  ready: true,
  pods: 1,
  ...extra,
});

describe("health page", () => {
  it("says what is wrong first, and shows a crashing pod's last run to those who may read logs", async () => {
    const routes: Record<string, Route> = {
      [healthPath]: { body: degraded },
      [logsPath("api")]: {
        body: {
          container: "api",
          previous: true,
          lines: ["starting", "panic: no database"],
        },
      },
      [logsPath("sidecar")]: {
        body: { container: "sidecar", previous: false, lines: [] },
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<HealthView cluster={cluster} headlamp="https://pve.home.arpa:8444/c/default.web" />);

    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    const tiles = within(screen.getByRole("list", { name: "At a glance" }));
    expect(
      tiles.getByRole("link", {
        name: /Control plane\s*1 of 1 ready\s*etcd healthy/u,
      }),
    ).toHaveAttribute("href", "#health-nodes");
    expect(screen.getByText("25% of 2 cores")).toBeInTheDocument();
    expect(tiles.getByRole("link", { name: /Node pressure\s*1 of 2 nodes/u })).toBeInTheDocument();
    expect(tiles.getByRole("link", { name: /Unhealthy pods\s*1/u })).toHaveAttribute("href", "#health-faults");
    expect(tiles.getByRole("link", { name: /Add-ons\s*1 of 2 deployed/u })).toHaveAttribute("href", "#health-addons");
    // The backups view, not this page, has the details of the cluster's backups.
    await expect(faultLink(user, "Backups overdue")).resolves.toHaveAttribute("href", "/clusters/default/web/backups");
    // A machine's row is where what holds it up is acted on.
    await expect(faultLink(user, "Worker web-md-0-a cordoned")).resolves.toHaveAttribute(
      "href",
      "/clusters/default/web/machines?machine=web-md-0-a",
    );
    expect(screen.getByRole("heading", { name: "Workloads 1" })).toBeInTheDocument();
    expect(
      within(screen.getByRole("list", { name: "Needs attention" })).queryByText(/api-7d9f/u),
    ).not.toBeInTheDocument();
    const pod = await fault(user, "Pod shop/api-7d9f: CrashLoopBackOff");
    expect(pod.getByText("Read its log for why it keeps exiting.")).toBeInTheDocument();
    expect(screen.getByText("Memory pressure")).toBeInTheDocument();
    expect(screen.getByLabelText("web-cp-a's memory use")).toHaveAttribute("value", "2147483648");
    expect(screen.getByTitle("From Proxmox VE")).toBeInTheDocument();
    expect(pod.getByRole("link", { name: "Headlamp" })).toHaveAttribute(
      "href",
      "https://pve.home.arpa:8444/c/default.web/pods/shop/api-7d9f",
    );

    await user.click(pod.getByRole("button", { name: "Logs" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Logs of api-7d9f" }));
    const api = await dialog.findByLabelText("Log of api");
    expect(api).toHaveTextContent("panic: no database");
    expect(api).toHaveAttribute("role", "region");
    expect(api).toHaveAttribute("tabindex", "0");
    expect(dialog.getByText("Previous run")).toBeInTheDocument();
    await user.selectOptions(dialog.getByLabelText("Container"), "sidecar");
    await expect(dialog.findByLabelText("Log of sidecar")).resolves.toHaveTextContent("No lines yet");
    expect(reads(calls, logsPath("sidecar"))).toBe(1);
  });

  it("offers no logs without the right, and says why nothing from inside the cluster shows", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          logs: false,
          workload: "The cluster's API server is not up yet.",
          nodes: { items: [] },
          pods: { items: [] },
          attention: [],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    await expect(screen.findByText("The cluster's API server is not up yet.")).resolves.toBeInTheDocument();
    expect(
      within(screen.getByRole("list", { name: "At a glance" })).getByRole("link", {
        name: /Unhealthy pods\s*Not read/u,
      }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Logs" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Headlamp" })).not.toBeInTheDocument();
  });

  it("lists a firing alert as a fault, once, with no panel of its own", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [
            {
              severity: "error",
              section: "alerts",
              what: "Node not ready",
              message: "Node is not ready.",
              since: minutesAgo(10),
            },
          ],
          alerts: {
            items: [
              {
                name: "KubeNodeNotReady",
                title: "Node not ready",
                severity: "error",
                summary: "Node is not ready.",
                since: minutesAgo(10),
              },
            ],
          },
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    // Once as a fault, once named on the Alerts tile.
    await expect(screen.findAllByText("Node not ready")).resolves.toHaveLength(2);
    expect(screen.queryByRole("heading", { name: "Alerts" })).not.toBeInTheDocument();
    expect(
      within(screen.getByRole("list", { name: "At a glance" })).getByRole("link", {
        name: /Alerts\s*1 firing\s*Node not ready/u,
      }),
    ).toHaveAttribute("href", "#health-faults");
  });

  it("names the first three firing alerts on the tile, the errors first", async () => {
    const alert = { severity: "warning", summary: "s", since: minutesAgo(10) };
    const items = ["Alpha", "Beta", "Gamma", "Delta"].map((title) => ({
      name: title,
      title,
      severity: "warning",
      summary: "s",
      since: minutesAgo(10),
    }));
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          alerts: { items: [...items, { ...alert, name: "E", title: "Epsilon", severity: "error" }] },
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    const tiles = await screen.findByRole("list", { name: "At a glance" });
    expect(within(tiles).getByRole("link", { name: /Alerts/u })).toHaveTextContent("Epsilon, Alpha, Beta +2");
  });

  it("keeps the rows of two like alerts apart, each closed to its summary", async () => {
    const alert = { severity: "warning", section: "alerts", what: "etcd no leader", since: minutesAgo(10) };
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [
            { ...alert, fingerprint: "a1", message: "etcd has no leader.\nmember a has no leader." },
            { ...alert, fingerprint: "b2", message: "etcd has no leader.\nmember b has no leader." },
          ],
        },
      },
    });
    const errors = vi.spyOn(console, "error");
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    await expect(screen.findAllByText("etcd has no leader.")).resolves.toHaveLength(2);
    expect(screen.queryByText(/member a has no leader/u)).not.toBeInTheDocument();
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  it("closes an alert's row at a line break before a lower-case description", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [
            {
              severity: "warning",
              section: "alerts",
              what: "Node not ready",
              message: "Node is not ready\nnode a has been unready",
            },
          ],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    await expect(screen.findByText("Node is not ready")).resolves.toBeInTheDocument();
    expect(screen.queryByText(/has been unready/u)).not.toBeInTheDocument();
  });

  it("links clock skew and taint drift to the machine's row in the Machines view", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [
            {
              severity: "warning",
              section: "nodes",
              what: "Clock skew on web-cp-a",
              machine: "web-cp-a",
            },
            {
              severity: "warning",
              section: "nodes",
              what: "Taint drift on web-md-0-a",
              machine: "web-md-0-a",
            },
          ],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    const user = userEvent.setup({ delay: null });
    await expect(faultLink(user, "Clock skew on web-cp-a")).resolves.toHaveAttribute(
      "href",
      "/clusters/default/web/machines?machine=web-cp-a",
    );
    await expect(faultLink(user, "Taint drift on web-md-0-a")).resolves.toHaveAttribute(
      "href",
      "/clusters/default/web/machines?machine=web-md-0-a",
    );
  });

  it("shows a Talos node whose clock is not synced and a Proxmox VE node whose clock is off", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [
            {
              severity: "warning",
              section: "nodes",
              what: "Worker web-md-0-a: clock not synced",
              message: "The node reaches no time server.",
              machine: "web-md-0-a",
            },
            {
              severity: "warning",
              section: "nodes",
              what: "pve2 clock off",
              message: "The node's clock is ahead of this machine's.",
            },
          ],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    const user = userEvent.setup({ delay: null });
    await expect(faultLink(user, "Worker web-md-0-a: clock not synced")).resolves.toHaveAttribute(
      "href",
      "/clusters/default/web/machines?machine=web-md-0-a",
    );
    expect(screen.getByText("pve2 clock off")).toBeInTheDocument();
    expect(screen.getByText("The node's clock is ahead of this machine's.")).toBeInTheDocument();
  });

  it("shows an item of an unknown section without a link", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [{ severity: "warning", section: "mystery", what: "Something odd" }],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    const item = await lineOf("Something odd");
    expect(within(item).queryByRole("button", { name: /^Details\b/u })).not.toBeInTheDocument();
    expect(within(item).queryByRole("link")).not.toBeInTheDocument();
  });

  it("warns of a Proxmox VE node that is not reachable, with the fix, and drops the fault once it answers", async () => {
    const docs = "https://kubehenge.dev/troubleshooting#a-node-is-online-but-not-reachable";
    const item = {
      severity: "warning" as const,
      section: "nodes",
      what: "pve3 not answering",
      message:
        "Not answering through the cluster: pve3 (HTTP 596: certificate verify failed). Run this on that node, then restart pveproxy:",
      command: "pvecm updatecerts --force",
      docs,
    };
    const fleet = (verdict: FleetHealth["verdict"], attention: (typeof item)[]): FleetHealth => ({
      namespace: "default",
      name: "web",
      read: new Date().toISOString(),
      verdict,
      attention,
    });
    fakeServer({ [healthPath]: { body: { ...degraded, attention: [item] } } });
    const { unmount } = render(<HealthView cluster={cluster} headlamp={undefined} />);
    const row = await fault(userEvent.setup({ delay: null }), "pve3 not answering");
    expect(row.getByText(/pve3 \(HTTP 596: certificate verify failed\)/u)).toBeInTheDocument();
    expect(row.getByText("pvecm updatecerts --force").tagName).toBe("CODE");
    expect(row.getByRole("link", { name: "How to fix" })).toHaveAttribute("href", docs);
    expect(standing(cluster, fleet("degraded", [item]))).toMatchObject({
      group: "needs",
      state: "warning",
      verdict: "Degraded",
      reason: "pve3 not answering",
    });
    unmount();

    fakeServer({ [healthPath]: { body: { ...degraded, verdict: "healthy", attention: [] } } });
    render(<HealthView cluster={cluster} headlamp={undefined} />);
    // The page first shows the cached answer, so the fault drops only once the new one arrives.
    await waitFor(() => expect(screen.queryByText("pve3 not answering")).not.toBeInTheDocument());
    expect(standing(cluster, fleet("healthy", []))).toMatchObject({ group: "healthy", verdict: "Available" });
  });

  it("shows a command in an attention message as code", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [
            { severity: "warning", section: "nodes", what: "A fix", message: "Run `qm unlock 100` on the node." },
          ],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);
    const row = await fault(userEvent.setup({ delay: null }), "A fix");
    expect(row.getByText("qm unlock 100").tagName).toBe("CODE");
    expect(row.queryByText(/`/u)).not.toBeInTheDocument();
  });

  it("lists a Proxmox VE upgrade under way, its interface sizes and the HA rules that wait", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          attention: [
            {
              severity: "warning",
              section: "nodes",
              what: "Proxmox VE 8 and 9 nodes in one cluster",
              message: "Proxmox VE 8: pve1, pve3. Proxmox VE 9: pve2.",
            },
            {
              severity: "warning",
              section: "nodes",
              what: "VMs differ in interface MTU",
              message: "pve1: 1500, pve2: 9000.",
            },
            {
              severity: "warning",
              section: "nodes",
              what: "HA rules wait for the Proxmox VE upgrade",
              message: "The cluster's HA rules are written once the nodes run one version.",
            },
          ],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    await expect(screen.findByText("Proxmox VE 8 and 9 nodes in one cluster")).resolves.toBeInTheDocument();
    expect(screen.getByText("Proxmox VE 8: pve1, pve3.")).toBeInTheDocument();
    expect(screen.getByText("VMs differ in interface MTU")).toBeInTheDocument();
    expect(screen.getByText("HA rules wait for the Proxmox VE upgrade")).toBeInTheDocument();
  });

  it("shows no alerts section for a cluster without monitoring", async () => {
    fakeServer({ [healthPath]: { body: degraded } });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Alerts" })).not.toBeInTheDocument();
  });

  it("counts a change under way as no fault in the tiles and the conditions", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          verdict: "changing",
          nodes: {
            items: [
              controlPlaneNode("web-cp-a", {}),
              controlPlaneNode("web-cp-b", { unschedulable: true, leaving: true }),
            ],
          },
          pods: { items: [] },
          attention: [],
          clusterConditions: [{ type: "RollingOut", status: "True", since: minutesAgo(1), expected: true }],
          controlPlane: {
            kind: "KubeadmControlPlane",
            conditions: [
              { type: "EtcdClusterHealthy", status: "False", since: minutesAgo(1), expected: true },
              { type: "ScalingDown", status: "True", since: minutesAgo(1), expected: true },
            ],
          },
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    const glance = within(await screen.findByRole("list", { name: "At a glance" }));
    expect(
      glance.getByRole("link", { name: /Control plane\s*1 of 1 ready, 1 leaving\s*etcd changing/u }),
    ).toBeInTheDocument();
    expect(glance.getByRole("link", { name: /Node pressure\s*None/u })).toBeInTheDocument();
    expect(screen.queryByText("Needs attention:")).not.toBeInTheDocument();
  });

  it("names the cluster's metrics as the source of a node's memory bar", async () => {
    const [first, ...rest] = degraded.nodes.items;
    const node = { ...first, memoryUse: { used: 2_147_483_648, max: 8_589_934_592, source: "Kubernetes metrics" } };
    fakeServer({ [healthPath]: { body: { ...degraded, nodes: { items: [node, ...rest] } } } });
    render(<HealthView cluster={cluster} />);

    const bar = await screen.findByLabelText("web-cp-a's memory use");
    expect(bar).toHaveAttribute("value", "2147483648");
    expect(bar).toHaveAttribute("max", "8589934592");
    expect(screen.getByTitle("From Kubernetes metrics")).toBeInTheDocument();
  });

  it("reads no node's readiness off a cluster that does not answer", async () => {
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          verdict: "unreachable",
          workload: "Its API server does not answer: connection refused",
          nodes: {
            items: [machineOnly("web-cp-a", "control-plane"), machineOnly("web-md-0-a", "worker")],
          },
          pods: { items: [] },
          attention: [],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    const glance = within(await screen.findByRole("list", { name: "At a glance" }));
    for (const tile of ["Control plane", "Workers", "Node pressure", "Unhealthy pods"]) {
      expect(
        glance.getByRole("link", {
          name: new RegExp(`${tile}\\s*Not read`, "u"),
        }),
      ).toBeInTheDocument();
    }
  });

  it("shows a node's taints as tags under its name, not as lines in its status", async () => {
    const [cp, worker] = degraded.nodes.items;
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          nodes: {
            items: [
              {
                ...cp,
                taints: ["dedicated:PreferNoSchedule", "node.kubernetes.io/unreachable:NoExecute"],
              },
              worker,
            ],
          },
        },
      },
    });
    render(<HealthView cluster={cluster} />);

    const row = within(await screen.findByRole("row", { name: /^web-cp-a/u }));
    const tags = within(row.getByRole("list", { name: "web-cp-a taints" }));
    expect(tags.getAllByRole("listitem").map((t) => t.textContent)).toStrictEqual([
      "dedicated:PreferNoSchedule",
      "node.kubernetes.io/unreachable:NoExecute",
    ]);
    // The tags sit in the name's cell, and the status cell holds no taint text.
    const cells = row.getAllByRole("cell");
    expect(cells[0]).toContainElement(row.getByRole("list", { name: "web-cp-a taints" }));
    expect(cells[1]).not.toHaveTextContent(/taint/iu);
    expect(screen.queryByText(/^Taint /u)).not.toBeInTheDocument();
    // A node without taints has no empty list.
    expect(screen.queryByRole("list", { name: "web-md-0-a taints" })).not.toBeInTheDocument();
  });

  it("labels every cell of the nodes for the stacked phone layout", async () => {
    fakeServer({ [healthPath]: { body: degraded } });
    render(<HealthView cluster={cluster} />);

    await screen.findByRole("row", { name: /^web-cp-a/u });
    const stacked = screen
      .getAllByRole("table")
      .filter((t) => ["stack", "stack-wide"].some((c) => t.classList.contains(c)));
    const heads = stacked.map((t) =>
      within(t)
        .getAllByRole("columnheader")
        .map((h) => h.textContent),
    );
    expect(heads).toStrictEqual(expect.arrayContaining([["Name", "Status", "CPU", "Memory", "Pods", "Kubelet", "Up"]]));
    // Each cell after the heading cell names its column, which the phone layout shows beside the value.
    const labels = stacked.map((t) =>
      [...t.querySelectorAll<HTMLElement>("tbody tr:first-child td:not(.row-action)")]
        .slice(1)
        .map((c) => c.dataset["label"]),
    );
    expect(labels).toStrictEqual(expect.arrayContaining([["Status", "CPU", "Memory", "Pods", "Kubelet", "Up"]]));
  });

  it("restores a lost Secret from the spec the condition asks for", async () => {
    const calls = fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          clusterConditions: [
            {
              type: "BackupKeysGone",
              status: "True",
              reason: "SecretGone",
              message: "Secret web-backup-keys with the backup keys is gone. Restore it.",
              since: minutesAgo(5),
            },
          ],
        },
      },
      "POST /api/clusters/default/web/secrets": { body: { restored: ["web-backup-keys"], skipped: [] } },
    });
    const user = userEvent.setup({ delay: null });
    render(<HealthView cluster={cluster} />);

    await expect(screen.findByText("1 Secret lost")).resolves.toBeInTheDocument();
    expect(screen.getByText("web-backup-keys").closest("li")).toHaveTextContent("web-backup-keys: keys to its backups");
    await user.click(screen.getByRole("button", { name: "Restore Secrets…" }));
    await user.upload(screen.getByLabelText("Cluster spec"), new File(["kind: Cluster"], "web.yaml"));
    await user.click(screen.getByRole("button", { name: "Restore" }));
    await expect(screen.findByText("Restored web-backup-keys")).resolves.toBeInTheDocument();
    expect(JSON.stringify(calls)).toContain("kind: Cluster");
  });

  it("offers the spec the appliance stored when it holds every lost Secret", async () => {
    const spec = "# Secrets: sealed, 1\nkind: Cluster\n---\nkind: Secret\nmetadata:\n  name: web-backup-keys\n";
    const gone = {
      type: "BackupKeysGone",
      status: "True",
      reason: "SecretGone",
      message: "Secret web-backup-keys with the backup keys is gone. Restore it.",
      since: minutesAgo(5),
    };
    const calls = fakeServer({
      [healthPath]: { body: { ...degraded, clusterConditions: [gone] } },
      "GET /api/clusters/default/web/spec": { text: spec },
      "POST /api/clusters/default/web/secrets": { body: { restored: ["web-backup-keys"], skipped: [] } },
    });
    const user = userEvent.setup({ delay: null });
    render(<HealthView cluster={cluster} />);

    await user.click(await screen.findByRole("button", { name: "Restore Secrets…" }));
    await expect(screen.findByText("Stored by this appliance")).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Restore" }));
    await expect(screen.findByText("Restored web-backup-keys")).resolves.toBeInTheDocument();
    expect(JSON.stringify(calls)).toContain("kind: Secret");
  });

  it("does not call a cluster that lost a Secret available", () => {
    const lost = {
      type: "IngressCAGone",
      status: "True",
      message: "Secret web.ingress-ca with the CA is gone.",
      since: minutesAgo(5),
    };
    expect(standing({ ...cluster, conditions: [lost] })).toMatchObject({
      group: "needs",
      reason: "1 Secret lost",
      verdict: "Degraded",
    });
  });

  it("restores an unreadable key of an earlier cluster's spec with an offline key, after asking", async () => {
    const message = "Secret web.ingress-ca with the cluster's CA is unreadable";
    const answer = vi
      .fn<() => { status?: number; body: unknown }>()
      .mockReturnValueOnce({ status: 412, body: { error: "an earlier cluster", names: ["web.ingress-ca"] } })
      .mockReturnValue({
        body: { restored: [], skipped: ["Secret default/web-ca (the Secret was sealed with another recovery key)"] },
      });
    const calls = fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          clusterConditions: [
            { type: "IngressCAGone", status: "True", reason: "SecretUnreadable", message, since: minutesAgo(5) },
          ],
        },
      },
      "POST /api/clusters/default/web/secrets": answer,
    });
    const user = userEvent.setup({ delay: null });
    render(<HealthView cluster={cluster} />);

    await user.click(await screen.findByRole("button", { name: "Restore Secrets…" }));
    const made = 'kubehenge.dev/cluster-made: "2026-03-02T10:00:00Z"';
    await user.upload(screen.getByLabelText("Cluster spec"), new File([made], "web.yaml"));
    await user.type(screen.getByLabelText("Offline key"), "AGE-SECRET-KEY-TEST");
    await user.click(screen.getByRole("button", { name: "Restore" }));
    await expect(
      screen.findByText(
        "This file is from an earlier cluster named web, made 2 March 2026. Restoring puts back: web.ingress-ca.",
      ),
    ).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Restore anyway" }));

    await expect(screen.findByText("No Secret restored")).resolves.toBeInTheDocument();
    expect(
      screen.getByText(
        "web-ca is sealed to a key this appliance does not hold. Add the offline key and restore again.",
      ),
    ).toBeInTheDocument();
    expect(JSON.stringify(calls)).toContain("AGE-SECRET-KEY-TEST");
  });

  it("gives a cluster with no health checks a warning and keeps the raw conditions behind the support fold", async () => {
    fakeServer({
      [healthPath]: { body: { ...degraded, healthChecks: { items: [] } } },
    });
    render(<HealthView cluster={cluster} />);

    const tiles = within(await screen.findByRole("list", { name: "At a glance" }));
    const tile = tiles.getByRole("link", { name: /Health checks\s*None/u });
    expect(tile).toHaveClass("glance-warning");
    expect(screen.getByText("For support").closest("details")).not.toHaveAttribute("open");
  });

  it("writes the dates of the raw conditions as the warning above them does", async () => {
    const message = "Certificates run out on 2026-11-20, last requested 2026-10-12.";
    fakeServer({
      [healthPath]: {
        body: { ...degraded, clusterConditions: [{ type: "Paused", status: "True", message, since: minutesAgo(80) }] },
      },
    });
    render(<HealthView cluster={cluster} />);
    await screen.findByRole("list", { name: "At a glance" });
    expect(screen.getByText(localDates(message))).toBeInTheDocument();
    expect(screen.queryByText(/2026-11-20/u)).not.toBeInTheDocument();
  });

  it("says the autoscaler brings workers to a pool at none, which keeps the control plane to itself", async () => {
    const atNone = {
      name: "md-0",
      desired: 0,
      ready: 0,
      available: 0,
      upToDate: 0,
      rollingOut: false,
    };
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          nodes: {
            items: degraded.nodes.items.filter((n) => n.role === "control-plane"),
          },
          pools: { items: [{ ...atNone, autoscaling: { min: 0, max: 3 } }] },
        },
      },
    });
    render(<HealthView cluster={cluster} />);

    const tiles = within(await screen.findByRole("list", { name: "At a glance" }));
    expect(
      tiles.getByRole("link", {
        name: /Workers\s*None\s*Autoscaled from 0/u,
      }),
    ).toBeInTheDocument();
  });

  it.each([
    { silenced: { change: true }, tile: "glance-progress" },
    { silenced: undefined, tile: "glance-error" },
  ])("marks workers that are all down $tile with silence $silenced", async ({ silenced, tile }) => {
    const [cp, worker] = degraded.nodes.items;
    fakeServer({
      [healthPath]: { body: { ...degraded, nodes: { items: [cp, { ...worker, ready: false, silenced }] } } },
    });
    render(<HealthView cluster={cluster} />);
    const tiles = within(await screen.findByRole("list", { name: "At a glance" }));
    expect(tiles.getByRole("link", { name: /Workers\s*0 of 1 ready/u })).toHaveClass(tile);
  });

  it("says on the pool's line that its autoscaler does not run, and why", async () => {
    const pool = { name: "md-0", desired: 1, ready: 1, available: 1, upToDate: 1, rollingOut: false };
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          pools: {
            items: [
              { ...pool, autoscaling: { min: 0, max: 3 }, autoscalerDown: "Autoscaler not running: ImagePullBackOff" },
            ],
          },
        },
      },
    });
    render(<HealthView cluster={cluster} />);

    await expect(screen.findByText("Autoscaler not running: ImagePullBackOff")).resolves.toBeInTheDocument();
  });

  it("says of a node not ready what the machines say: on its way, down, or not reporting", async () => {
    const [, worker] = degraded.nodes.items;
    const node = (name: string, how: { down?: boolean; silent?: boolean }) => ({
      ...worker,
      name,
      ready: false,
      ...how,
    });
    fakeServer({
      [healthPath]: {
        body: {
          ...degraded,
          nodes: {
            items: [
              node("web-md-0-b", {}),
              node("web-md-0-c", { down: true }),
              node("web-md-0-d", { down: true, silent: true }),
            ],
          },
        },
      },
    });
    render(<HealthView cluster={cluster} />);
    const starting = within(await screen.findByRole("row", { name: /^web-md-0-b/u }));
    expect(starting.getByText("Not ready")).toHaveClass("status-progress");
    expect(within(screen.getByRole("row", { name: /^web-md-0-c/u })).getByText("Not ready")).toHaveClass(
      "status-error",
    );
    expect(within(screen.getByRole("row", { name: /^web-md-0-d/u })).getByText("Not reporting")).toHaveClass(
      "status-error",
    );
  });

  it("asks again more often while the cluster is not healthy", async () => {
    const routes: Record<string, Route> = { [healthPath]: { body: degraded } };
    const calls = fakeServer(routes);
    vi.useFakeTimers({ shouldAdvanceTime: true });
    render(<HealthView cluster={cluster} />);
    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(reads(calls, healthPath)).toBe(2);

    routes[healthPath] = {
      body: { ...degraded, verdict: "healthy", attention: [] },
    };
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    await expect(screen.findByText("Available", { selector: ".verdict *" })).resolves.toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    expect(reads(calls, healthPath)).toBe(3);
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(reads(calls, healthPath)).toBe(4);
    vi.useRealTimers();
  });

  it("offers Report a problem for an unwell cluster, with its first failure, and not for a healthy one", async () => {
    const calls = fakeServer({
      [healthPath]: { body: degraded },
      "POST /api/clusters/default/web/problem": { body: { url: "https://example.test/new" } },
    });
    const user = userEvent.setup({ delay: null });
    const { unmount } = render(<HealthView cluster={cluster} />);
    await user.click(await screen.findByRole("button", { name: "Report a problem" }));
    await expect(screen.findByRole("link", { name: "Open the report form" })).resolves.toBeInTheDocument();
    expect(calls.find((c) => c.key === "POST /api/clusters/default/web/problem")?.body).toStrictEqual({
      step: "Health: degraded",
      error: "Pod shop/api-7d9f: CrashLoopBackOff: Exited with code 1, 4 minutes ago.",
    });
    unmount();
    fakeServer({ [healthPath]: { body: { ...degraded, verdict: "healthy", attention: [] } } });
    render(<HealthView cluster={cluster} />);
    await expect(screen.findByText("Available", { selector: ".verdict *" })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Report a problem" })).not.toBeInTheDocument();
  });

  it("gives the verdict the cluster's badge gives, also where only the controller has failed", async () => {
    fakeServer({
      [healthPath]: {
        body: { ...degraded, verdict: "healthy", attention: [] },
      },
    });
    render(
      <HealthView
        cluster={{
          ...cluster,
          controllerError: "Proxmox VE task UPID:pve1 failed: no space",
        }}
      />,
    );
    await expect(screen.findByText("Error", { selector: ".verdict *" })).resolves.toBeInTheDocument();
    expect(screen.queryByText("Available", { selector: ".verdict *" })).not.toBeInTheDocument();
  });

  it("greys the tiles out while the last read failed, until one succeeds", async () => {
    const routes: Record<string, Route> = { [healthPath]: { body: degraded } };
    fakeServer(routes);
    vi.useFakeTimers({ shouldAdvanceTime: true });
    render(<HealthView cluster={cluster} />);
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("glance-stale");
    expect(screen.queryByText(/^Stale/u)).not.toBeInTheDocument();

    routes[healthPath] = {
      status: 502,
      body: { error: "the management cluster does not answer" },
    };
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    await expect(screen.findByRole("list", { name: "At a glance, stale" })).resolves.toHaveClass("glance-stale");
    expect(screen.getByText(/^Stale, read at/u)).toHaveClass("hint-warning");
    expect(screen.getByText("Degraded")).toBeInTheDocument();

    routes[healthPath] = { body: degraded };
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("glance-stale");
    vi.useRealTimers();
  });

  it("greys the tiles out once a read hangs, and reads again once it is given up", async () => {
    const routes: Record<string, Route> = { [healthPath]: { body: degraded } };
    const calls = fakeServer(routes);
    vi.useFakeTimers({ shouldAdvanceTime: true });
    render(<HealthView cluster={cluster} />);
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("glance-stale");

    routes[healthPath] = held().route;
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(screen.getByRole("list", { name: "At a glance" })).not.toHaveClass("glance-stale");
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(screen.getByRole("list", { name: "At a glance, stale" })).toHaveClass("glance-stale");
    expect(screen.getByText(/^Stale, read at/u)).toBeInTheDocument();
    expect(reads(calls, healthPath)).toBe(2);

    routes[healthPath] = { body: degraded };
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("glance-stale");
    vi.useRealTimers();
  });

  it("filters the events by where they come from", async () => {
    fakeServer({ [healthPath]: { body: degraded } });
    const user = userEvent.setup({ delay: null });
    render(<HealthView cluster={cluster} />);

    await expect(screen.findByText("Back-off restarting failed container api")).resolves.toBeInTheDocument();
    expect(screen.getByText("Created machine web-md-0-a")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cluster API" }));
    expect(screen.queryByText("Back-off restarting failed container api")).not.toBeInTheDocument();
    expect(screen.getByText("Created machine web-md-0-a")).toBeInTheDocument();
  });

  it("folds a settling node's events into one line that opens", async () => {
    fakeServer({ [healthPath]: { body: degraded } });
    const user = userEvent.setup({ delay: null });
    render(<HealthView cluster={cluster} />);

    const line = await screen.findByRole("button", { name: "23 start-up events, settled" });
    expect(line).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText("cni plugin not ready")).not.toBeInTheDocument();
    await user.click(line);
    expect(screen.getByText("cni plugin not ready")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cluster API" }));
    expect(screen.getByRole("button", { name: "23 start-up events, settled" })).toBeInTheDocument();
  });
});
