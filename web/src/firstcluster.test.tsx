import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { ClusterList } from "./ClusterList";
import { fakeServer } from "./fake-server";
import { withTemplate } from "./FirstCluster";
import type { ClusterClass, NodeOSChoice } from "./types";

const version = { pattern: "^v1" };
const alma: NodeOSChoice = {
  family: "almalinux",
  release: "10",
  title: "AlmaLinux 10",
  cpuType: "x86-64-v2-AES",
  mac: "selinux",
};
const rke2: ClusterClass = {
  name: "kubehenge-rke2",
  distribution: "rke2",
  versionFormat: version,
  variables: [],
  nodeOSes: [
    { ...alma, noTemplate: "No template" },
    { ...alma, family: "rocky", title: "Rocky Linux 10" },
  ],
};
const k3s: ClusterClass = {
  name: "kubehenge-k3s",
  distribution: "k3s",
  versionFormat: version,
  variables: [],
  nodeOSes: [{ ...alma, noTemplate: "No template" }],
};
const talos: ClusterClass = { name: "kubehenge-talos", distribution: "talos", versionFormat: version, variables: [] };

function list(classes: ClusterClass[], may: { canCreate?: boolean; canManage?: boolean }): void {
  fakeServer({
    "GET /api/clusters": () => ({ body: [] }),
    "GET /api/fleet/health": () => ({ body: [] }),
    "GET /api/classes": () => ({ body: classes }),
  });
  render(<ClusterList canCreate={may.canCreate} canManage={may.canManage ?? false} />);
}

describe("the fleet list before the first cluster", () => {
  it("names the distributions with a VM template on some node OS", () => {
    expect(withTemplate([rke2, k3s, talos])).toStrictEqual(["RKE2", "Talos"]);
    expect(withTemplate([k3s, { ...talos, noTemplate: "No template" }])).toStrictEqual([]);
  });

  it("says there is no cluster, beside the button that creates one", async () => {
    list([rke2, k3s], {});
    await expect(screen.findByText("No clusters in your pools.")).resolves.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create cluster" })).toBeEnabled();
  });

  it("sends administrators to build a template, and others nowhere", async () => {
    list([k3s], { canManage: true });
    await expect(screen.findByRole("link", { name: "Build one" })).resolves.toHaveAttribute(
      "href",
      "/administration/templates",
    );
  });

  it("sends administrators to the management cluster while the clusters cannot be read", async () => {
    fakeServer({
      "GET /api/clusters": () => ({ status: 502, body: { error: "the management cluster did not answer" } }),
      "GET /api/fleet/health": () => ({ body: [] }),
    });
    render(<ClusterList canManage />);
    await expect(screen.findByRole("link", { name: "Management cluster" })).resolves.toHaveAttribute(
      "href",
      "/administration/management",
    );
    expect(screen.getByRole("button", { name: "Try now" })).toBeInTheDocument();
  });

  it("names the privilege a creator lacks", async () => {
    list([k3s], { canCreate: false });
    await expect(
      screen.findByText("Creating clusters needs VM.Allocate on the workload pool.", { selector: ".first-cluster p" }),
    ).resolves.toBeVisible();
    expect(screen.queryByRole("link", { name: "Build one" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create cluster" })).toBeDisabled();
  });
});
