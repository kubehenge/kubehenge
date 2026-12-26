import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { JSX } from "react";
import { describe, expect, it } from "vitest";

import { noAnswer } from "./api";
import { App } from "./App";
import { fakeServer, held, type Route } from "./fake-server";
import { changeLines } from "./plan-rows";
import type { Cluster, Machine } from "./types";
import { ChecksList, needsAccepting, stillChecking, useChecks, type Check } from "./Upgrade";

const gib = 1_073_741_824;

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
  variables: {},
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
};

const path = "/api/clusters/clusters/web";

const session = { "GET /api/session": { body: { user: "dev@pve", csrf: "c" } } };

const pools = (...list: [string, number][]): Cluster => ({
  ...cluster,
  workerPools: list.map(([name, replicas]) => ({ name, class: "worker", replicas })),
});

const text = async (found: Promise<HTMLElement>): Promise<string | null> => {
  const element = await found;
  return element.textContent;
};

const controlPlane = (name: string, on: string): Machine => ({
  name,
  node: name,
  role: "control-plane",
  phase: "Running",
  ready: true,
  created: cluster.created,
  proxmoxNode: on,
});

describe("review plan", () => {
  it("keeps Apply off until every check has answered", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const grown: Cluster = { ...cluster, workerPools: [{ name: "md-0", class: "worker", replicas: 2 }] };
    const health = held();
    const calls = fakeServer({
      ...session,
      [`GET ${path}`]: { body: cluster },
      [`GET ${path}/health`]: health.route,
      [`POST ${path}/plan`]: { body: { cluster: grown, changes: [{ setting: "workerPools", effect: "scales" }] } },
      [`PATCH ${path}`]: { body: grown },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.clear(dialog.getByLabelText("Workers"));
    await user.type(dialog.getByLabelText("Workers"), "2");
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    expect(plan.getAllByText("Checking")).not.toHaveLength(0);
    expect(plan.getByRole("button", { name: "Apply" })).toBeDisabled();
    await user.click(plan.getByRole("button", { name: "Apply" }));
    health.answer({
      body: {
        verdict: "degraded",
        attention: [{ severity: "error", section: "nodes", what: "Node web-md-0-a not ready" }],
        nodes: { items: [] },
      },
    });
    // The degraded answer asks for the risks to be accepted, and nothing went out before it.
    await expect(plan.findByRole("checkbox", { name: "Accept the risks" })).resolves.toBeInTheDocument();
    expect(plan.getByRole("button", { name: "Apply" })).toBeDisabled();
    expect(calls.map((c) => c.key).filter((k) => k.startsWith("PATCH"))).toStrictEqual([]);
  });

  it("asks again for the risks once a later answer comes", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const grown: Cluster = { ...cluster, workerPools: [{ name: "md-0", class: "worker", replicas: 2 }] };
    const health = held();
    fakeServer({
      ...session,
      [`GET ${path}`]: { body: cluster },
      [`GET ${path}/health`]: health.route,
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      // A change that replaces the workers asks for the risks before any check answers.
      [`POST ${path}/plan`]: { body: { cluster: grown, changes: [{ setting: "workerPools", effect: "workers" }] } },
      [`PATCH ${path}`]: { body: grown },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.clear(dialog.getByLabelText("Workers"));
    await user.type(dialog.getByLabelText("Workers"), "2");
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    expect(plan.queryByRole("checkbox", { name: "Accept the risks" })).not.toBeInTheDocument();
    health.answer({
      body: {
        verdict: "degraded",
        attention: [{ severity: "error", section: "nodes", what: "Node web-md-0-a not ready" }],
        nodes: { items: [] },
      },
    });
    await expect(plan.findByText("1 problem")).resolves.toBeInTheDocument();
    await expect(plan.findByRole("checkbox", { name: "Accept the risks" })).resolves.not.toBeChecked();
    expect(plan.getByRole("button", { name: "Apply" })).toBeDisabled();
  });
});

describe("a node list that fails", () => {
  const failures: { kind: string; route: Route; cause: string }[] = [
    {
      kind: "answers 500",
      route: { status: 500, body: { error: "Proxmox VE did not answer" } },
      cause: "Proxmox VE did not answer",
    },
    {
      kind: "times out",
      // A request past its deadline is aborted, and the fetch fails as here.
      route: () => Promise.reject(new DOMException("The operation was aborted.", "AbortError")),
      cause: noAnswer,
    },
  ];

  it.each(failures)(
    "leaves the Nodes and Memory lines unchecked, a risk to accept, when it $kind",
    async ({ route, cause }) => {
      window.history.replaceState(null, "", "/clusters/clusters/web");
      const sized: Cluster = { ...cluster, variables: { workerMachine: { cores: 4, memoryMiB: 8192, diskGiB: 50 } } };
      const grown: Cluster = { ...sized, workerPools: [{ name: "md-0", class: "worker", replicas: 2 }] };
      const calls = fakeServer({
        ...session,
        [`GET ${path}`]: { body: sized },
        [`GET ${path}/health`]: { body: { verdict: "healthy", attention: [], nodes: { items: [] } } },
        "GET /api/proxmox/nodes": route,
        [`POST ${path}/plan`]: { body: { cluster: grown, changes: [{ setting: "workerPools", effect: "scales" }] } },
        [`PATCH ${path}`]: { body: grown },
      });
      const user = userEvent.setup({ delay: null });
      render(<App />);
      await user.click(await screen.findByRole("button", { name: "Scale" }));
      const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
      await user.clear(dialog.getByLabelText("Workers"));
      await user.type(dialog.getByLabelText("Workers"), "2");
      await user.click(dialog.getByRole("button", { name: "Add to plan" }));
      await user.click(await screen.findByRole("button", { name: "Review plan" }));
      const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
      const checks = within(plan.getByLabelText("Before applying"));
      await waitFor(() => expect(checks.queryByText("Checking")).toBeNull());
      for (const what of ["Nodes", "Memory"]) {
        const line = checks.getByText(what, { selector: "dt" }).nextElementSibling;
        expect(line).toHaveTextContent("Could not be checked");
        expect(line).toHaveTextContent(cause);
      }
      expect(plan.getByRole("button", { name: "Apply" })).toBeDisabled();
      await user.click(plan.getByRole("checkbox", { name: "Accept the risks" }));
      await user.click(plan.getByRole("button", { name: "Apply" }));
      await waitFor(() => expect(calls.map((c) => c.key)).toContain(`PATCH ${path}`));
    },
  );
});

describe("the Scale dialog and Review plan", () => {
  it("count an autoscaled pool at its new most for the addresses", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const autoscaled: Cluster = {
      ...cluster,
      workerPools: [{ name: "md-0", class: "worker", replicas: 1, autoscaling: { min: 1, max: 3 } }],
      variables: { network: { addresses: ["10.0.0.21-10.0.0.40"], prefix: 24, gateway: "10.0.0.1" } },
    };
    const raised: Cluster = {
      ...autoscaled,
      workerPools: [{ name: "md-0", class: "worker", replicas: 1, autoscaling: { min: 1, max: 10 } }],
    };
    fakeServer({
      ...session,
      [`GET ${path}`]: { body: autoscaled },
      [`POST ${path}/plan`]: { body: { cluster: raised, changes: [{ setting: "autoscaling", effect: "scales" }] } },
      [`PATCH ${path}`]: { body: raised },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.clear(dialog.getByLabelText("Most workers"));
    await user.type(dialog.getByLabelText("Most workers"), "10");
    const inDialog = await text(dialog.findByText(/spare$/u));
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    const inPlan = await text(plan.findByText(/spare$/u));
    expect({ inDialog, inPlan }).toStrictEqual({ inDialog: "9 spare", inPlan: "9 spare" });
  });

  it("count no workers for the memory of a control-plane change alone", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const autoscaled: Cluster = {
      ...cluster,
      workerPools: [{ name: "md-0", class: "worker", replicas: 1, autoscaling: { min: 1, max: 10 } }],
      variables: {
        controlPlaneMachine: { cores: 2, memoryMiB: 4096, diskGiB: 30 },
        workerMachine: { cores: 4, memoryMiB: 8192, diskGiB: 50 },
      },
    };
    const three: Cluster = { ...autoscaled, controlPlane: { ...autoscaled.controlPlane, desired: 3 } };
    fakeServer({
      ...session,
      [`GET ${path}`]: { body: autoscaled },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true, memory: 0, maxMemory: 40 * gib }] },
      [`POST ${path}/plan`]: {
        body: { cluster: three, changes: [{ setting: "controlPlaneReplicas", effect: "scales" }] },
      },
      [`PATCH ${path}`]: { body: three },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.selectOptions(dialog.getByLabelText("Control-plane nodes"), "3");
    const inDialog = await text(within(dialog.getByLabelText("Before scaling")).findByText(/free$/u));
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    const inPlan = await text(within(plan.getByLabelText("Before applying")).findByText(/free$/u));
    expect({ inDialog, inPlan }).toStrictEqual({ inDialog: "40.0 GiB free", inPlan: "40.0 GiB free" });
  });
});

describe("the Scale dialog's memory", () => {
  it("warns of a pool as its Memory line counts it", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const autoscaled: Cluster = {
      ...cluster,
      workerPools: [{ name: "md-0", class: "worker", replicas: 2, autoscaling: { min: 1, max: 5 } }],
      variables: { workerMachine: { cores: 4, memoryMiB: 8192, diskGiB: 50 } },
    };
    fakeServer({
      ...session,
      [`GET ${path}`]: { body: autoscaled },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true, memory: 0, maxMemory: 20 * gib }] },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    const most = dialog.getByLabelText("Most workers");
    // From 5 to 6 adds one worker of 8 GiB, which 20 GiB free holds.
    await user.clear(most);
    await user.type(most, "6");
    const memory = (): Element | null =>
      within(dialog.getByLabelText("Before scaling")).getByText("Memory", { selector: "dt" }).nextElementSibling;
    await waitFor(() => expect(memory()).toHaveTextContent("20.0 GiB free"));
    expect(dialog.queryByText(/more workers? needs?/u)).toBeNull();
    // From 5 to 8 adds three, 24 GiB, and both say so.
    await user.clear(most);
    await user.type(most, "8");
    await waitFor(() => expect(memory()).toHaveTextContent("Needs 24.0 GiB, 20.0 GiB free"));
    expect(dialog.getByText("3 more workers need 24.0 GiB, the nodes have 20.0 GiB free")).toBeInTheDocument();
  });
});

