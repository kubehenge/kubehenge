import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { fakeServer, held, type Route } from "./fake-server";
import { FleetFaults, ManagementHealthCard, healthVerdict } from "./ManagementHealth";
import type { ManagementHealth } from "./types";

function fix(): void {
  for (const b of screen.getAllByRole("button", { name: /^(?:Fix|Details)\b/u })) {
    fireEvent.click(b);
  }
}

function show(health: ManagementHealth): void {
  fakeServer({ "GET /api/setup/health": { status: 200, body: health } });
  render(<ManagementHealthCard />);
}

const ready = (name: string) => ({ name, ready: true, kubelet: "v1.34.1" });
const deployment = (namespace: string, name: string, readyCount = 1) => ({
  namespace,
  name,
  ready: readyCount,
  wanted: 1,
});

describe("the management cluster's health", () => {
  it("says when the storage is too slow for etcd, with a link to the docs", async () => {
    show({
      answers: true,
      verdict: "Healthy",
      nodes: [ready("mgmt-1")],
      slowStorage: { share: 0.12 },
    });
    await expect(screen.findByText("Storage slow for etcd")).resolves.toBeInTheDocument();
    fix();
    expect(screen.getByText("12% of etcd requests took over 1 s.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Docs" })).toHaveAttribute(
      "href",
      "https://kubehenge.dev/docs/clusters#storage-slow-for-etcd",
    );
  });

  it("names the specs that are not backed up", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      specsUnstored: { clusters: ["default/web"], reason: "Access Denied.", since: "2027-03-01T12:00:00Z" },
    });
    await expect(screen.findByText("Specs not stored: default/web")).resolves.toBeInTheDocument();
    fix();
    expect(screen.getByText("Access Denied.")).toBeInTheDocument();
  });

  it("counts ready nodes and controllers and lists nothing more when all are", async () => {
    show({
      answers: true,
      verdict: "Healthy",
      nodes: [ready("mgmt-1"), ready("mgmt-2"), ready("mgmt-3")],
      controllers: [deployment("capi-system", "capi-controller-manager")],
    });
    await expect(screen.findByText("Healthy")).resolves.toBeInTheDocument();
    expect(screen.getByText("3 of 3 ready")).toBeInTheDocument();
    expect(screen.getByText("1 of 1 ready")).toBeInTheDocument();
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
  });

  it("names the nodes and controllers that are short", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1"), { name: "mgmt-2", ready: false, message: "Kubelet stopped posting node status" }],
      controllers: [
        deployment("capi-system", "capi-controller-manager"),
        deployment("capmox-system", "capmox-controller-manager", 0),
      ],
    });
    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    fix();
    const items = within(screen.getByRole("list", { name: "Problems" })).getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent("mgmt-2 not ready");
    expect(items[0]).toHaveTextContent("Kubelet stopped posting node status");
    expect(items[0]).toHaveTextContent("Check that its VM runs in Proxmox VE.");
    expect(items[1]).toHaveTextContent("capmox-system/capmox-controller-manager 0 of 1");
    expect(items[1]).toHaveTextContent("kubectl --kubeconfig management.kubeconfig -n capmox-system get pods");
    expect(screen.getByText("Nodes 1 of 2 · Controllers 1 of 2")).toBeInTheDocument();
  });

  it("does not count a controller that is still starting as a fault", async () => {
    show({
      answers: true,
      verdict: "Healthy",
      nodes: [ready("mgmt-1")],
      controllers: [{ ...deployment("kubehenge-system", "kubehenge-backup-store", 0), starting: true }],
    });
    await expect(screen.findByText("Healthy")).resolves.toBeInTheDocument();
    expect(screen.getByText("0 of 1 ready")).toBeInTheDocument();
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
    expect(screen.queryByText(/Controllers 0 of 1/u)).not.toBeInTheDocument();
  });

  it("names a Proxmox VE node that is online and does not answer forwarded calls, with its reason", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1")],
      controllers: [],
      proxmox: {
        ok: true,
        checked: "2026-01-02T12:00:00Z",
        unreachable: [{ node: "pve2", reason: "HTTP 596: certificate verify failed" }],
      },
    });
    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    expect(screen.queryByText("Reachable")).not.toBeInTheDocument();
    fix();
    const item = within(screen.getByRole("list", { name: "Problems" })).getByRole("listitem");
    expect(item).toHaveTextContent("pve2 certificate not trusted");
    expect(item).toHaveTextContent("Proxmox VE cannot verify its certificate.");
    expect(within(item).getByText("pvecm updatecerts --force && systemctl restart pveproxy").tagName).toBe("CODE");
  });

  it("says when the cluster does not answer, with the reason, what to check and a retry", async () => {
    show({ answers: false, verdict: "Not answering", error: "dial tcp 192.0.2.20:6443: connect: connection refused" });
    await expect(screen.findByText("Not answering")).resolves.toBeInTheDocument();
    expect(screen.getByText("dial tcp 192.0.2.20:6443: connect: connection refused")).toBeInTheDocument();
    expect(screen.getByText("Check that the management cluster's VMs run in Proxmox VE.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });

  it("marks the health stale while reading it again fails or hangs", async () => {
    const healthy = { answers: true, verdict: "Healthy", nodes: [ready("mgmt-1")], controllers: [] };
    const routes: Record<string, Route> = { "GET /api/setup/health": { body: healthy } };
    fakeServer(routes);
    vi.useFakeTimers({ shouldAdvanceTime: true });
    render(<ManagementHealthCard />);
    await expect(screen.findByText("Healthy")).resolves.toBeInTheDocument();
    expect(screen.queryByText("Stale")).not.toBeInTheDocument();

    routes["GET /api/setup/health"] = { status: 502, body: { error: "the management cluster does not answer" } };
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(screen.getByText("Stale")).toHaveAttribute("title", "the management cluster does not answer");
    expect(screen.getByText("1 of 1 ready")).toBeInTheDocument();

    routes["GET /api/setup/health"] = { body: healthy };
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(screen.queryByText("Stale")).not.toBeInTheDocument();

    routes["GET /api/setup/health"] = held().route;
    await act(() => vi.advanceTimersByTimeAsync(90_000));
    expect(screen.getByText("Stale")).toHaveAttribute("title", "No answer from Kubehenge. Check the connection.");

    routes["GET /api/setup/health"] = { body: healthy };
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(screen.queryByText("Stale")).not.toBeInTheDocument();
    vi.useRealTimers();
  });

  it("shows when the controller cannot reach the Proxmox VE API, with the reason behind Details", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1")],
      controllers: [deployment("capi-system", "capi-controller-manager")],
      proxmox: { ok: false, error: "lookup pve.internal: no such host", checked: "2026-01-02T12:00:00Z" },
    });
    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    expect(screen.getByText("Proxmox VE unreachable")).toBeInTheDocument();
    expect(screen.getByText("lookup pve.internal: no such host")).toBeInTheDocument();
  });

  it("shows a reachable Proxmox VE API as healthy", async () => {
    show({
      answers: true,
      verdict: "Healthy",
      nodes: [ready("mgmt-1")],
      controllers: [],
      proxmox: { ok: true, checked: "2026-01-02T12:00:00Z" },
    });
    await expect(screen.findByText("Healthy")).resolves.toBeInTheDocument();
    expect(screen.getByText("Reachable")).toBeInTheDocument();
  });

  it("names each token that is refused or lacks a privilege", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1")],
      controllers: [],
      proxmox: {
        ok: true,
        checked: "2026-01-02T12:00:00Z",
        tokens: [
          {
            name: "Controller",
            problem: "Privileges",
            title: "Proxmox VE privileges missing",
            message: "Controller token lacks Realm.AllocateUser on /access/realm/pve.",
          },
          {
            name: "Cluster team-a/web",
            problem: "Certificate",
            title: "Proxmox VE certificate not trusted",
            message: "Cluster team-a/web token cannot verify the API.",
          },
        ],
      },
    });
    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    const list = screen.getByRole("list", { name: "Problems" });
    expect(list).toHaveTextContent("Controller token lacks Realm.AllocateUser on /access/realm/pve.");
    expect(list).toHaveTextContent("Proxmox VE certificate not trusted");
  });

  it("shows a command in a token's message as code", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1")],
      controllers: [],
      proxmox: {
        ok: true,
        checked: "2026-01-02T12:00:00Z",
        tokens: [
          {
            name: "Controller",
            problem: "Privileges",
            title: "Proxmox VE privileges missing",
            message: "Grant it with `pveum acl modify /`.",
          },
        ],
      },
    });
    await screen.findByText("Degraded");
    fix();
    const code = screen.getByText("pveum acl modify /");
    expect(code.tagName).toBe("CODE");
    expect(screen.getByRole("list", { name: "Problems" })).not.toHaveTextContent("`");
  });

  it("warns when the token cannot see host maintenance", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1")],
      controllers: [],
      proxmox: { ok: true, blind: "Sys.Audit on /", checked: "2026-01-02T12:00:00Z" },
    });
    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    expect(screen.getByText("Maintenance not visible")).toBeInTheDocument();
    fix();
    expect(screen.getByText("Give the token the Sys.Audit on / privilege.")).toBeInTheDocument();
  });

  it("shows the pinned certificate note without calling the cluster degraded", async () => {
    show({
      answers: true,
      verdict: "Healthy",
      nodes: [ready("mgmt-1")],
      controllers: [],
      proxmoxNote: "Proxmox VE certificate pinned: renewal breaks the connection.",
    });
    await expect(screen.findByText("Healthy")).resolves.toBeInTheDocument();
    expect(screen.getByText("Proxmox VE certificate pinned: renewal breaks the connection.")).toBeInTheDocument();
  });

  it("says when Proxmox VE has no quorum", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1")],
      controllers: [],
      proxmox: { ok: true, noQuorum: true, checked: "2026-01-02T12:00:00Z" },
    });
    await expect(screen.findByText("No Proxmox VE quorum")).resolves.toBeInTheDocument();
  });

  it("counts the etcd members and calls the cluster degraded when one is not healthy", async () => {
    show({
      answers: true,
      verdict: "Degraded",
      nodes: [ready("mgmt-1")],
      controllers: [],
      etcd: { healthy: 2, members: 3 },
    });
    await expect(screen.findByText("Degraded")).resolves.toBeInTheDocument();
    expect(screen.getByText("etcd lost a member")).toBeInTheDocument();
    expect(screen.getByText("2 of 3 members are healthy.")).toBeInTheDocument();
    expect(screen.getByText("Nodes 1 of 1 · Controllers 0 of 0 · etcd 2 of 3")).toBeInTheDocument();
    expect(healthVerdict({ answers: true, verdict: "Healthy", etcd: { healthy: 3, members: 3 } }).text).toBe("Healthy");
  });

  it("answers for each Proxmox VE node whether it may reboot, and why not", async () => {
    fakeServer({
      "GET /api/setup/health": {
        body: {
          answers: true,
          verdict: "Healthy",
          nodes: [ready("mgmt-1")],
          controllers: [],
          etcd: { healthy: 3, members: 3 },
        },
      },
      "GET /api/appliance/reboot-ready": {
        body: {
          checked: "2026-01-02T12:00:00Z",
          ready: true,
          nodes: [
            { node: "pve1", ready: true },
            { node: "pve2", ready: false, blocker: "team-a/web: stopping pve2 would leave 1 of 3 etcd members" },
          ],
          answer: { ready: true },
        },
      },
    });
    render(<ManagementHealthCard />);
    const list = await screen.findByRole("list", { name: "Ready for reboot" });
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((i) => i.textContent),
    ).toStrictEqual(["Readypve1", "Waitpve2team-a/web: stopping pve2 would leave 1 of 3 etcd members"]);
  });

  it("says once why no node may reboot while a member is down", async () => {
    const blocker = "team-a/web: etcd member web-cp-1 on pve2 is not healthy: its VM is stopped";
    fakeServer({
      "GET /api/setup/health": {
        body: { answers: true, verdict: "Healthy", nodes: [ready("mgmt-1")], controllers: [] },
      },
      "GET /api/appliance/reboot-ready": {
        body: {
          checked: "2026-01-02T12:00:00Z",
          ready: false,
          blocker,
          nodes: [
            { node: "pve1", ready: false, blocker },
            { node: "pve2", ready: false, blocker },
          ],
          answer: { ready: false },
        },
      },
    });
    render(<ManagementHealthCard />);
    await expect(screen.findByText(blocker)).resolves.toBeInTheDocument();
    expect(screen.getAllByText(blocker)).toHaveLength(1);
    expect(screen.getAllByText("Wait")).toHaveLength(2);
  });

  it("lets a node go that holds no member of the degraded cluster, with the cluster as a note", async () => {
    const note = "team-a/web: etcd member web-cp-1 on pve2 is not healthy: its VM is stopped";
    fakeServer({
      "GET /api/setup/health": {
        body: { answers: true, verdict: "Healthy", nodes: [ready("mgmt-1")], controllers: [] },
      },
      "GET /api/appliance/reboot-ready": {
        body: {
          checked: "2026-01-02T12:00:00Z",
          ready: false,
          blocker: note,
          nodes: [
            {
              node: "pve1",
              ready: false,
              blocker: "team-a/web: stopping pve1 would leave 1 of 3 etcd members healthy",
            },
            { node: "pve4", ready: true, note },
          ],
          answer: { ready: false },
        },
      },
    });
    render(<ManagementHealthCard />);
    const text = await screen.findByText(note);
    expect(text).toHaveClass("muted");
    const list = await screen.findByRole("list", { name: "Ready for reboot" });
    expect(within(list).getByText("Ready")).toBeInTheDocument();
  });

  it("shows the server's verdict, so that the CLI says the same", () => {
    expect(healthVerdict({ answers: true, verdict: "Down" })).toStrictEqual({ state: "error", text: "Down" });
    expect(healthVerdict({ answers: true, verdict: "Degraded" })).toStrictEqual({ state: "warning", text: "Degraded" });
  });

  it("colours the verdict by its worst fault", () => {
    const nodes = [{ name: "mgmt-1", ready: false }];
    expect(healthVerdict({ answers: true, verdict: "Degraded", nodes })).toStrictEqual({
      state: "error",
      text: "Degraded",
    });
  });

  it("keeps the fleet's faults to one line with a link", async () => {
    fakeServer({
      "GET /api/setup/health": {
        status: 200,
        body: {
          answers: true,
          verdict: "Degraded",
          nodes: [{ name: "mgmt-1", ready: false }],
          etcd: { healthy: 2, members: 3 },
        },
      },
    });
    render(<FleetFaults />);
    await expect(screen.findByText(/ and 1 more$/u)).resolves.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Management cluster" })).toBeInTheDocument();
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
  });

  it.each([
    { applyOff: false, offered: true, parts: 2 },
    { applyOff: true, offered: false, parts: 1 },
  ])("leaves the server's grant to stand, offering to apply only when it can: $offered", async (tc) => {
    const grant = "role mgmt-provisioner-realm on /access/realm/pve to mgmt-provisioner@pve";
    fakeServer({
      "GET /api/setup/health": {
        status: 200,
        body: {
          answers: true,
          verdict: "Degraded",
          proxmox: {
            ok: true,
            tokens: [
              {
                name: "Controller",
                problem: "Privileges",
                message: `Controller token lacks a privilege. Grant ${grant} under Datacenter, Permissions. Or apply the management cluster again.`,
              },
            ],
          },
        },
      },
    });
    render(<ManagementHealthCard applyOff={tc.applyOff} />);
    await screen.findByText("Degraded");
    fix();
    const list = screen.getByRole("list", { name: "Problems" });
    expect(list).toHaveTextContent(grant);
    expect(list).not.toHaveTextContent("the token's user");
    expect(list.textContent.split("Or apply the management cluster again.")).toHaveLength(tc.parts);
  });

  it("adds no nameless grant to a message that names the token's user", async () => {
    const message = "Cluster token lacks a privilege. Grant it to web@pve under Datacenter, Permissions.";
    fakeServer({
      "GET /api/setup/health": {
        status: 200,
        body: {
          answers: true,
          verdict: "Degraded",
          proxmox: { ok: true, tokens: [{ name: "Cluster clusters/web", problem: "Privileges", message }] },
        },
      },
    });
    render(<ManagementHealthCard />);
    await screen.findByText("Degraded");
    fix();
    const list = screen.getByRole("list", { name: "Problems" });
    expect(list).toHaveTextContent("web@pve");
    expect(list).not.toHaveTextContent("the token's user");
  });
});
