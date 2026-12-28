import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { newForm, withProposal } from "./create-form";
import { fakeServer, type Call, type Route } from "./fake-server";
import type { ClusterClass, ClusterProposal } from "./types";

const k3s: ClusterClass = {
  name: "kubehenge-k3s",
  distribution: "k3s",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+k3s\d+$` },
  variables: [
    { name: "controlPlaneEndpoint", required: true, schema: { type: "string" } },
    { name: "network", required: true, schema: { type: "object" } },
    { name: "storage", required: true, schema: { type: "string" } },
  ],
};

const proposalOf = (version: string, variables: Record<string, unknown>, bridge: string): ClusterProposal => ({
  cluster: { name: "cluster", class: k3s.name, version, controlPlaneReplicas: 1, workerReplicas: 1, variables },
  choices: bridge === "" ? [] : [{ field: "bridge", value: bridge }],
});

const proposed = proposalOf(
  "v1.35.4+k3s1",
  { storage: "fast", network: { bridge: "vmbr1", prefix: 23, gateway: "10.1.0.1", dnsServers: ["10.1.0.2"] } },
  "vmbr1",
);

const storage = (name: string): object => ({
  storage: name,
  node: "pve1",
  shared: false,
  content: ["images"],
  avail: 0,
  total: 0,
  usable: true,
});

// open renders the wizard with k3s chosen, over routes that a test may change.
async function open(answer: Route): Promise<{ user: UserEvent; calls: Call[]; routes: Record<string, Route> }> {
  window.history.replaceState(null, "", "/clusters/new");
  const routes: Record<string, Route> = {
    "GET /api/session": { body: { user: "alice@pve", csrf: "c1" } },
    "GET /api/classes": { body: [k3s] },
    "GET /api/versions/k3s": { body: { versions: ["v1.36.5+k3s1", "v1.35.4+k3s1"], stable: "v1.36.5+k3s1" } },
    "GET /api/clusters": { body: [] },
    "GET /api/proxmox/storages": { body: [storage("fast"), storage("slow")] },
    "GET /api/proxmox/nodes": { body: [] },
    "POST /api/clusters/proposal": answer,
    "POST /api/clusters?dryRun=All": { body: { manifest: "kind: Cluster\n" } },
  };
  const calls = fakeServer(routes);
  const user = userEvent.setup({ delay: null });
  render(<App />);
  await user.type(await screen.findByLabelText("Name"), "lab");
  await waitFor(() => expect(screen.getByRole("option", { name: "k3s" })).toBeInTheDocument());
  await user.selectOptions(screen.getByLabelText("Distribution"), k3s.name);
  return { user, calls, routes };
}

const version = (): HTMLElement => screen.getByLabelText("Kubernetes version");
const next = (user: UserEvent): Promise<void> => user.click(screen.getByRole("button", { name: "Next" }));

async function toStorage(user: UserEvent): Promise<void> {
  await user.type(screen.getByLabelText("API address"), "10.1.0.20");
  await user.type(screen.getByLabelText("Node addresses"), "10.1.0.21-10.1.0.29");
  await next(user);
  await screen.findByLabelText("Storage");
}

describe("the create wizard's proposed defaults", () => {
  it("are asked of the server and fill their fields", async () => {
    const { user, calls } = await open({ body: proposed });
    await waitFor(() => expect(version()).toHaveValue("v1.35.4+k3s1"));
    expect(calls.find((c) => c.key === "POST /api/clusters/proposal")?.body).toStrictEqual({
      name: "cluster",
      distribution: "k3s",
      bridge: "",
      namespace: "",
    });
    await next(user);
    expect(screen.getByLabelText("Bridge")).toHaveValue("vmbr1");
    expect(screen.getByLabelText("Gateway")).toHaveValue("10.1.0.1");
    expect(screen.getByLabelText("DNS servers")).toHaveValue("10.1.0.2");
    await toStorage(user);
    await waitFor(() => expect(screen.getByLabelText("Storage")).toHaveValue("fast"));
  });

  it("give way to what the user chooses", async () => {
    const { user } = await open({ body: proposed });
    await waitFor(() => expect(version()).toHaveValue("v1.35.4+k3s1"));
    await user.selectOptions(version(), "v1.36.5+k3s1");
    await next(user);
    await user.clear(screen.getByLabelText("Gateway"));
    await user.type(screen.getByLabelText("Gateway"), "10.1.0.254");
    expect(screen.getByLabelText("Gateway")).toHaveValue("10.1.0.254");
    act(() => {
      window.history.back();
    });
    await waitFor(() => expect(version()).toHaveValue("v1.36.5+k3s1"));
  });

  it("leave a field asking where the proposal has a question", async () => {
    const { user, calls } = await open({ body: proposalOf("", {}, "") });
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("POST /api/clusters/proposal"));
    await waitFor(() => expect(screen.getByRole("option", { name: /v1\.36\.5/u })).toBeInTheDocument());
    expect(version()).toHaveValue("");
    await user.selectOptions(version(), "v1.36.5+k3s1");
    await next(user);
    expect(screen.getByLabelText("Bridge")).toHaveValue("");
    await user.type(screen.getByLabelText("Bridge"), "vmbr0");
    await user.type(screen.getByLabelText("Gateway"), "10.1.0.1");
    await user.type(screen.getByLabelText("DNS servers"), "10.1.0.1");
    await toStorage(user);
    expect(screen.getByLabelText("Storage")).toHaveValue("");
  });

  it("can be asked again after a failure, which leaves the wizard usable", async () => {
    const { user, routes } = await open({ status: 500, body: { error: "cannot read the nodes" } });
    await expect(screen.findByText(/cannot read the nodes/iu)).resolves.toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("option", { name: /v1\.36\.5/u })).toBeInTheDocument());
    await user.selectOptions(version(), "v1.36.5+k3s1");
    routes["POST /api/clusters/proposal"] = { body: proposed };
    await user.click(screen.getByRole("button", { name: "Try now" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Try now" })).not.toBeInTheDocument());
    expect(version()).toHaveValue("v1.36.5+k3s1");
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Bridge")).toHaveValue("vmbr1"));
  });
});

const alma = { family: "almalinux", release: "10", title: "AlmaLinux 10", default: true };
const rocky = { family: "rocky", release: "10", title: "Rocky Linux 10", default: false };
const missing = "no kubeadm VM template on AlmaLinux 10 yet. An administrator builds it in Administration";
const kubeadm = {
  name: "kubehenge-kubeadm",
  distribution: "kubeadm",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+$` },
  variables: [{ name: "nodeOS", required: false, schema: { type: "object" } }, ...k3s.variables],
  nodeOSes: [
    { ...alma, mac: "selinux", noTemplate: missing },
    { ...rocky, mac: "selinux" },
  ],
};

