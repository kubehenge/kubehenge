import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { applyStaged, fakeServer } from "./fake-server";
import { silentNodes } from "./offline-nodes";
import type { HARules } from "./types";

const cluster = {
  namespace: "clusters",
  name: "web",
  class: "kubehenge-rke2",
  distribution: "rke2",
  version: "v1.36.5+rke2r1",
  generation: 1,
  created: new Date().toISOString(),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [],
  controlPlane: { desired: 3, ready: 3, available: 3, upToDate: 3 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 1 }],
  variables: { allowedNodes: ["pve9"] },
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: false },
  machines: [],
};

const readRules: HARules = { readable: true, rules: [{ rule: "fast", nodes: ["pve2"], allowed: ["pve2"] }] };

async function openPlacement(haRules: HARules = readRules): Promise<{
  dialog: HTMLElement;
  sent: () => unknown;
  user: ReturnType<typeof userEvent.setup>;
}> {
  window.history.replaceState(null, "", "/clusters/clusters/web/options");
  const calls = fakeServer({
    "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
    "GET /api/clusters/clusters/web": { body: cluster },
    "GET /api/proxmox/nodes": {
      body: [
        { node: "pve1", online: true },
        { node: "pve2", online: false },
        { node: "pve3", online: false, fault: "HTTP 596: certificate verify failed" },
      ],
    },
    "GET /api/proxmox/ha-rules": { body: haRules },
    "PATCH /api/clusters/clusters/web": { body: cluster },
  });
  const user = userEvent.setup({ delay: null });
  render(<App />);
  const heading = await screen.findByRole("rowheader", { name: /^Placement/u });
  expect(heading.closest("tr")).toHaveTextContent("pve9");
  await user.click(screen.getByRole("button", { name: "Edit placement" }));
  const dialog = screen.getByRole("dialog", { name: "Edit placement" });
  await expect(within(dialog).findByLabelText(/^pve1/u)).resolves.toBeInTheDocument();
  return { dialog, sent: () => calls.find((c) => c.key === "PATCH /api/clusters/clusters/web")?.body, user };
}

describe("the nodes named as out of reach", () => {
  it("say which certificate is not trusted apart from which node is silent", () => {
    const nodes = [
      { node: "pve2", fault: "dial tcp: i/o timeout" },
      { node: "pve3", fault: "HTTP 596: certificate verify failed" },
      { node: "pve4", fault: "HTTP 595: No route to host" },
    ];
    expect(silentNodes(nodes)).toBe("pve2, pve4 not answering, pve3 certificate not trusted");
  });
});

describe("a cluster's placement", () => {
  it("keeps the nodes it has, those the user cannot see too, and saves only a change", async () => {
    const { dialog, sent, user } = await openPlacement();
    const save = within(dialog).getByRole("button", { name: "Add to plan" });
    expect(within(dialog).getByLabelText("Chosen nodes")).toBeChecked();
    expect(within(dialog).getByLabelText("Chosen nodes")).toHaveFocus();
    expect(within(dialog).getByRole("group", { name: "Placement" })).toBeInTheDocument();
    expect(within(dialog).queryByText("Placement")).toBeNull();
    expect(within(dialog).getByLabelText(/^pve9 \(not shown to you\)$/u)).toBeChecked();
    expect(within(dialog).getByLabelText(/^pve2 \(offline\)$/u)).not.toBeChecked();
    expect(within(dialog).getByLabelText(/^pve3 \(certificate not trusted\)$/u)).not.toBeChecked();
    // A node that is down cannot be newly chosen.
    expect(within(dialog).getByLabelText(/^pve2 \(offline\)$/u)).toBeDisabled();
    expect(within(dialog).getByLabelText(/^pve3 \(certificate not trusted\)$/u)).toBeDisabled();
    expect(
      within(dialog).getByTitle(
        "HTTP 596: certificate verify failed. Run pvecm updatecerts --force && systemctl restart pveproxy on pve3.",
      ),
    ).toBeInTheDocument();
    expect(save).toHaveAttribute("aria-disabled", "true");
    await user.click(within(dialog).getByLabelText(/^pve9/u));
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Choose at least one node");
    expect(within(dialog).getAllByText("Choose at least one node")).toHaveLength(1);
    expect(save).toHaveAttribute("data-reason", "Choose at least one node");
    await user.click(within(dialog).getByLabelText(/^pve1/u));
    await user.click(within(dialog).getByLabelText(/^pve9/u));
    await user.click(save);
    await applyStaged(user);
    await waitFor(() => expect(sent()).toStrictEqual({ variables: { allowedNodes: ["pve1", "pve9"] } }));
  });

  it("moves new VMs to the nodes of an HA rule, chosen again after another choice", async () => {
    const { dialog, sent, user } = await openPlacement();
    await user.click(within(dialog).getByLabelText("HA rule nodes"));
    await user.selectOptions(within(dialog).getByLabelText("HA rule"), "fast");
    await user.click(within(dialog).getByLabelText("Any node"));
    await user.click(within(dialog).getByLabelText("HA rule nodes"));
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() => expect(sent()).toStrictEqual({ variables: { allowedNodes: ["pve2"] } }));
  });

  it("takes the nodes of an HA rule offered to those who may not read the rules", async () => {
    const { dialog, sent, user } = await openPlacement({
      readable: true,
      offered: true,
      rules: [{ rule: "racks-a", nodes: ["pve1", "pve2"], allowed: ["pve1", "pve2"] }],
    });
    await user.click(within(dialog).getByLabelText("HA rule nodes"));
    const picker = within(dialog).getByLabelText("HA rule");
    expect(within(picker).getByRole("option", { name: "racks-a: pve1, pve2" })).toBeInTheDocument();
    await user.selectOptions(picker, "racks-a");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() => expect(sent()).toStrictEqual({ variables: { allowedNodes: ["pve1", "pve2"] } }));
  });

  it("says how the HA rules are read where the user may not", async () => {
    const { dialog } = await openPlacement({ readable: false, rules: [] });
    expect(within(dialog).getByLabelText("HA rule nodes")).toBeDisabled();
    expect(dialog).toHaveTextContent("Reading HA rules needs Sys.Audit on /");
  });

  it("lets new VMs go to any node", async () => {
    const { dialog, sent, user } = await openPlacement();
    await user.click(within(dialog).getByLabelText("Any node"));
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() => expect(sent()).toStrictEqual({ variables: { allowedNodes: null } }));
  });
});