describe("the memory line of a plan", () => {
  it("counts the workers a raised most may add", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const sized = {
      controlPlaneMachine: { cores: 2, memoryMiB: 4096, diskGiB: 30 },
      workerMachine: { cores: 4, memoryMiB: 8192, diskGiB: 50 },
    };
    const autoscaled: Cluster = {
      ...cluster,
      workerPools: [{ name: "md-0", class: "worker", replicas: 1, autoscaling: { min: 1, max: 3 } }],
      variables: sized,
    };
    const raised: Cluster = {
      ...autoscaled,
      workerPools: [{ name: "md-0", class: "worker", replicas: 1, autoscaling: { min: 1, max: 10 } }],
    };
    fakeServer({
      ...session,
      [`GET ${path}`]: { body: autoscaled },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true, memory: 0, maxMemory: 40 * gib }] },
      [`POST ${path}/plan`]: { body: { cluster: raised, changes: [{ setting: "autoscaling", effect: "scales" }] } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.clear(dialog.getByLabelText("Most workers"));
    await user.type(dialog.getByLabelText("Most workers"), "10");
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
    // Seven more workers of 8 GiB each.
    await expect(
      within(plan.getByLabelText("Before applying")).findByText("Needs 56.0 GiB, 40.0 GiB free"),
    ).resolves.toBeInTheDocument();
  });
});