describe("a default node OS without a template", () => {
  it("is said on its field, and the rest is still proposed", async () => {
    window.history.replaceState(null, "", "/clusters/new");
    const calls = fakeServer({
      "GET /api/session": { body: { user: "alice@pve", csrf: "c1" } },
      "GET /api/classes": { body: [kubeadm] },
      "GET /api/versions/kubeadm?nodeOS=almalinux-10": { body: { versions: [], error: missing } },
      "GET /api/versions/kubeadm?nodeOS=rocky-10": { body: { versions: ["v1.36.5"] } },
      "GET /api/clusters": { body: [] },
      "GET /api/proxmox/storages": { body: [] },
      "GET /api/proxmox/nodes": { body: [] },
      "POST /api/clusters/proposal": {
        body: {
          ...proposalOf("", proposed.cluster.variables, "vmbr1"),
          questions: [{ field: "nodeOS", question: missing }],
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.type(await screen.findByLabelText("Name"), "lab");
    await waitFor(() => expect(screen.getByRole("option", { name: "kubeadm" })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText("Distribution"), kubeadm.name);
    await waitFor(() =>
      expect(calls.find((c) => c.key === "POST /api/clusters/proposal")?.body).toMatchObject({
        nodeOS: "almalinux-10",
      }),
    );
    await next(user);
    expect(screen.getAllByText(/no kubeadm VM template on AlmaLinux 10 yet/iu)).not.toHaveLength(0);
    expect(screen.queryByRole("button", { name: "Try now" })).not.toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("Node OS"), "rocky-10");
    await waitFor(() => expect(screen.getByRole("option", { name: /v1\.36\.5/u })).toBeInTheDocument());
    await user.selectOptions(version(), "v1.36.5");
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Bridge")).toHaveValue("vmbr1"));
    expect(screen.getByLabelText("Gateway")).toHaveValue("10.1.0.1");
  });
});

describe("a chosen Kubernetes version the node OS has no template for", () => {
  it("gives way to the proposal's", () => {
    const offered = { versions: ["v1.35.4"] };
    const of = { offered, perOS: true, cls: undefined };
    const chosen = { ...newForm(), version: "v1.36.5" };
    const form = withProposal(chosen, proposalOf("v1.35.4", {}, ""), { ...of, kept: () => false });
    expect(form.version).toBe("v1.35.4");
  });
});
