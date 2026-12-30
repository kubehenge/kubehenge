import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { fakeServer, type Call } from "./fake-server";
import type { ClusterClass } from "./types";

const missing = "No template of AlmaLinux 10 for v1.36 yet";

const kubeadm = (built: boolean): ClusterClass => ({
  name: "kubehenge-kubeadm",
  distribution: "kubeadm",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+$` },
  variables: ["nodeOS", "controlPlaneEndpoint", "network", "storage", "controlPlaneMachine", "workerMachine"].map(
    (name) => ({ name, required: false, schema: { type: "object" } }),
  ),
  ...(built ? {} : { noTemplate: missing }),
  nodeOSes: [
    {
      family: "almalinux",
      release: "10",
      title: "AlmaLinux 10",
      mac: "selinux",
      cpuType: "x86-64-v3",
      default: true,
      ...(built ? {} : { noTemplate: missing }),
    },
  ],
});

function serve(template: { built: boolean }): Call[] {
  window.history.replaceState(null, "", "/clusters/new");
  return fakeServer({
    "GET /api/session": () => ({ body: { user: "dev@pve", csrf: "c1", canCreate: true, canTrust: false } }),
    "GET /api/classes": () => ({ body: [kubeadm(template.built)] }),
    "GET /api/versions/kubeadm?nodeOS=almalinux-10": () => ({ body: { versions: template.built ? ["v1.36.5"] : [] } }),
    "GET /api/clusters": () => ({ body: [] }),
    "GET /api/proxmox/storages": () => ({ body: [] }),
    "GET /api/proxmox/nodes": () => ({ body: [] }),
  });
}

async function chooseKubeadm(): Promise<void> {
  const user = userEvent.setup({ delay: null, advanceTimers: async (ms) => pass(ms) });
  render(<App />);
  await user.type(await screen.findByLabelText("Name"), "shop");
  await waitFor(() => expect(screen.getByRole("option", { name: "kubeadm" })).toBeInTheDocument());
  await user.selectOptions(screen.getByLabelText("Distribution"), "kubehenge-kubeadm");
}

const pass = async (ms: number): Promise<void> =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });

const reads = (calls: Call[]): number => calls.filter((c) => c.key === "GET /api/classes").length;

describe("a create form waiting for a VM template", () => {
  it("offers the node OS once its template is built, keeping what was typed and the step", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const template = { built: false };
    serve(template);
    await chooseKubeadm();
    expect(screen.getByRole("option", { name: "AlmaLinux 10 (no template yet)" })).toBeInTheDocument();

    template.built = true;
    await pass(16_000);

    await waitFor(() => expect(screen.getByRole("option", { name: "AlmaLinux 10" })).toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("option", { name: /v1\.36\.5/u })).toBeInTheDocument());
    expect(screen.getByLabelText("Name")).toHaveValue("shop");
    expect(screen.getByLabelText("Distribution")).toHaveValue("kubehenge-kubeadm");
    expect(window.location.search).toBe("");
    vi.useRealTimers();
  });

  it("reads nothing again while no template is missing", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const calls = serve({ built: true });
    await chooseKubeadm();
    const before = reads(calls);

    await pass(60_000);

    expect(reads(calls)).toBe(before);
    vi.useRealTimers();
  });
});
