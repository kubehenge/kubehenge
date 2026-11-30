import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { fakeServer, type Route } from "./fake-server";
import type { Cluster } from "./types";

const web: Cluster = {
  namespace: "clusters",
  name: "web",
  class: "kubehenge-rke2",
  distribution: "rke2",
  version: "v1.36.5+rke2r1",
  generation: 1,
  created: new Date(Date.now() - 3_600_000).toISOString(),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [{ type: "Available", status: "True", since: new Date(Date.now() - 3_000_000).toISOString() }],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [],
  variables: {},
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
};

const routes = (extra: Record<string, Route> = {}): Record<string, Route> => ({
  "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
  "GET /api/setup": { body: { appliance: true, ready: true, allowed: true } },
  "GET /api/clusters": { body: [web] },
  "GET /api/clusters/clusters/web": { body: web },
  "GET /api/fleet/health": { body: [] },
  "GET /api/runs": {
    body: [{ id: "r1", kind: "upgrade", namespace: "clusters", cluster: "web", what: "Upgrade web", state: "running" }],
  },
  "GET /api/proxmox/nodes": { body: [] },
  ...extra,
});

const degraded = {
  answers: false,
  nodes: [],
  controllers: [],
  etcd: { healthy: 0, members: 0 },
};

describe("the shell", () => {
  it("folds the runs away at first and keeps the choice across a reload", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    const first = render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    expect(screen.queryByRole("complementary", { name: "Runs" })).not.toBeInTheDocument();
    await user.click(toggle);
    expect(screen.getByRole("complementary", { name: "Runs" })).toBeInTheDocument();
    first.unmount();

    render(<App />);
    await expect(screen.findByRole("complementary", { name: "Runs" })).resolves.toBeInTheDocument();
    await user.click(
      within(screen.getByRole("complementary", { name: "Runs" })).getByRole("button", { name: "Hide runs" }),
    );
    expect(localStorage.getItem("kubehenge-runs")).toBe("folded");
  });

  it("folds the runs on Escape and gives the focus back to the Running button", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    await user.click(toggle);
    expect(screen.getByRole("complementary", { name: "Runs" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("complementary", { name: "Runs" })).not.toBeInTheDocument();
    expect(toggle).toHaveFocus();
  });

  it("shows the management cluster's state and its fault above the fleet", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes({ "GET /api/setup/health": { body: degraded } }));
    render(<App />);
    const mark = await screen.findByRole("link", { name: "Management Not answering" });
    expect(mark).toHaveAttribute("href", expect.stringContaining("management"));
    await expect(screen.findByText("Management cluster not answering")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /^Management cluster/u })).not.toBeInTheDocument();
  });

  it("shows each fault on one line, three at most, with its steps behind Fix", async () => {
    window.history.replaceState(null, "", "/");
    const tokens = ["a", "b", "c", "d", "e"].map((n) => ({ name: n, problem: "Refused", message: "No access." }));
    fakeServer(
      routes({
        "GET /api/setup/health": {
          body: { answers: true, nodes: [], controllers: [], proxmox: { ok: true, tokens } },
        },
      }),
    );
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const list = await screen.findByRole("list", { name: "Problems" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(4);
    expect(
      within(list).queryByText("Create the token again in Proxmox VE, then give it to Kubehenge."),
    ).not.toBeInTheDocument();
    for (const b of within(list).getAllByRole("button", { name: "Fix" }).slice(0, 1)) {
      fireEvent.click(b);
    }
    expect(
      within(list).getByText("Create the token again in Proxmox VE, then give it to Kubehenge."),
    ).toBeInTheDocument();
    await user.click(within(list).getByRole("button", { name: "2 more" }));
    expect(within(list).getAllByRole("button", { name: "Fix" })).toHaveLength(5);
  });
});

