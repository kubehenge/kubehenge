import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { fakeServer } from "./fake-server";
import type { ClusterClass } from "./types";

const object = { type: "object" };
const rke2: ClusterClass = {
  name: "kubehenge-rke2",
  distribution: "rke2",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+rke2r\d+$` },
  variables: ["controlPlaneEndpoint", "network", "storage", "controlPlaneMachine", "workerMachine"].map((name) => ({
    name,
    required: false,
    schema: object,
  })),
};

function serve(): void {
  window.history.replaceState(null, "", "/clusters/new");
  fakeServer({
    "GET /api/session": () => ({ body: { user: "dev@pve", csrf: "c1", canCreate: true, canTrust: false } }),
    "GET /api/classes": () => ({ body: [rke2] }),
    "GET /api/clusters": () => ({ body: [] }),
    "GET /api/proxmox/storages": () => ({ body: [] }),
    "GET /api/proxmox/nodes": () => ({ body: [] }),
  });
}

async function fillGeneral(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.type(await screen.findByLabelText("Name"), "lab");
  await waitFor(() => expect(screen.getByRole("option", { name: "RKE2" })).toBeInTheDocument());
  await user.selectOptions(screen.getByLabelText("Distribution"), "kubehenge-rke2");
  await user.type(screen.getByLabelText("Kubernetes version"), "v1.36.5+rke2r1");
}

describe("the create wizard's keyboard and history", () => {
  it("moves on with Enter once the step is complete, and Back returns a step", async () => {
    serve();
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await fillGeneral(user);
    await user.type(screen.getByLabelText("Name"), "{Enter}");
    await waitFor(() => expect(screen.getByLabelText("Bridge")).toBeInTheDocument());
    expect(window.location.search).toBe("?step=network");

    act(() => {
      window.history.back();
    });
    await waitFor(() => expect(screen.getByLabelText("Distribution")).toBeInTheDocument());
    expect(screen.getByLabelText("Name")).toHaveValue("lab");
    expect(window.location.pathname).toBe("/clusters/new");
  });

  it("says which step to fill in first while the later steps are off", async () => {
    serve();
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await expect(screen.findByText(/^Fill in \w+ first$/u)).resolves.toBeVisible();
    await fillGeneral(user);
    await waitFor(() => expect(screen.queryByText(/^Fill in General first$/u)).not.toBeInTheDocument());
  });

  it("stays on the step where Enter is pressed on an incomplete one", async () => {
    serve();
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.type(await screen.findByLabelText("Name"), "lab{Enter}");
    expect(screen.getByLabelText("Distribution")).toBeInTheDocument();
    expect(window.location.search).toBe("");
  });
});
