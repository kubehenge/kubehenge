import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { fakeServer, held, type Route } from "./fake-server";
import type { Cluster, ClusterClass } from "./types";

const rke2: ClusterClass = {
  name: "kubehenge-rke2",
  distribution: "rke2",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+rke2r\d+$` },
  variables: [
    { name: "controlPlaneEndpoint", required: true, schema: { type: "string" } },
    { name: "network", required: true, schema: { type: "object" } },
    { name: "storage", required: true, schema: { type: "string" } },
  ],
};

const lab: Cluster = {
  namespace: "team-c",
  name: "web",
  class: "kubehenge-rke2",
  distribution: "rke2",
  version: "v1.36.5+rke2r1",
  generation: 1,
  created: "2026-10-01T00:00:00Z",
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 1 }],
  variables: { storage: "local-lvm" },
  pool: "/pool/kubehenge/team-c.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
};

const refused = (message: string): Route => ({ status: 422, body: { error: message } });
const taken = "namespace: prod is taken. Enter another name.";

function wizard(routes: Record<string, Route> = {}, clusters: Cluster[] = []): ReturnType<typeof fakeServer> {
  window.history.replaceState(null, "", "/clusters/new");
  return fakeServer({
    "GET /api/session": () => ({
      body: {
        user: "alice@pve",
        csrf: "c1",
        canCreate: true,
        namespace: "clusters",
        namespaces: ["clusters", "team-a"],
      },
    }),
    "GET /api/classes": () => ({ body: [rke2] }),
    "GET /api/clusters": () => ({ body: clusters }),
    "GET /api/proxmox/storages": () => ({
      body: [
        {
          storage: "local-lvm",
          node: "pve1",
          shared: false,
          content: ["images"],
          avail: 2 ** 40,
          total: 2 ** 41,
          usable: true,
        },
      ],
    }),
    "GET /api/proxmox/nodes": () => ({ body: [{ node: "pve1", online: true }] }),
    "GET /api/proxmox/nodes/pve1/bridges": () => ({
      body: [{ bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true }],
    }),
    "GET /api/proxmox/ha-rules": () => ({ body: { readable: true, rules: [] } }),
    "POST /api/namespaces/team-c?dryRun=All": () => ({ body: {} }),
    "POST /api/clusters?dryRun=All": () => ({ body: { manifest: "kind: Cluster\n" } }),
    "GET /api/clusters/team-c/web": () => ({ body: lab }),
    ...routes,
  });
}

type User = ReturnType<typeof userEvent.setup>;

async function newNamespace(user: User, name: string): Promise<HTMLElement> {
  await user.selectOptions(await screen.findByLabelText("Namespace"), "New namespace");
  const field = await screen.findByLabelText("New namespace name");
  await user.type(field, name);
  return field;
}

async function toConfirm(user: User): Promise<void> {
  await user.type(screen.getByLabelText("Name"), "web");
  await waitFor(() => expect(screen.getByRole("option", { name: "RKE2" })).toBeInTheDocument());
  await user.selectOptions(screen.getByLabelText("Distribution"), "kubehenge-rke2");
  await user.type(screen.getByLabelText("Kubernetes version"), "v1.36.5+rke2r1");
  await user.click(screen.getByRole("button", { name: "Next" }));
  await waitFor(() => expect(screen.getByLabelText("Bridge")).toHaveValue("vmbr0"));
  await user.type(screen.getByLabelText("API address"), "10.0.0.20");
  await user.type(screen.getByLabelText("Node addresses"), "10.0.0.21-10.0.0.29");
  await user.type(screen.getByLabelText("Gateway"), "10.0.0.1");
  await user.type(screen.getByLabelText("DNS servers"), "10.0.0.1");
  const next = (): Promise<void> => user.click(screen.getByRole("button", { name: "Next" }));
  await next();
  await next();
  await next();
  await next();
}

describe("a new namespace in the create wizard", () => {
  it("shows the server's refusal at the field and holds the step", async () => {
    wizard({ "POST /api/namespaces/prod?dryRun=All": refused(taken) });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const field = await newNamespace(user, "prod");
    await waitFor(() => expect(field).toHaveAccessibleDescription("prod is taken. Enter another name."));
    await user.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByLabelText("Distribution")).toBeInTheDocument();
    await user.clear(field);
    await user.type(field, "team-c");
    await waitFor(() => expect(field).not.toHaveAccessibleDescription());
  });

  it("names the reserved rule in the message", async () => {
    wizard();
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const field = await newNamespace(user, "kube-x");
    expect(field).toHaveAccessibleDescription("kube-x is reserved. Avoid default, cert-manager, kube-* and *-system.");
  });

  it("puts New namespace last behind a separator, and keeps the name typed when switching back", async () => {
    wizard();
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const select = await screen.findByLabelText("Namespace");
    const options = within(select).getAllByRole("option");
    expect(options.at(-1)).toHaveTextContent("New namespace");
    expect(within(select).getByRole("separator")).toBeInTheDocument();
    await newNamespace(user, "team-c");
    await user.selectOptions(select, "team-a");
    await user.selectOptions(select, "New namespace");
    expect(screen.getByLabelText("New namespace name")).toHaveValue("team-c");
  });

  it("finds no name in use in a namespace that does not exist yet", async () => {
    wizard({}, [{ ...lab, namespace: "clusters", name: "web" }]);
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await newNamespace(user, "team-c");
    await user.type(screen.getByLabelText("Name"), "web");
    expect(screen.getByLabelText("Name")).not.toHaveAccessibleDescription();
  });

  it("says on Confirm that the namespace is new and shows the stages while it is made", async () => {
    const making = held();
    const creating = held();
    const calls = wizard({ "POST /api/namespaces/team-c": making.route, "POST /api/clusters": creating.route });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await newNamespace(user, "team-c");
    await toConfirm(user);
    expect(screen.getByText("team-c (new)")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "Create" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "Create" }));
    await screen.findByRole("button", { name: "Making namespace…" });
    expect(screen.getByRole("button", { name: "Making namespace…" })).toBeDisabled();
    making.answer({ body: {} });
    await screen.findByRole("button", { name: "Creating…" });
    creating.answer({ status: 201, body: lab });
    await waitFor(() => expect(window.location.pathname).toBe("/clusters/team-c/web"));
    expect(calls.map((c) => c.key)).toContain("POST /api/namespaces/team-c");
  });

  it("goes back to the field when Create finds the name refused", async () => {
    wizard({ "POST /api/namespaces/team-c": refused("namespace: team-c is taken. Enter another name.") });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await newNamespace(user, "team-c");
    await toConfirm(user);
    await waitFor(() => expect(screen.getByRole("button", { name: "Create" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "Create" }));
    const field = await screen.findByLabelText("New namespace name");
    await waitFor(() => expect(field).toHaveFocus());
    expect(field).toHaveAccessibleDescription("team-c is taken. Enter another name.");
  });

  it("says in few words that a namespace was not made, with the API's text behind Details", async () => {
    wizard({
      "POST /api/namespaces/team-c": {
        status: 502,
        body: {
          error: 'namespace: team-c not made: making namespace team-c: namespaces is forbidden: User "x" cannot create',
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await newNamespace(user, "team-c");
    await toConfirm(user);
    await waitFor(() => expect(screen.getByRole("button", { name: "Create" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "Create" }));
    const alert = await screen.findByText(/Namespace not made\. Try again\./u);
    expect(alert).toBeInTheDocument();
    expect(document.body).toHaveTextContent("namespaces is forbidden");
  });
});