describe("the runs where the user is", () => {
  const apply = {
    id: "management-cluster",
    kind: "management-cluster",
    what: "Apply management cluster",
    state: "running",
    phase: "Apply, 2 of 5",
    started: new Date(Date.now() - 90_000).toISOString(),
    steps: [
      { name: "Prepare", state: "done" },
      { name: "Plan", state: "done" },
      { name: "Apply", state: "running", detail: "2 of 5" },
      { name: "Finish", state: "waiting" },
    ],
  };

  it("names the run, its phase and its clock in the top bar", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes({ "GET /api/runs": { body: [apply] } }));
    render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    await waitFor(() => expect(toggle).toHaveTextContent("Apply management cluster, Apply, 2 of 5, 1 min 3"));
  });

  it("shows the steps and the first error on the page the run belongs to", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const failed = {
      id: "r9",
      kind: "restore",
      namespace: "clusters",
      cluster: "web",
      what: "Restore web",
      state: "failed",
      error: "No backup found",
      steps: [
        { name: "Fetch", state: "done" },
        { name: "Restore", state: "failed" },
      ],
    };
    fakeServer(routes({ "GET /api/runs": { body: [failed] } }));
    render(<App />);
    const block = await screen.findByRole("region", { name: "Restore web progress" });
    expect(within(block).getByText("No backup found")).toBeInTheDocument();
    expect(within(block).getByRole("list", { name: "Steps" })).toBeInTheDocument();
    expect(within(block).getByRole("link", { name: "Open log" })).toHaveAttribute("href", "/runs/r9");
  });
});

describe("the fleet list", () => {
  it("filters by the words its rows show", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const filter = await screen.findByLabelText("Name, state, host");
    await within(await screen.findByRole("main")).findByText("web");
    await user.type(filter, "unknown");
    expect(within(screen.getByRole("main")).getByText("web")).toBeInTheDocument();
    await user.clear(filter);
    await user.type(filter, "degraded");
    await waitFor(() => expect(within(screen.getByRole("main")).queryByText("web")).not.toBeInTheDocument());
  });

  it("shows Paused as a badge, so a match on it can be seen", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes({ "GET /api/clusters": { body: [{ ...web, paused: true }] } }));
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.type(await screen.findByLabelText("Name, state, host"), "paused");
    expect(within(await screen.findByRole("table")).getByText("Paused")).toBeInTheDocument();
  });
});

const on = (n: string, hosts: string[]): Cluster => ({ ...web, name: n, hosts });

describe("the fleet hosts", () => {
  it("shows each cluster's hosts and filters by them", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(
      routes({
        "GET /api/clusters": { body: [on("web", ["pve1", "pve2", "pve3"]), on("db", ["pve1", "pve2"])] },
      }),
    );
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const table = await screen.findByRole("table");
    expect(within(table).getAllByText("pve1, pve2")).toHaveLength(2);
    expect(within(table).getByText("+1")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Name, state, host"), "pve3");
    await waitFor(() => expect(within(table).queryByText("db")).not.toBeInTheDocument());
    expect(within(table).getByText("pve3, pve1")).toBeInTheDocument();
  });
});

describe("the cluster header", () => {
  it("keeps one primary action and puts the rest in a menu with the downloads grouped", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("button", { name: "Upgrade" });
    expect(screen.getByRole("button", { name: "Scale" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Delete" }).closest("[popover]")).not.toBeNull();
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const download = screen.getByRole("group", { name: "Download" });
    expect(within(download).getByRole("button", { name: "Support bundle" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Delete" })).toBeInTheDocument();
  });
});

describe("the keyboard and the addresses", () => {
  it("offers a skip link, and leads a guessed address to its page", async () => {
    window.history.replaceState(null, "", "/login");
    fakeServer(routes());
    render(<App />);
    await expect(screen.findByRole("link", { name: "Skip to content" })).resolves.toHaveAttribute("href", "#content");
    await within(await screen.findByRole("main")).findByText("web");
    expect(screen.queryByText("No such page")).not.toBeInTheDocument();
  });

  it("finds an action by its everyday word and walks a menu with the arrow keys", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("button", { name: "Upgrade" });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const first = screen.getByRole("button", { name: "Support bundle" });
    act(() => first.focus());
    await user.keyboard("{ArrowDown}");
    expect(first).not.toHaveFocus();
    await user.keyboard("{Escape}");
    await user.keyboard("{Control>}k{/Control}");
    await user.type(await screen.findByRole("combobox", { name: "Go to or run" }), "new");
    expect(within(screen.getByRole("listbox", { name: "Matches" })).getByText("Create cluster")).toBeInTheDocument();
  });
});