describe("the staged bar", () => {
  it("says a deleted pool is deleted", () => {
    const before = pools(["md-0", 1], ["gpu", 2]);
    const after = pools(["md-0", 1]);
    expect(changeLines({ before, after }, [{ setting: "workerPools", effect: "scales" }])).toStrictEqual([
      "gpu: deleted",
    ]);
    expect(changeLines({ before, after }, [{ setting: "pools", effect: "scales" }])).toStrictEqual(["gpu: deleted"]);
  });

  it("keeps the default pool apart from a user's pool named workers", () => {
    const before = pools(["md-0", 1], ["workers", 2]);
    const after = pools(["md-0", 2], ["workers", 3]);
    expect(changeLines({ before, after }, [{ setting: "workerPools", effect: "scales" }])).toStrictEqual([
      "md-0: 1 to 2",
      "workers: 2 to 3",
    ]);
    expect(
      changeLines({ before: pools(["md-0", 1], ["gpu", 2]), after: pools(["md-0", 2], ["gpu", 2]) }, [
        { setting: "workerPools", effect: "scales" },
      ]),
    ).toStrictEqual(["Workers: 1 to 2"]);
  });
});

describe("a Proxmox VE node the appliance cannot reach", () => {
  it("is up, with its machines ready and counted, and a warning in Review plan", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const placed: Cluster = {
      ...cluster,
      controlPlane: { desired: 3, ready: 3, available: 3, upToDate: 3 },
      machines: [controlPlane("a", "pve1"), controlPlane("b", "pve2"), controlPlane("c", "pve3")],
    };
    const grown: Cluster = { ...placed, workerPools: [{ name: "md-0", class: "worker", replicas: 2 }] };
    fakeServer({
      ...session,
      [`GET ${path}`]: { body: placed },
      "GET /api/clusters": { body: [placed] },
      "GET /api/proxmox/nodes": {
        body: [
          { node: "pve1", online: true },
          { node: "pve2", online: true },
          { node: "pve3", online: false, fault: "HTTP 596: certificate verify failed" },
        ],
      },
      [`POST ${path}/plan`]: { body: { cluster: grown, changes: [{ setting: "workerPools", effect: "scales" }] } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const map = await screen.findByRole("region", { name: "Placement" });
    await expect(within(map).findByText("Not answering, 1 control plane")).resolves.toBeInTheDocument();
    expect(within(map).getByRole("link", { name: "c, control plane, Ready" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Scale" }));
    const dialog = within(screen.getByRole("dialog", { name: "Scale web" }));
    await user.clear(dialog.getByLabelText("Workers"));
    await user.type(dialog.getByLabelText("Workers"), "2");
    await user.click(dialog.getByRole("button", { name: "Add to plan" }));
    await user.click(await screen.findByRole("button", { name: "Review plan" }));
    const checks = within(
      within(screen.getByRole("dialog", { name: "Review plan" })).getByLabelText("Before applying"),
    );
    await expect(checks.findByText("pve3 not answering")).resolves.toBeInTheDocument();
    await waitFor(() => expect(checks.queryByText(/offline/u)).toBeNull());
  });
});

const found = new Map<string, Check>();

function Checks({
  before,
  after = before,
  version,
}: {
  before: Cluster;
  after?: Cluster;
  version?: string;
}): JSX.Element {
  const checks = useChecks({ before, after, version });
  for (const check of checks) {
    found.set(check.what, check);
  }
  return <ChecksList checks={checks} healthPath="/" label="Checks" />;
}

const line = (what: string): HTMLElement | null =>
  within(screen.getByLabelText("Checks")).getByText(what, { selector: "dt" }).parentElement;

const accepting = (what: string): boolean => needsAccepting([found.get(what)].filter((ch) => ch !== undefined));

describe("the checks of a change", () => {
  const hardened: Cluster = { ...cluster, variables: { cis: true } };
  const refused = [{ namespace: "shop", name: "web-1", reasons: ["runs as root"] }];

  it("repeat the pods Pod Security would refuse, and ask nothing for them", async () => {
    fakeServer({ [`GET ${path}/pod-security-check`]: { body: { checked: 3, truncated: false, refused } } });
    render(<Checks before={cluster} after={hardened} />);
    await expect(screen.findByText("1 would be refused")).resolves.toBeInTheDocument();
    expect(line("Pods")).toHaveTextContent("shop/web-1");
    expect({ accept: accepting("Pods") }).toStrictEqual({ accept: false });
  });

  it("check the pods against baseline when a change starts to enforce it", async () => {
    fakeServer({
      [`GET ${path}/pod-security-check?level=baseline`]: { body: { checked: 3, truncated: false, refused } },
    });
    const baseline: Cluster = { ...cluster, variables: { podSecurity: { admission: "baseline" } } };
    render(<Checks before={cluster} after={baseline} />);
    await expect(screen.findByText("1 would be refused")).resolves.toBeInTheDocument();
  });

  it("never pass pods that could not be read", async () => {
    fakeServer({
      [`GET ${path}/pod-security-check`]: {
        body: { checked: 0, truncated: false, refused: [], skipped: "The cluster could not be reached" },
      },
    });
    render(<Checks before={cluster} after={hardened} />);
    await waitFor(() => expect(line("Pods")).toHaveTextContent("Not checked"));
    expect(line("Pods")).toHaveTextContent("The cluster could not be reached");
    expect(line("Pods")).toHaveTextContent("Try now");
    expect({ accept: accepting("Pods") }).toStrictEqual({ accept: false });
  });

  it("hold no change back while the pods are being checked", async () => {
    fakeServer({ [`GET ${path}/pod-security-check`]: held().route });
    render(<Checks before={cluster} after={hardened} />);
    await expect(screen.findByText("Checking")).resolves.toBeInTheDocument();
    const waits = stillChecking([...found.values()].filter((ch) => ch.what === "Pods"));
    expect({ waits }).toStrictEqual({ waits: false });
  });

  it.each([
    { what: "none", variables: {}, backups: undefined, text: "None" },
    {
      what: "Velero's newest",
      variables: { backups: { enabled: true } },
      backups: new Date(Date.now() - 14 * 3_600_000).toISOString(),
      text: "14h ago",
    },
  ])("tell of the last backup, $what, and ask nothing for it", async ({ variables, backups, text: said }) => {
    fakeServer({
      [`GET ${path}/backups`]: {
        body: { enabled: true, reachable: true, lastBackup: backups, backups: [], restores: [], sources: [] },
      },
    });
    render(<Checks before={{ ...cluster, variables }} version="v1.37.1+k3s1" />);
    await waitFor(() => expect(line("Backup")).toHaveTextContent(said));
    expect({ accept: accepting("Backup") }).toStrictEqual({ accept: false });
  });

  it("name a node that is not answering once, under Health", async () => {
    const placed: Cluster = { ...cluster, machines: [controlPlane("c", "pve3")] };
    fakeServer({
      [`GET ${path}/health`]: {
        body: {
          verdict: "degraded",
          attention: [{ severity: "error", section: "nodes", what: "pve3 not answering" }],
          nodes: { items: [] },
        },
      },
      "GET /api/proxmox/nodes": { body: [{ node: "pve3", online: false, fault: "HTTP 596" }] },
    });
    render(<Checks before={placed} />);
    await expect(screen.findByText("1 problem")).resolves.toBeInTheDocument();
    expect(screen.queryByText("Nodes", { selector: "dt" })).not.toBeInTheDocument();
  });
});
