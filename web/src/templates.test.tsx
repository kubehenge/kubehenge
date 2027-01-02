import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { JSX } from "react";
import { describe, expect, it, vi } from "vitest";

import { fakeServer } from "./fake-server";
import { PlanScope } from "./ManagementPlan";
import { minimalSettings } from "./settings-fixture";
import { Templates, buildProblems, buildRequest } from "./Templates";
import { OtherChoice } from "./ui";

const releaseField = (options: string[]): JSX.Element => (
  <OtherChoice id="r" label="Release" value="" options={options} onChange={vi.fn<(v: string) => void>()} />
);

const form = {
  distribution: "kubeadm" as const,
  nodeOS: "",
  kubernetesVersion: "v1.37.1",
  talosVersion: "",
  node: "pve1",
  storage: "ceph",
  importStorage: "local",
  isoStorage: "",
  cpuType: "",
  ssd: "" as const,
  discard: "" as const,
  ioThread: "" as const,
  numa: "" as const,
};

describe("vM templates", () => {
  it("checks and builds the request", () => {
    expect(buildProblems(form)).toStrictEqual({});
    expect(buildProblems({ ...form, kubernetesVersion: "1.37" })).toStrictEqual({
      kubernetesVersion: "Enter a version such as v1.36.5",
    });
    expect(buildRequest(form)).not.toHaveProperty("cpuType");
    expect(buildRequest(form)).not.toHaveProperty("ssd");
    expect(
      buildRequest({ ...form, cpuType: " host ", ssd: "off", discard: "on", ioThread: "on", numa: "off" }),
    ).toMatchObject({ cpuType: "host", ssd: false, discard: true, ioThread: true, numa: false });
    expect(buildProblems({ ...form, cpuType: "x86 64" })).toStrictEqual({
      cpuType: "Enter a CPU type such as host or x86-64-v3",
    });
    expect(buildRequest({ ...form, distribution: "k3s", nodeOS: "rocky-10" })).toStrictEqual({
      distribution: "k3s",
      nodeOS: "rocky-10",
      node: "pve1",
      storage: "ceph",
      importStorage: "local",
    });
    expect(buildRequest(form)).toMatchObject({ kubernetesVersion: "v1.37.1" });
    const talos = { ...form, distribution: "talos" as const, nodeOS: "almalinux-10", talosVersion: "v1.14" };
    expect(buildProblems(talos)).toStrictEqual({ talosVersion: "Enter a release such as v1.14.4" });
    expect(buildProblems({ ...talos, talosVersion: "v1.14.4" })).toStrictEqual({});
    expect(buildRequest({ ...talos, talosVersion: "v1.14.4", isoStorage: "local" })).toStrictEqual({
      distribution: "talos",
      talosVersion: "v1.14.4",
      node: "pve1",
      storage: "ceph",
      importStorage: "local",
      isoStorage: "local",
    });
  });

  it("makes a Talos release's template, offering the releases Kubehenge pins", async () => {
    const calls = fakeServer({
      "GET /api/templates": {
        body: {
          templates: [
            {
              vmid: 9002,
              node: "pve1",
              name: "kubehenge-talos-v1.14.4",
              line: "kubehenge-talos-v1.14.4",
              tags: ["kubehenge", "talos-v1.14.4"],
            },
          ],
        },
      },
      "GET /api/talos/releases": {
        body: { templates: ["v1.14.4"], releases: ["v1.15.1", "v1.14.4"], default: "v1.14.4", kubernetes: {} },
      },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          { storage: "local", node: "pve1", shared: false, content: ["import"], avail: 0, total: 0, usable: false },
          { storage: "ceph", node: "pve1", shared: true, content: ["images"], avail: 0, total: 0, usable: true },
        ],
      },
      "POST /api/templates": { status: 202 },
    });
    const user = userEvent.setup({ delay: null });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    expect(within(await screen.findByRole("row", { name: /9002/u })).getByText("Made once")).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Build template" }));
    const dialog = within(screen.getByRole("dialog", { name: "Build template" }));
    await user.selectOptions(dialog.getByLabelText("Distribution"), "talos");
    await waitFor(() => expect(dialog.getByLabelText("Talos release")).toHaveValue("v1.15.1"));
    expect(
      within(dialog.getByLabelText("Talos release"))
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toStrictEqual(["v1.15.1", "v1.14.4 (default, has a template)"]);
    expect(dialog.getByLabelText("Cloud-init image")).toBeInTheDocument();
    expect(dialog.queryByLabelText("Bridge")).not.toBeInTheDocument();
    expect(dialog.queryByLabelText("VLAN tag")).not.toBeInTheDocument();
    expect(dialog.queryByText("Static address")).not.toBeInTheDocument();
    await user.click(dialog.getByRole("button", { name: "Build" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "POST /api/templates")?.body).toStrictEqual({
        distribution: "talos",
        talosVersion: "v1.15.1",
        node: "pve1",
        storage: "ceph",
        importStorage: "local",
      }),
    );
  });

  it("lists templates, keeps those in use and builds a new one", async () => {
    const calls = fakeServer({
      "GET /api/templates": {
        body: {
          templates: [
            {
              vmid: 9001,
              node: "pve1",
              name: "kubehenge-rke2-almalinux-10-build-202610110100",
              line: "kubehenge-rke2-almalinux-10",
              build: "build-202610110100",
              built: "2026-10-11T01:00:00Z",
              newest: true,
              tags: ["kubehenge", "rke2-almalinux-10", "build-202610110100"],
              inUse: "default/web",
              nodeOS: "AlmaLinux 10",
              hardware: { cpuType: "x86-64-v2-AES", ssd: true, discard: true, ioThread: false, numa: false },
            },
            {
              vmid: 9002,
              node: "pve1",
              name: "kubehenge-kubeadm-v1.36.5-rocky-10-build-202610040100",
              line: "kubehenge-kubeadm-v1.36.5-rocky-10",
              build: "build-202610040100",
              built: "2026-10-04T01:00:00Z",
              tags: ["kubehenge", "kubeadm-v1.36.5-rocky-10", "build-202610040100"],
              nodeOS: "Rocky Linux 10",
            },
            { vmid: 9003, node: "pve1", name: "kubehenge-talos-v1.12.0", line: "kubehenge-talos-v1.12.0", tags: [] },
            {
              vmid: 9005,
              node: "pve1",
              name: "kubehenge-rke2-almalinux-10",
              line: "kubehenge-rke2-almalinux-10",
              tags: ["kubehenge", "rke2", "os-almalinux-10"],
              unused: true,
            },
          ],
          nodeOSes: [
            {
              family: "almalinux",
              release: "10",
              title: "AlmaLinux 10",
              cpuType: "x86-64-v2-AES",
              mac: "selinux",
              default: true,
            },
            {
              family: "almalinux",
              release: "10",
              fips: true,
              title: "AlmaLinux 10 FIPS",
              cpuType: "x86-64-v2-AES",
              mac: "selinux",
            },
            { family: "rocky", release: "10", title: "Rocky Linux 10", cpuType: "x86-64-v3", mac: "selinux" },
            {
              family: "leap",
              release: "16.1",
              title: "openSUSE Leap 16.1",
              cpuType: "x86-64-v2-AES",
              mac: "selinux",
              unreleased: "not released yet",
            },
          ],
          job: {
            user: "root@pam",
            kind: "template",
            started: new Date().toISOString(),
            state: "failed",
            error: "no import storage",
            log: ["Building"],
          },
        },
      },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          {
            storage: "local",
            node: "pve1",
            shared: false,
            content: ["import", "iso"],
            avail: 0,
            total: 0,
            usable: false,
          },
          { storage: "local-lvm", node: "pve1", shared: false, content: ["images"], avail: 0, total: 0, usable: true },
          { storage: "ceph", node: "pve1", shared: true, content: ["images"], avail: 0, total: 0, usable: true },
        ],
      },
      "GET /api/versions/kubeadm?nodeOS=rocky-10": { body: { versions: ["v1.37.1", "v1.36.5"] } },
      "POST /api/templates": { status: 202 },
    });
    const sent = (): unknown => calls.find((c) => c.key === "POST /api/templates")?.body;
    const user = userEvent.setup({ delay: null });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);

    const inUse = within(await screen.findByRole("row", { name: /9001/u }));
    expect(inUse.getByText("In use")).toBeInTheDocument();
    expect(screen.getByText("RKE2, AlmaLinux 10")).toBeInTheDocument();
    expect(inUse.getByText("x86-64-v2-AES, SSD, discard")).toBeInTheDocument();
    expect(inUse.queryByRole("button", { name: /^Delete/u })).not.toBeInTheDocument();
    expect(inUse.getByRole("cell", { name: "default/web" })).toBeVisible();
    const kubeadm = within(screen.getByRole("row", { name: /9002/u }));
    expect(screen.getByText("kubeadm, v1.36.5, Rocky Linux 10")).toBeInTheDocument();
    expect(kubeadm.getByText("Not recorded")).toBeInTheDocument();
    const talos = within(screen.getByRole("row", { name: /9003/u }));
    expect(talos.getByText("Not rebuilt")).toBeInTheDocument();
    expect(screen.getByText("Talos Linux, v1.12.0")).toBeInTheDocument();
    const old = within(screen.getByRole("row", { name: /9005/u }));
    expect(old.getByText("Old build, not used")).toBeInTheDocument();
    expect(old.getByRole("button", { name: "Delete kubehenge-rke2-almalinux-10" })).not.toHaveAttribute(
      "aria-disabled",
    );
    expect(screen.getByText("Build by root@pam failed")).toBeInTheDocument();
    expect(screen.getByText("no import storage")).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Automatic builds" })).getByText("Off")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Build template" }));
    const dialog = screen.getByRole("dialog", { name: "Build template" });
    const distributions = within(within(dialog).getByLabelText("Distribution"))
      .getAllByRole("option")
      .map((o) => o.textContent);
    expect(distributions).toStrictEqual(["RKE2", "k3s", "kubeadm", "Talos"]);
    const nodeOS = within(dialog).getByLabelText("Node OS");
    expect(nodeOS).toHaveValue("almalinux-10");
    expect(within(nodeOS).getByRole("option", { name: "openSUSE Leap 16.1 (not released)" })).toBeDisabled();
    await user.selectOptions(nodeOS, "almalinux-10-fips");
    await user.selectOptions(within(dialog).getByLabelText("Distribution"), "k3s");
    expect(within(dialog).getByLabelText("Node OS")).toHaveValue("almalinux-10");
    expect(
      within(within(dialog).getByLabelText("Node OS")).queryByRole("option", { name: /FIPS/u }),
    ).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText("Distribution"), "rke2");
    await user.selectOptions(within(dialog).getByLabelText("Node OS"), "rocky-10");
    expect(nodeOS).toHaveAccessibleDescription("Needs Proxmox VE nodes with x86-64-v3 CPUs");
    await user.selectOptions(within(dialog).getByLabelText("Distribution"), "talos");
    expect(within(dialog).queryByLabelText("Node OS")).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText("Distribution"), "kubeadm");
    expect(within(dialog).getByLabelText("Node OS")).toHaveValue("rocky-10");
    const version = within(dialog).getByLabelText("Kubernetes version");
    await waitFor(() => expect(version).toHaveValue("v1.37.1"));
    await user.selectOptions(version, "v1.36.5");
    await user.selectOptions(version, "Other…");
    await user.type(within(dialog).getByLabelText("Kubernetes version, other"), "v1.37.1");
    await waitFor(() => expect(within(dialog).getByRole("option", { name: "ceph" })).toBeInTheDocument());
    const disks = within(within(dialog).getByLabelText("Template disk"))
      .getAllByRole("option")
      .map((o) => o.textContent);
    expect(disks).toStrictEqual(["Choose…", "ceph", "local-lvm"]);
    await user.selectOptions(within(dialog).getByLabelText("Template disk"), "ceph");
    await user.selectOptions(within(dialog).getByLabelText("Downloaded image"), "local");
    expect(within(dialog).queryByLabelText("Bridge")).not.toBeInTheDocument();
    expect(within(dialog).queryByLabelText("VLAN tag")).not.toBeInTheDocument();
    expect(within(dialog).queryByText("Static address")).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText("CPU type"), "host");
    await user.selectOptions(within(dialog).getByLabelText("NUMA"), "on");
    expect(within(dialog).getByLabelText("SSD")).toHaveValue("");
    await user.click(within(dialog).getByRole("button", { name: "Build" }));
    await waitFor(() =>
      expect(sent()).toStrictEqual({
        distribution: "kubeadm",
        kubernetesVersion: "v1.37.1",
        nodeOS: "rocky-10",
        node: "pve1",
        storage: "ceph",
        importStorage: "local",
        cpuType: "host",
        numa: true,
      }),
    );
  });

  it("rolls a build out to the clusters on its line, or says why it cannot", async () => {
    const template = {
      node: "pve1",
      line: "kubehenge-rke2-almalinux-10",
      built: "2026-10-11T01:00:00Z",
      newest: true,
      tags: ["kubehenge", "rke2-almalinux-10"],
    };
    const calls = fakeServer({
      "GET /api/release-pins": { body: { pins: [], checks: false } },
      "GET /api/templates": {
        body: {
          templates: [
            {
              ...template,
              vmid: 9001,
              name: "kubehenge-rke2-almalinux-10-build-202610110100",
              build: "build-202610110100",
              rollout: { clusters: ["default/web", "dev/api"] },
            },
            {
              ...template,
              vmid: 9002,
              name: "kubehenge-rke2-almalinux-10-build-202610100100",
              build: "build-202610100100",
              rollout: { clusters: ["default/web"], why: "Busy: default/web" },
            },
            { ...template, vmid: 9003, name: "kubehenge-talos-v1.14.4", line: "kubehenge-talos-v1.14.4" },
          ],
        },
      },
      "POST /api/templates/9001/rollout": { status: 202, body: { clusters: ["default/web", "dev/api"] } },
    });
    const user = userEvent.setup({ delay: null });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    const blocked = await screen.findByRole("button", {
      name: "Roll out kubehenge-rke2-almalinux-10-build-202610100100",
    });
    expect(blocked).toHaveAttribute("aria-disabled", "true");
    expect(blocked).toHaveAccessibleDescription("Busy: default/web");
    expect(screen.queryByRole("button", { name: /Roll out kubehenge-talos/u })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Roll out kubehenge-rke2-almalinux-10-build-202610110100" }));
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByText("default/web")).toBeInTheDocument();
    expect(dialog.getByText("dev/api")).toBeInTheDocument();
    await user.click(dialog.getByRole("button", { name: "Roll out" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("POST /api/templates/9001/rollout"));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("says which templates are on a node that is down and lists the others", async () => {
    fakeServer({
      "GET /api/release-pins": { body: { pins: [], checks: false } },
      "GET /api/templates": {
        body: {
          templates: [
            {
              vmid: 9002,
              node: "pve1",
              name: "kubehenge-talos-v1.14.4",
              line: "kubehenge-talos-v1.14.4",
              tags: ["kubehenge", "talos-v1.14.4"],
            },
          ],
          down: [
            { vmid: 9005, node: "pve2", name: "kubehenge-rke2-almalinux-10-build-202610150000" },
            { vmid: 9006, node: "pve3" },
          ],
          unread: [{ vmid: 9007, node: "pve1" }],
        },
      },
    });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    const first = "Template kubehenge-rke2-almalinux-10-build-202610150000 is on node pve2, which is down.";
    await waitFor(() => expect(screen.getByText(first)).toBeInTheDocument());
    expect(screen.getByText("Template VM 9006 is on node pve3, which is down.")).toBeInTheDocument();
    expect(screen.getByText("Template VM 9007 on node pve1 is unread.")).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /9002/u })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("table").closest(".scroll")).not.toBeNull();
  });

  it("marks the build as off, with why, before the form opens, and brings it back", async () => {
    let blocked: Record<string, { why: string; link: string }> | undefined = {
      template: { why: "Upgrading management cluster", link: "/runs/management-cluster" },
    };
    fakeServer({ "GET /api/templates": () => ({ body: { templates: [], blocked } }) });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    const button = await screen.findByRole("button", { name: "Build template" });
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toHaveAccessibleDescription("Upgrading management cluster");
    expect(screen.getByRole("link", { name: "Upgrading management cluster" })).toHaveAttribute(
      "href",
      "/runs/management-cluster",
    );
    blocked = undefined;
    await waitFor(
      () => expect(screen.getByRole("button", { name: "Build template" })).not.toHaveAttribute("aria-disabled"),
      {
        timeout: 8000,
      },
    );
  }, 10_000);

  it("shows the weekly build and runs it now", async () => {
    const refresh = {
      weekday: "Sun",
      time: "01:00",
      timeZone: "Europe/Zurich",
      soakHours: 24,
      creatorBuilds: false,
      next: "2026-10-25T00:00:00Z",
      requested: [] as string[],
      last: {
        state: "failed",
        trigger: "schedule",
        finished: "2026-10-18T00:20:00Z",
        lines: ["kubehenge-rke2-almalinux-10"],
        error: "the mirror is down",
        log: ["building", "failed"],
      },
    };
    const calls = fakeServer({
      "GET /api/templates": () => ({ body: { templates: [], refresh } }),
      "POST /api/templates/refresh": () => {
        refresh.requested = ["refresh"];
        return { status: 202, body: refresh };
      },
    });
    const user = userEvent.setup({ delay: null });
    const status = { appliance: true, ready: true, allowed: true, settings: minimalSettings };
    render(
      <PlanScope status={status} reload={() => Promise.resolve()}>
        <Templates status={status} />
      </PlanScope>,
    );
    const builds = within(await screen.findByRole("region", { name: "Automatic builds" }));
    expect(builds.getByText("Every Sunday, 01:00 Europe/Zurich")).toBeInTheDocument();
    expect(builds.getByText(/^After 24 h, in each cluster's upgrade window/u)).toBeInTheDocument();
    await user.click(builds.getByRole("button", { name: "Edit" }));
    expect(builds.getByLabelText("Day")).toHaveValue("Sun");
    expect(builds.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    await user.selectOptions(builds.getByLabelText("Day"), "Mon");
    expect(builds.getByLabelText("Day")).toHaveValue("Mon");
    await user.clear(builds.getByLabelText("Time"));
    expect(builds.getByLabelText("Time")).toHaveValue("");
    await user.type(builds.getByLabelText("Time"), "03:30");
    expect(builds.getByLabelText("Time")).toHaveValue("03:30");
    await user.click(builds.getByRole("button", { name: "Cancel" }));
    expect(builds.queryByLabelText("Day")).not.toBeInTheDocument();
    expect(builds.getByText(/^failed, /u)).toBeInTheDocument();
    expect(builds.getByText("the mirror is down")).toBeInTheDocument();
    expect(builds.queryByRole("button", { name: /build now/iu })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Build template" }));
    expect(calls.filter((c) => c.key === "POST /api/templates/refresh")).toHaveLength(0);
    await user.click(screen.getByRole("button", { name: "Rebuild all" }));
    await expect(builds.findByText("Starting within a minute")).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Build template" }));
    expect(screen.getByRole("button", { name: "Rebuild all" })).toHaveAttribute("aria-disabled", "true");
    expect(calls.filter((c) => c.key === "POST /api/templates/refresh")).toHaveLength(1);
  });

  it("says when the template disk is on storage that is not shared", async () => {
    fakeServer({
      "GET /api/templates": { body: { templates: [] } },
      "GET /api/release-pins": { body: { pins: [], checks: false } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          { storage: "local-lvm", node: "pve1", shared: false, content: ["images"], avail: 0, total: 0, usable: true },
        ],
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    await user.click(await screen.findByRole("button", { name: "Build template" }));
    const dialog = within(screen.getByRole("dialog", { name: "Build template" }));
    await waitFor(() => expect(dialog.getByText("Not shared, so clones start only on pve1")).toBeInTheDocument());
  });

  it("marks a build whose kernel is older than the previous build's", async () => {
    fakeServer({
      "GET /api/templates": {
        body: {
          templates: [
            {
              vmid: 9004,
              node: "pve1",
              name: "kubehenge-rke2-almalinux-10-build-202610150000",
              line: "kubehenge-rke2-almalinux-10",
              tags: ["kubehenge", "rke2"],
              built: "2026-10-15T00:00:00Z",
              newest: true,
              older: true,
            },
            {
              vmid: 9001,
              node: "pve1",
              name: "kubehenge-rke2-almalinux-10-build-202610010000",
              line: "kubehenge-rke2-almalinux-10",
              tags: ["kubehenge", "rke2"],
              built: "2026-10-01T00:00:00Z",
            },
            {
              vmid: 9005,
              node: "pve1",
              name: "kubehenge-k3s-almalinux-10-build-202610150000",
              line: "kubehenge-k3s-almalinux-10",
              tags: ["kubehenge", "k3s"],
              built: "2026-10-15T00:00:00Z",
              newest: true,
              rollout: { clusters: ["default/one"] },
            },
            {
              vmid: 9006,
              node: "pve1",
              name: "kubehenge-talos-build-202610150000",
              line: "kubehenge-talos",
              tags: ["kubehenge", "talos"],
              built: "2026-10-15T00:00:00Z",
              newest: true,
            },
          ],
        },
      },
      "GET /api/release-pins": { body: { pins: [], checks: false } },
    });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    await expect(screen.findByText("Next to roll out")).resolves.toBeInTheDocument();
    await expect(screen.findByText("Skipped, older kernel")).resolves.toBeInTheDocument();
    expect(screen.getAllByText("Skipped, older kernel")).toHaveLength(1);
    expect(screen.getAllByText("Next to roll out")).toHaveLength(1);
    const only = screen.getByRole("row", { name: /9006/u });
    expect(within(only).getByText("Not used")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "About older kernel" })).toBeInTheDocument();
  });

  it("checks a release's digests, pins it and shows them, and unpins one no cluster runs", async () => {
    const digests = { version: "v1.36.6+k3s1", file: "a".repeat(64), script: "b".repeat(64) };
    const calls = fakeServer({
      "GET /api/templates": { body: { templates: [] } },
      "GET /api/release-pins": {
        body: {
          pins: [
            {
              version: "v1.36.5+rke2r1",
              file: "c".repeat(64),
              script: "d".repeat(64),
              by: "admin@pve",
              inUse: "clusters/web",
              differs: true,
            },
            { version: "v1.36.4+rke2r1", file: "e".repeat(64), script: "f".repeat(64), by: "admin@pve" },
          ],
          checks: true,
        },
      },
      "POST /api/release-pins/check": { body: digests },
      "POST /api/release-pins": { status: 201, body: digests },
      "DELETE /api/release-pins/v1.36.4%2Brke2r1": { status: 204 },
    });
    const user = userEvent.setup({ delay: null });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    await expect(screen.findByRole("button", { name: "Unpin v1.36.5+rke2r1" })).resolves.toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(screen.getAllByText("Differs from the built-in pin")).toHaveLength(1);
    await user.type(screen.getByLabelText("Pin release"), "v1.36.6+k3s1");
    await user.click(screen.getByRole("button", { name: "Pin" }));
    await expect(screen.findByText("a".repeat(64))).resolves.toBeInTheDocument();
    expect(screen.getByText("b".repeat(64))).toBeInTheDocument();
    await waitFor(() =>
      expect(calls.find((c) => c.key === "POST /api/release-pins")?.body).toStrictEqual({
        version: "v1.36.6+k3s1",
        file: "a".repeat(64),
        script: "b".repeat(64),
      }),
    );
    await user.click(screen.getByRole("button", { name: "Unpin v1.36.4+rke2r1" }));
    expect(calls.map((c) => c.key)).not.toContain("DELETE /api/release-pins/v1.36.4%2Brke2r1");
    await user.click(
      within(await screen.findByRole("dialog", { name: "Unpin v1.36.4+rke2r1" })).getByRole("button", {
        name: "Unpin",
      }),
    );
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("DELETE /api/release-pins/v1.36.4%2Brke2r1"));
  });

  it("offers releases to pin in a list, and still takes one that is not on it", async () => {
    fakeServer({
      "GET /api/templates": { body: { templates: [] } },
      "GET /api/release-pins": {
        body: { pins: [{ version: "v1.36.5+rke2r1", file: "c", script: "d" }], checks: true },
      },
      "GET /api/versions/rke2": { body: { versions: ["v1.36.5+rke2r1", "v1.37.1+rke2r1"] } },
      "GET /api/versions/k3s": { body: { versions: ["v1.37.1+k3s1"] } },
    });
    const user = userEvent.setup({ delay: null });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    await screen.findByRole("option", { name: "v1.37.1+k3s1" });
    const list = screen.getByLabelText("Pin release");
    expect(within(list).queryByRole("option", { name: "v1.36.5+rke2r1" })).not.toBeInTheDocument();
    await user.selectOptions(list, "v1.37.1+rke2r1");
    expect(screen.getByRole("button", { name: "Pin" })).not.toHaveAttribute("aria-disabled");
    await user.selectOptions(list, "Other…");
    await user.type(screen.getByLabelText("Pin release, other"), "v1.36.6+k3s1");
    expect(screen.getByLabelText("Pin release, other")).toHaveValue("v1.36.6+k3s1");
  });

  it("keeps the field somebody types in when the releases arrive", async () => {
    const user = userEvent.setup({ delay: null });
    const view = render(releaseField([]));
    const input = screen.getByRole("textbox");
    await user.click(input);
    view.rerender(releaseField(["v1.37.1+k3s1"]));
    expect(input).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("combobox")).toBeInTheDocument();
  });

  it.each(["down", "unread"])("does not call a template gone while one is %s", async (left) => {
    fakeServer({
      "GET /api/templates": {
        body: {
          templates: [],
          [left]: [{ vmid: 900, node: "pve2", name: "talos" }],
          job: { user: "admin@pve", kind: "template", state: "succeeded", started: "2026-10-18T00:00:00Z" },
        },
      },
    });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    await expect(screen.findByText("Built by admin@pve")).resolves.toBeInTheDocument();
  });

  it("says a past build's template is gone when none is left", async () => {
    fakeServer({
      "GET /api/templates": {
        body: {
          templates: [],
          job: { user: "admin@pve", kind: "template", state: "succeeded", started: "2026-10-18T00:00:00Z" },
        },
      },
    });
    render(<Templates status={{ appliance: true, ready: true, allowed: true }} />);
    await expect(screen.findByText("Built by admin@pve. That template is gone")).resolves.toBeInTheDocument();
    expect(screen.queryByText(/can use it/u)).not.toBeInTheDocument();
  });
});
