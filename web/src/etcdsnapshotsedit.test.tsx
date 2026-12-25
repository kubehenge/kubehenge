import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { applyStaged, fakeServer } from "./fake-server";
import type { ClusterClass } from "./types";

const targets = JSON.stringify([
  { name: "store", endpoint: "https://s3.example.org:8333", bucket: "backups", checksums: true },
]);

const k3s: ClusterClass = {
  name: "kubehenge-k3s",
  distribution: "k3s",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+k3s\d+$` },
  annotations: { "kubehenge.dev/backup-targets": targets },
  variables: [{ name: "etcdSnapshots", required: false, schema: { type: "object" } }],
};

const cluster = {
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
  variables: { etcdSnapshots: { enabled: true, keep: 5 } },
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
};

describe("a cluster's etcd snapshots in its options", () => {
  it("are changed through a dialog and no longer fixed at creation", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": { body: cluster },
      "GET /api/classes": { body: [k3s] },
      "PATCH /api/clusters/clusters/web": { body: cluster },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const row = await screen.findByRole("rowheader", { name: /^etcd snapshots/u });
    expect(row.closest("tr")).not.toHaveTextContent("Fixed at creation");
    await user.click(screen.getByRole("button", { name: "Edit etcd snapshots" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit etcd snapshots" });
    const keep = within(dialog).getByLabelText("Snapshots to keep");
    await user.clear(keep);
    await user.type(keep, "9");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await applyStaged(user);
    await waitFor(() => {
      const call = calls.find((c) => c.key === "PATCH /api/clusters/clusters/web");
      expect(call?.body).toMatchObject({ variables: { etcdSnapshots: { enabled: true, keep: 9 } } });
    });
  });
});
