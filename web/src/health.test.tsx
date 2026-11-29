import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { fakeServer, held, reads, type Route } from "./fake-server";
import { standing } from "./fleet";
import { HealthView } from "./Health";
import type { Cluster, ClusterHealth, FleetHealth, UnwellPod } from "./types";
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
    ],
  },
  logs: true,
};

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
    expect(tiles.getByRole("link", { name: /Unhealthy pods\s*1/u })).toHaveAttribute("href", "#health-pods");
    expect(tiles.getByRole("link", { name: /Add-ons\s*1 of 2 deployed/u })).toHaveAttribute("href", "#health-addons");
    expect(screen.getByRole("link", { name: "Pod shop/api-7d9f: CrashLoopBackOff" })).toHaveAttribute(
      "href",
      "#health-pods",
    );
    // The backups view, not this page, has the details of the cluster's backups.
    expect(screen.getByRole("link", { name: "Backups overdue" })).toHaveAttribute(
      "href",
      "/clusters/default/web/backups",
    );
    // A machine's row is where what holds it up is acted on.
    expect(screen.getByRole("link", { name: "Worker web-md-0-a cordoned" })).toHaveAttribute(
      "href",
      "/clusters/default/web/machines?machine=web-md-0-a",
    );
    expect(screen.getByText("Memory pressure")).toBeInTheDocument();
    expect(screen.getByLabelText("web-cp-a's memory use")).toHaveAttribute("value", "2147483648");
    expect(screen.getAllByRole("link", { name: "Headlamp" })[0]).toHaveAttribute(
      "href",
      "https://pve.home.arpa:8444/c/default.web/pods/shop/api-7d9f",
    );

    await user.click(within(screen.getByRole("row", { name: /^api-7d9f/u })).getByRole("button", { name: "Logs" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Logs of api-7d9f" }));
    await expect(dialog.findByLabelText("Log of api")).resolves.toHaveTextContent("panic: no database");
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

  it("lists the alerts that fire, and links each from what needs a look", async () => {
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
              {
                name: "TargetDown",
                title: "Target down",
                severity: "warning",
                namespace: "kube-system",
                since: minutesAgo(30),
              },
            ],
          },
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    const link = await screen.findByRole("link", {
      name: "Node not ready",
    });
    expect(link).toHaveAttribute("href", "#health-alerts");
    expect(screen.getByRole("heading", { name: "Alerts" })).toBeInTheDocument();
    const target = screen.getByRole("row", { name: /Target down/u });
    expect(within(target).getByText("in kube-system")).toBeInTheDocument();
    expect(within(target).getByText("Warning")).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /^Node not ready/u })).getByText("Critical")).toBeInTheDocument();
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

    await expect(screen.findByRole("link", { name: "Clock skew on web-cp-a" })).resolves.toHaveAttribute(
      "href",
      "/clusters/default/web/machines?machine=web-cp-a",
    );
    expect(screen.getByRole("link", { name: "Taint drift on web-md-0-a" })).toHaveAttribute(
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
              what: "Proxmox VE node pve2 clock is off by 1m35s",
              message: "The node's clock is ahead of this machine's.",
            },
          ],
        },
      },
    });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    await expect(screen.findByRole("link", { name: "Worker web-md-0-a: clock not synced" })).resolves.toHaveAttribute(
      "href",
      "/clusters/default/web/machines?machine=web-md-0-a",
    );
    expect(screen.getByText("Proxmox VE node pve2 clock is off by 1m35s")).toBeInTheDocument();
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

    const row = within(await screen.findByRole("row", { name: /Something odd/u }));
    expect(row.getByText("Something odd")).toBeInTheDocument();
    expect(row.queryByRole("link", { name: "Something odd" })).not.toBeInTheDocument();
  });

  it("warns of a Proxmox VE node that is not reachable, with the fix, and drops the row once it answers", async () => {
    const docs = "https://kubehenge.dev/troubleshooting#a-node-is-online-but-not-reachable";
    const item = {
      severity: "warning" as const,
      section: "nodes",
      what: "Proxmox VE node not reachable",
      message:
        "Not reachable through the cluster: pve3 (HTTP 596: certificate verify failed). Run this on that node, then restart pveproxy:",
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
    const row = within(await screen.findByRole("row", { name: /Proxmox VE node not reachable/u }));
    expect(row.getByText(/pve3 \(HTTP 596: certificate verify failed\)/u)).toBeInTheDocument();
    expect(row.getByText("pvecm updatecerts --force").tagName).toBe("CODE");
    expect(row.getByRole("link", { name: "How to fix" })).toHaveAttribute("href", docs);
    expect(standing(cluster, fleet("degraded", [item]))).toMatchObject({
      group: "needs",
      state: "warning",
      verdict: "Degraded",
      reason: "Proxmox VE node not reachable",
    });
    unmount();

    fakeServer({ [healthPath]: { body: { ...degraded, verdict: "healthy", attention: [] } } });
    render(<HealthView cluster={cluster} headlamp={undefined} />);
    await screen.findByRole("list", { name: "At a glance" });
    expect(screen.queryByText("Proxmox VE node not reachable")).not.toBeInTheDocument();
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
    const row = within(await screen.findByRole("row", { name: /A fix/u }));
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

    const versions = within(await screen.findByRole("row", { name: /Proxmox VE 8 and 9 nodes in one cluster/u }));
    expect(versions.getByText("Proxmox VE 8: pve1, pve3. Proxmox VE 9: pve2.")).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /VMs differ in interface MTU/u })).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /HA rules wait for the Proxmox VE upgrade/u })).toBeInTheDocument();
  });

  it("shows no alerts section for a cluster without monitoring", async () => {
    fakeServer({ [healthPath]: { body: degraded } });
    render(<HealthView cluster={cluster} headlamp={undefined} />);

    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Alerts" })).not.toBeInTheDocument();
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

  it("labels every cell of the nodes, pods and add-ons for the stacked phone layout", async () => {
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
    expect(heads).toStrictEqual(
      expect.arrayContaining([
        ["Name", "Status", "CPU", "Memory", "Pods", "Kubelet", "Up"],
        ["Pod", "Node", "Status", "Restarts", "Since", "Actions"],
      ]),
    );
    // Each cell after the heading cell names its column, which the phone layout shows beside the value.
    const labels = stacked.map((t) =>
      [...t.querySelectorAll<HTMLElement>("tbody tr:first-child td:not(.row-action)")]
        .slice(1)
        .map((c) => c.dataset["label"]),
    );
    expect(labels).toStrictEqual(
      expect.arrayContaining([
        ["Status", "CPU", "Memory", "Pods", "Kubelet", "Up"],
        ["Node", "Status", "Restarts", "Since"],
      ]),
    );
  });

  it("gives a cluster with no health checks a warning and keeps the raw conditions behind Details", async () => {
    fakeServer({
      [healthPath]: { body: { ...degraded, healthChecks: { items: [] } } },
    });
    render(<HealthView cluster={cluster} />);

    const tiles = within(await screen.findByRole("list", { name: "At a glance" }));
    const tile = tiles.getByRole("link", { name: /Health checks\s*None/u });
    expect(tile).toHaveClass("tile-warning");
    expect(screen.getAllByText("Details").length).toBeGreaterThan(0);
  });

  it("writes the dates of the raw conditions as the warning above them does", async () => {
    fakeServer({ [healthPath]: { body: degraded } });
    const message = "Certificates run out on 2026-11-20, last requested 2026-10-12.";
    render(
      <HealthView
        cluster={{ ...cluster, conditions: [{ type: "Paused", status: "True", message, since: minutesAgo(80) }] }}
      />,
    );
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
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("tiles-stale");
    expect(screen.queryByText(/^Stale/u)).not.toBeInTheDocument();

    routes[healthPath] = {
      status: 502,
      body: { error: "the management cluster does not answer" },
    };
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    await expect(screen.findByRole("list", { name: "At a glance, stale" })).resolves.toHaveClass("tiles-stale");
    expect(screen.getByText(/^Stale, read at/u)).toHaveClass("hint-warning");
    expect(screen.getByText("Degraded")).toBeInTheDocument();

    routes[healthPath] = { body: degraded };
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("tiles-stale");
    vi.useRealTimers();
  });

  it("greys the tiles out once a read hangs, and reads again once it is given up", async () => {
    const routes: Record<string, Route> = { [healthPath]: { body: degraded } };
    const calls = fakeServer(routes);
    vi.useFakeTimers({ shouldAdvanceTime: true });
    render(<HealthView cluster={cluster} />);
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("tiles-stale");

    routes[healthPath] = held().route;
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(screen.getByRole("list", { name: "At a glance" })).not.toHaveClass("tiles-stale");
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(screen.getByRole("list", { name: "At a glance, stale" })).toHaveClass("tiles-stale");
    expect(screen.getByText(/^Stale, read at/u)).toBeInTheDocument();
    expect(reads(calls, healthPath)).toBe(2);

    routes[healthPath] = { body: degraded };
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    await expect(screen.findByRole("list", { name: "At a glance" })).resolves.not.toHaveClass("tiles-stale");
    vi.useRealTimers();
  });

  it("filters the events by where they come from", async () => {
    fakeServer({ [healthPath]: { body: degraded } });
    const user = userEvent.setup({ delay: null });
    render(<HealthView cluster={cluster} />);

    await expect(screen.findByText("Back-off restarting failed container api")).resolves.toBeInTheDocument();
    expect(screen.getByText("Created machine web-md-0-a")).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText("From"), "management");
    expect(screen.queryByText("Back-off restarting failed container api")).not.toBeInTheDocument();
    expect(screen.getByText("Created machine web-md-0-a")).toBeInTheDocument();
  });
});
