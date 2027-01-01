import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { newAlerting } from "./Alerting";
import { App } from "./App";
import { newForm, request, withSiteZone, type Form } from "./create-form";
import { fakeServer, held, reads, type Route } from "./fake-server";
import { fromCluster, startKeys, withOfferedVersion } from "./start-from";
import type { Cluster, ClusterClass } from "./types";
import { quantity, record, text } from "./values";

const object = { type: "object" };
const rke2: ClusterClass = {
  name: "kubehenge-rke2",
  distribution: "rke2",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+rke2r\d+$` },
  variables: [
    "controlPlaneEndpoint",
    "network",
    "storage",
    "controlPlaneMachine",
    "workerMachine",
    "allowedNodes",
    "hostOutageGraceMinutes",
    "proxmoxHA",
    "csi",
    "ccm",
    "cni",
    "loadBalancer",
    "headlamp",
    "monitoring",
    "logs",
    "podSecurity",
    "cis",
    "istio",
    "rancher",
    "oidc",
    "namespaceLabels",
    "securityGroups",
    "firewall",
  ].map((name) => ({ name, required: false, schema: object })),
};

const web: Cluster = {
  namespace: "default",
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
  controlPlane: { desired: 3, ready: 3, available: 3, upToDate: 3 },
  workers: { desired: 2, ready: 2, available: 2, upToDate: 2 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 2 }],
  variables: {},
  pool: "/pool/kubehenge/default.web",
  allowed: { change: true, kubeconfig: true },
};

// A form unlike the defaults in everything a new cluster takes from another.
const chosen: Form = {
  ...newForm(),
  name: "web",
  className: "kubehenge-rke2",
  version: "v1.36.5+rke2r1",
  controlPlaneReplicas: 3,
  workerReplicas: 2,
  endpoint: "10.1.0.20",
  bridge: "vmbr1",
  vlan: "20",
  mtu: "1450",
  queues: "2",
  addresses: "10.1.0.21-10.1.0.29",
  prefix: 16,
  gateway: "10.1.0.1",
  dnsServers: "10.1.0.53, 1.1.1.1",
  searchDomains: "corp.example, example.org",
  ntpServers: "ntp.example.org, 192.0.2.5",
  securityGroups: "k8s, corp-base",
  firewallServing: false,
  firewallPorts: "tcp/8443",
  loadBalancer: "metallb",
  loadBalancerAddresses: "10.1.0.40-10.1.0.49",
  loadBalancerMode: "bgp",
  loadBalancerAsn: "65001",
  loadBalancerPeers: "10.1.0.1 64512",
  loadBalancerAuthenticated: true,
  storage: "tank",
  place: { placement: "nodes", haRule: "", nodes: ["pve1", "pve2"] },
  hostOutageGrace: "90",
  proxmoxHA: false,
  haGroups: false,
  controlPlaneMachine: { cores: 4, memoryMiB: 6144, diskGiB: 40 },
  workerMachine: { cores: 8, memoryMiB: 16_384, diskGiB: 80 },
  cni: "calico",
  headlamp: true,
  headlampHostname: "headlamp.example",
  headlampView: true,
  monitoring: true,
  grafanaHostname: "grafana.example",
  alerting: {
    ...newAlerting(),
    email: {
      on: true,
      smarthost: "mail.example:587",
      from: "alerts@example.org",
      to: "ops@example.org, oncall@example.org",
      username: "alerts",
      requireTLS: false,
    },
    slack: { on: true, channel: "#ops" },
    remoteWrite: { on: true, url: "https://mimir.example/push", auth: "basic", username: "tenant" },
    external: { on: true, urls: "https://am.example\nhttps://am2.example:9093", auth: "bearer", username: "" },
  },
  logs: { enabled: true, collector: "api", retentionDays: 14, sizeGiB: 20, outputs: [] },
  podSecurity: { admission: "restricted", kyverno: "restricted" },
  cis: true,
  istio: true,
  rancherRegister: false,
  oidc: [{ issuerURL: "https://id.example", clientID: "kubernetes" }],
  namespaceLabels: "team=payments\nenv=prod",
};

const taken = (f: Form): Partial<Form> => Object.fromEntries([...startKeys].map((k) => [k, f[k]]));

// freeOnTheGateway answers as the server does: free addresses on the network the gateway and
// prefix length give, and none on a /30. It keeps the questions that asked for nodes.
function freeOnTheGateway(asked: Record<string, unknown>[]): Route {
  return (body) => {
    const req = record(body);
    if ((quantity(req["nodes"]) ?? 0) > 0) {
      asked.push(req);
    }
    const prefix = quantity(req["prefix"]) ?? 16;
    const lan = (text(req["gateway"]) ?? "10.0.0.1").split(".").slice(0, 3).join(".");
    if (prefix === 30) {
      return { body: { network: `${lan}.0/30`, full: true, answering: [] } };
    }
    return {
      body: { network: `${lan}.0/${prefix}`, endpoint: `${lan}.20`, addresses: `${lan}.21-${lan}.23`, answering: [] },
    };
  };
}

// freeOnIPv6 answers on 2001:db8:7::/64 where the IPv6 gateway gives it, else on the bridge's.
const freeOnIPv6: Route = (body) => {
  const req = record(body);
  return text(req["gateway6"]) === "2001:db8:7::1" && quantity(req["prefix6"]) === 64
    ? {
        body: {
          network6: "2001:db8:7::/64",
          endpoint6: "2001:db8:7::14",
          addresses6: "2001:db8:7::15-2001:db8:7::17",
          answering: [],
        },
      }
    : {
        body: { network6: "2001:db8:1::/64", endpoint6: "2001:db8:1::14", addresses6: "2001:db8:1::15", answering: [] },
      };
};

// RKE2's class with a network variable that takes the address families.
const families: ClusterClass = {
  ...rke2,
  variables: rke2.variables.map((v) =>
    v.name === "network" ? { ...v, schema: { type: "object", properties: { ipFamilies: { type: "array" } } } } : v,
  ),
};

const zones = (f: Form): unknown => [f.backupFields.timeZone, f.etcdFields.timeZone, f.upgradeWindow?.timeZone];

// A zone no browser or test machine sits in, and a browser zone that is neither it nor UTC.
const siteZone = "Pacific/Chatham";
const browser = "America/Lima";

const scheduled: ClusterClass = {
  ...rke2,
  annotations: { "kubehenge.dev/time-zone": siteZone },
  variables: [
    ...rke2.variables.filter((v) => v.name !== "podSecurity"),
    {
      name: "podSecurity",
      required: false,
      schema: { type: "object", properties: { admission: { default: "baseline" } } },
    },
    { name: "etcdSnapshots", required: false, schema: object },
    { name: "upgrades", required: false, schema: object },
  ],
};

// sentCopy picks web in "Start from", or takes it from the address, as early as the page allows while
// the classes' answer is held back, and gives what Create then sends.
async function sentCopy(variables: Cluster["variables"], query = ""): Promise<Record<string, unknown>> {
  const resolved = new Intl.DateTimeFormat().resolvedOptions();
  vi.spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions").mockReturnValue({ ...resolved, timeZone: browser });
  window.history.replaceState(null, "", `/clusters/new${query}`);
  const classes = held();
  const sent: unknown[] = [];
  const source = {
    ...web,
    variables: {
      network: { bridge: "vmbr0", gateway: "10.0.0.1", prefix: 24, dnsServers: ["10.0.0.53"] },
      storage: "local-lvm",
      ...variables,
    },
  };
  const calls = fakeServer({
    "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1" } }),
    "GET /api/classes": classes.route,
    "GET /api/versions/rke2": () => ({ body: { versions: ["v1.36.5+rke2r1"], stable: "v1.36.5+rke2r1" } }),
    "GET /api/clusters": () => ({ body: [source] }),
    "GET /api/proxmox/storages": () => ({
      body: [{ storage: "local-lvm", type: "lvmthin", content: "images", shared: false }],
    }),
    "GET /api/proxmox/nodes": () => ({ body: [{ node: "pve1", online: true }] }),
    "GET /api/proxmox/nodes/pve1/bridges": () => ({
      body: [
        { bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true, cidr: "10.0.0.5/24", gateway: "10.0.0.1" },
      ],
    }),
    "GET /api/proxmox/nodes/pve1/dns": () => ({ body: { servers: ["10.0.0.53"], search: "" } }),
    "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free": () => ({
      body: { network: "10.0.0.0/24", endpoint: "10.0.0.20", addresses: "10.0.0.21-10.0.0.29", answering: [] },
    }),
    "POST /api/clusters?dryRun=All": () => ({ body: web }),
    "POST /api/clusters": (body) => {
      sent.push(body);
      return { body: web };
    },
  });
  const user = userEvent.setup({ delay: null });
  render(<App />);
  await waitFor(() => expect(reads(calls, "GET /api/clusters")).toBeGreaterThan(0));
  const early = await screen.findByLabelText("Start from", undefined, { timeout: 1000 }).catch(() => null);
  if (early !== null && query === "") {
    await user.selectOptions(early, "web");
  }
  classes.answer({ body: [scheduled] });
  await screen.findByRole("option", { name: "RKE2" });
  if (early === null && query === "") {
    await user.selectOptions(screen.getByLabelText("Start from"), "web");
  }
  await user.type(screen.getByLabelText("Name"), "next");
  await waitFor(() => expect(screen.getByLabelText("Kubernetes version")).toHaveValue("v1.36.5+rke2r1"));
  const next = async (step: string): Promise<void> => {
    await user.click(screen.getByRole("button", { name: "Next" }));
    await waitFor(() => expect(screen.getByRole("button", { name: step })).toHaveAttribute("aria-current", "step"));
  };
  await next("Network");
  await waitFor(() => expect(screen.getByLabelText("API address")).toHaveValue("10.0.0.20"));
  await next("Machines");
  await next("Add-ons");
  await next("Policies");
  await next("Confirm");
  await user.click(screen.getByRole("button", { name: /^Create$/u }));
  await waitFor(() => expect(sent).toHaveLength(1));
  return record(record(sent[0])["variables"]);
}

const cloneButton = (): HTMLElement => screen.getByRole("button", { name: "Clone…", hidden: true });

describe("a new cluster started from another", () => {
  it("runs schedules that name no zone in the site's, whenever it is picked", async () => {
    const sent = await sentCopy({
      etcdSnapshots: { enabled: true, schedule: "0 */6 * * *", keep: 5 },
      upgrades: { mode: "patch", window: { start: "03:00", durationMinutes: 120 } },
    });
    expect(sent["etcdSnapshots"]).toMatchObject({ timeZone: siteZone });
    expect(record(sent["upgrades"])["window"]).toMatchObject({ timeZone: siteZone });
    expect(sent["podSecurity"]).toBeUndefined();
  });

  it("keeps the zones the other cluster names, UTC and the browser's too", async () => {
    const sent = await sentCopy({
      etcdSnapshots: { enabled: true, schedule: "0 */6 * * *", timeZone: "UTC", keep: 5 },
      upgrades: { mode: "patch", window: { start: "03:00", durationMinutes: 120, timeZone: browser } },
    });
    expect(sent["etcdSnapshots"]).toMatchObject({ timeZone: "UTC" });
    expect(record(sent["upgrades"])["window"]).toMatchObject({ timeZone: browser });
  });

  it("runs them in the site's zone when Clone… opened the wizard before the classes came", async () => {
    const sent = await sentCopy({ etcdSnapshots: { enabled: true, schedule: "0 */6 * * *" } }, "?from=default%2Fweb");
    expect(sent["etcdSnapshots"]).toMatchObject({ timeZone: siteZone });
  });

  it("copies the level an older class gives a cluster that names none", () => {
    const cls: ClusterClass = {
      ...families,
      variables: [
        {
          name: "podSecurity",
          required: false,
          schema: { type: "object", properties: { admission: { type: "string", default: "baseline" } } },
        },
      ],
    };
    expect(fromCluster(web, { ...newForm(), cls }).podSecurity.admission).toBe("baseline");
    expect(fromCluster(web, newForm()).podSecurity.admission).toBe("privileged");
  });

  it("takes all but what each cluster has to itself", () => {
    const existing = { ...web, variables: request(chosen, rke2).variables };
    const started = fromCluster(existing, { ...newForm(), name: "next" });
    expect(taken(started)).toStrictEqual(taken(chosen));
    expect(started.ntpServers).toBe("ntp.example.org, 192.0.2.5");
    expect(started).toMatchObject({
      from: "default/web",
      name: "next",
      version: "v1.36.5+rke2r1",
      endpoint: "",
      addresses: "",
      loadBalancerAddresses: "",
      headlampHostname: "",
      grafanaHostname: "",
    });
  });

  it("takes the version of the cluster it copies", () => {
    expect(fromCluster({ ...web, version: "v1.36.2+rke2r1" }, chosen).version).toBe("v1.36.2+rke2r1");
  });

  it("runs its schedules in the site's zone where the other names none", () => {
    const site = "Pacific/Chatham";
    const form = withSiteZone(newForm(), site);
    expect(zones(fromCluster(web, form, site))).toStrictEqual([site, site, undefined]);
    const on = { backups: { enabled: true }, etcdSnapshots: { enabled: true }, upgrades: { mode: "patch" } };
    expect(zones(fromCluster({ ...web, variables: on }, form, site))).toStrictEqual([site, site, undefined]);
    expect(zones(fromCluster({ ...web, variables: on }, form))).toStrictEqual(["UTC", "UTC", "UTC"]);
  });

  it("starts with the firewall on where the other never set one", () => {
    expect(fromCluster(web, newForm())).toMatchObject({ firewall: true, firewallServing: true, firewallPorts: "" });
    const off = { ...web, variables: { firewall: { enabled: false } } };
    expect(fromCluster(off, newForm())).toMatchObject({ firewall: false });
  });

  it("autoscales its workers where the other does", () => {
    const autoscaled = {
      ...web,
      workerPools: [{ name: "md-0", class: "worker", replicas: 3, autoscaling: { min: 2, max: 6 } }],
    };
    expect(fromCluster(autoscaled, newForm())).toMatchObject({
      workerAutoscale: true,
      workerReplicas: 2,
      workerMax: 6,
    });
    expect(fromCluster(web, newForm())).toMatchObject({ workerAutoscale: false, workerReplicas: 2 });
  });

  it("starts from the defaults, and copies a cluster only when one is chosen", async () => {
    window.history.replaceState(null, "", "/clusters/new");
    const variables = { cni: "canal", network: { bridge: "vmbr1", gateway: "10.1.0.1", prefix: 16 } };
    const older = { ...web, name: "old", created: "2026-01-01T00:00:00Z" };
    const gone = { ...web, name: "gone", created: "2026-10-02T00:00:00Z", deleting: true };
    fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1" } }),
      "GET /api/classes": () => ({ body: [rke2] }),
      "GET /api/versions/rke2": () => ({ body: { versions: ["v1.36.5+rke2r1"], stable: "v1.36.5+rke2r1" } }),
      "GET /api/clusters": () => ({ body: [older, gone, { ...web, variables }] }),
      "GET /api/proxmox/storages": () => ({ body: [] }),
      "GET /api/proxmox/nodes": () => ({ body: [] }),
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const from = await screen.findByLabelText("Start from");
    await screen.findByRole("option", { name: "web" });
    expect(from).toHaveValue("");
    expect(
      within(from)
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toStrictEqual(["Defaults", "web", "old"]);
    expect(screen.getByLabelText("Distribution")).toHaveValue("");
    expect(screen.getByLabelText("Control-plane nodes")).toHaveValue("1");

    await user.type(screen.getByLabelText("Name"), "next");
    await user.selectOptions(from, "web");
    expect(screen.getByLabelText("Control-plane nodes")).toHaveValue("3");
    await user.selectOptions(from, "Defaults");
    expect(screen.getByLabelText("Distribution")).toHaveValue("");
    expect(screen.getByLabelText("Control-plane nodes")).toHaveValue("1");
    expect(screen.getByLabelText("Name")).toHaveValue("next");

    await user.selectOptions(from, "web");
    await waitFor(() => expect(screen.getByLabelText("Kubernetes version")).toHaveValue("v1.36.5+rke2r1"));
    await user.click(screen.getByRole("button", { name: "Next" }));
    await expect(screen.findByLabelText("Bridge")).resolves.toHaveValue("vmbr1");
    // Each copied value says so, the bridge and the gateway among them.
    const marks = screen.getAllByText("Copied from web");
    expect(marks.length).toBeGreaterThan(1);
    expect(screen.getByLabelText("Bridge").closest(".field")).toHaveTextContent("Copied from web");
    expect(screen.getByLabelText("Gateway").closest(".field")).toHaveTextContent("Copied from web");
    expect(screen.getByLabelText("Gateway")).toHaveValue("10.1.0.1");
    // No node reports the network on vmbr1, so the examples come from the gateway's.
    expect(screen.getByLabelText("Node addresses")).toHaveAccessibleDescription(
      "Ranges like 10.1.0.21-10.1.0.29, networks or addresses",
    );
    // The load balancer's example follows the gateway too.
    await user.selectOptions(screen.getByLabelText("Load balancer"), "MetalLB");
    expect(screen.getByLabelText("Load-balancer addresses")).toHaveAccessibleDescription(
      "Free addresses on the nodes' network, like 10.1.0.100-10.1.0.120",
    );
  });

  it("keeps the version of a cluster of another distribution, held to that distribution's versions", async () => {
    window.history.replaceState(null, "", "/clusters/new");
    const k3s: ClusterClass = { ...rke2, name: "kubehenge-k3s", distribution: "k3s", versionFormat: { pattern: ".*" } };
    fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1" } }),
      "GET /api/classes": () => ({ body: [rke2, k3s] }),
      "GET /api/versions/rke2": () => ({ body: { versions: ["v1.36.5+rke2r1"], stable: "v1.36.5+rke2r1" } }),
      "GET /api/versions/k3s": () => ({
        body: { versions: ["v1.37.1+k3s1", "v1.36.5+k3s1"], stable: "v1.36.5+k3s1" },
      }),
      "GET /api/clusters": () => ({
        body: [{ ...web, class: "kubehenge-k3s", distribution: "k3s", version: "v1.37.1+k3s1" }],
      }),
      "GET /api/proxmox/storages": () => ({ body: [] }),
      "GET /api/proxmox/nodes": () => ({ body: [] }),
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("option", { name: "web" });
    await user.selectOptions(await screen.findByLabelText("Start from"), "web");
    await waitFor(() => expect(screen.getByLabelText("Kubernetes version")).toHaveValue("v1.37.1+k3s1"));
    expect(screen.getByLabelText("Kubernetes version")).not.toHaveAccessibleDescription(/not offered/u);
  });

  it("falls back to the stable version, and says why, where the copied one is no longer offered", async () => {
    window.history.replaceState(null, "", "/clusters/new");
    fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1" } }),
      "GET /api/classes": () => ({ body: [rke2] }),
      "GET /api/versions/rke2": () => ({ body: { versions: ["v1.36.5+rke2r1"], stable: "v1.36.5+rke2r1" } }),
      "GET /api/clusters": () => ({ body: [{ ...web, version: "v1.36.2+rke2r1" }] }),
      "GET /api/proxmox/storages": () => ({ body: [] }),
      "GET /api/proxmox/nodes": () => ({ body: [] }),
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("option", { name: "web" });
    await user.selectOptions(await screen.findByLabelText("Start from"), "web");
    await waitFor(() => expect(screen.getByLabelText("Kubernetes version")).toHaveValue("v1.36.5+rke2r1"));
    expect(screen.getByLabelText("Kubernetes version")).toHaveAccessibleDescription(
      /web's v1\.36\.2\+rke2r1 is not offered\. Using v1\.36\.5\+rke2r1/u,
    );
  });

  it("gives way to the nearest newer version offered, else the stable one", () => {
    const copied = { ...newForm(), from: "default/web", version: "v1.37.1+rke2r1" };
    const offered = { versions: ["v1.36.6+rke2r2", "v1.37.99+rke2r1", "v1.38.2+rke2r1"], stable: "v1.36.6+rke2r2" };
    expect(withOfferedVersion(copied, offered).version).toBe("v1.37.99+rke2r1");
    expect(withOfferedVersion(copied, offered).versionNote).toBe(
      "web's v1.37.1+rke2r1 is not offered. Using v1.37.99+rke2r1",
    );
    expect(withOfferedVersion({ ...copied, version: "v1.40.0+rke2r1" }, offered).version).toBe("v1.36.6+rke2r2");
    expect(withOfferedVersion({ ...copied, version: "v1.38.2+rke2r1" }, offered).versionNote).toBe("");
  });

  it("suggests addresses on the network it took, not the bridge's", async () => {
    window.history.replaceState(null, "", "/clusters/new");
    const network = { bridge: "vmbr0", gateway: "10.0.70.1", prefix: 24 };
    const asked: Record<string, unknown>[] = [];
    fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1" } }),
      "GET /api/classes": () => ({ body: [rke2] }),
      "GET /api/versions/rke2": () => ({ body: { versions: ["v1.36.5+rke2r1"], stable: "v1.36.5+rke2r1" } }),
      "GET /api/clusters": () => ({ body: [{ ...web, variables: { network } }] }),
      "GET /api/proxmox/storages": () => ({ body: [] }),
      "GET /api/proxmox/nodes": () => ({ body: [{ node: "pve1", online: true }] }),
      "GET /api/proxmox/nodes/pve1/bridges": () => ({
        body: [
          { bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true, cidr: "10.0.0.5/16", gateway: "10.0.0.1" },
        ],
      }),
      "GET /api/proxmox/nodes/pve1/dns": () => ({ body: { servers: ["10.0.0.53"], search: "" } }),
      "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free": freeOnTheGateway(asked),
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const from = await screen.findByLabelText("Start from");
    await screen.findByRole("option", { name: "web" });
    await user.selectOptions(from, "web");
    await user.type(screen.getByLabelText("Name"), "next");
    await waitFor(() => expect(screen.getByLabelText("Kubernetes version")).toHaveValue("v1.36.5+rke2r1"));
    await user.click(screen.getByRole("button", { name: "Next" }));

    const addresses = await screen.findByLabelText("Node addresses");
    await waitFor(() => expect(addresses).toHaveValue("10.0.70.21-10.0.70.23"));
    expect(screen.getByLabelText("API address")).toHaveValue("10.0.70.20");
    expect(asked.at(-1)).toMatchObject({ gateway: "10.0.70.1", prefix: 24 });
    expect(addresses).toHaveAccessibleDescription("Ranges like 10.0.70.21-10.0.70.29, networks or addresses");

    // A full network leaves the fields empty and says so.
    const prefix = screen.getByLabelText("Prefix length");
    await user.clear(prefix);
    await user.type(prefix, "30");
    await waitFor(() => expect(addresses).toHaveAccessibleDescription("No free addresses found in 10.0.70.0/30"));
    expect(addresses).toHaveValue("");
    expect(screen.getByLabelText("API address")).toHaveValue("");
    await user.clear(prefix);
    await user.type(prefix, "24");
    await waitFor(() => expect(addresses).toHaveValue("10.0.70.21-10.0.70.23"));

    // A gateway typed over the copied one moves no address the user left alone. It is marked instead.
    const gateway = screen.getByLabelText("Gateway");
    await user.clear(gateway);
    await user.type(gateway, "192.168.5.1");
    await waitFor(() => expect(gateway).toHaveAccessibleDescription(/Not in the bridge's network 10\.0\.0\.0\/16/u));
    expect(addresses).toHaveValue("10.0.70.21-10.0.70.23");
    expect(screen.getByLabelText("API address")).toHaveValue("10.0.70.20");

    // Typed addresses replace the message.
    await user.clear(addresses);
    await user.type(addresses, "10.0.70.2");
    expect(addresses).toHaveAccessibleDescription(/Ranges like/u);
    expect(addresses).not.toHaveAccessibleDescription(/No free addresses/u);
  });

  it("suggests IPv6 addresses on the IPv6 network it took", async () => {
    window.history.replaceState(null, "", "/clusters/new");
    const network = { bridge: "vmbr0", ipFamilies: ["IPv6"], ipv6: { gateway: "2001:db8:7::1", prefix: 64 } };
    fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1" } }),
      "GET /api/classes": () => ({ body: [families] }),
      "GET /api/versions/rke2": () => ({ body: { versions: ["v1.36.5+rke2r1"], stable: "v1.36.5+rke2r1" } }),
      "GET /api/clusters": () => ({ body: [{ ...web, variables: { network } }] }),
      "GET /api/proxmox/storages": () => ({ body: [] }),
      "GET /api/proxmox/nodes": () => ({ body: [{ node: "pve1", online: true }] }),
      "GET /api/proxmox/nodes/pve1/bridges": () => ({
        body: [
          {
            bridge: "vmbr0",
            node: "pve1",
            vlanAware: false,
            usable: true,
            cidr: "10.0.0.5/16",
            gateway: "10.0.0.1",
            cidr6: "2001:db8:1::5/64",
            gateway6: "2001:db8:1::1",
          },
        ],
      }),
      "GET /api/proxmox/nodes/pve1/dns": () => ({ body: { servers: [], search: "" } }),
      "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free": freeOnIPv6,
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const from = await screen.findByLabelText("Start from");
    await screen.findByRole("option", { name: "web" });
    await user.selectOptions(from, "web");
    await user.type(screen.getByLabelText("Name"), "next");
    await waitFor(() => expect(screen.getByLabelText("Kubernetes version")).toHaveValue("v1.36.5+rke2r1"));
    await user.click(screen.getByRole("button", { name: "Next" }));

    const addresses = await screen.findByLabelText("Node addresses");
    await waitFor(() => expect(addresses).toHaveValue("2001:db8:7::15-2001:db8:7::17"));
    expect(screen.getByLabelText("API address")).toHaveValue("2001:db8:7::14");
    expect(screen.getByLabelText("Gateway")).toHaveValue("2001:db8:7::1");
  });

  it("is chosen when a cluster's Clone… opened the wizard", async () => {
    window.history.replaceState(null, "", "/clusters");
    fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1", canCreate: true } }),
      "GET /api/classes": () => ({ body: [rke2] }),
      "GET /api/versions/rke2": () => ({ body: { versions: ["v1.36.5+rke2r1"], stable: "v1.36.5+rke2r1" } }),
      "GET /api/clusters": () => ({ body: [web] }),
      "GET /api/clusters/default/web": () => ({ body: web }),
      "GET /api/proxmox/storages": () => ({ body: [] }),
      "GET /api/proxmox/nodes": () => ({ body: [] }),
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const row = await screen.findByRole("button", { name: /^Actions for web/u });
    const clone = "/clusters/new?from=default%2Fweb";
    await user.click(row);
    expect(screen.getByRole("link", { name: "Clone…", hidden: true })).toHaveAttribute("href", clone);
    await user.click(screen.getByRole("link", { name: "web" }));
    await user.click(await screen.findByRole("button", { name: "More actions" }));
    const more = screen.getByRole("link", { name: "Clone…", hidden: true });
    expect(more).toHaveAttribute("href", clone);
    await user.click(more);
    await waitFor(() => expect(screen.getByLabelText("Start from")).toHaveValue("default/web"));
    expect(screen.getByLabelText("Control-plane nodes")).toHaveValue("3");
  });

  it("shows Clone… off with the reason when creating is refused", async () => {
    window.history.replaceState(null, "", "/clusters");
    fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1", canCreate: false } }),
      "GET /api/clusters": () => ({ body: [web] }),
      "GET /api/clusters/default/web": () => ({ body: web }),
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const reason = "Creating clusters needs VM.Allocate on the workload pool.";
    await user.click(await screen.findByRole("button", { name: /^Actions for web/u }));
    expect(cloneButton()).toHaveAttribute("aria-disabled", "true");
    expect(cloneButton()).toHaveAttribute("data-reason", reason);
    await user.click(screen.getByRole("link", { name: "web" }));
    await user.click(await screen.findByRole("button", { name: "More actions" }));
    expect(cloneButton()).toHaveAttribute("aria-disabled", "true");
    expect(cloneButton()).toHaveAttribute("data-reason", reason);
  });

  it("is not offered before there is a cluster", async () => {
    window.history.replaceState(null, "", "/clusters/new");
    const calls = fakeServer({
      "GET /api/session": () => ({ body: { user: "alice@pve", csrf: "c1" } }),
      "GET /api/classes": () => ({ body: [rke2] }),
      "GET /api/clusters": () => ({ body: [] }),
      "GET /api/proxmox/storages": () => ({ body: [] }),
      "GET /api/proxmox/nodes": () => ({ body: [] }),
    });
    render(<App />);
    await waitFor(() => expect(reads(calls, "GET /api/clusters")).toBeGreaterThan(0));
    await screen.findByRole("option", { name: "RKE2" });
    expect(screen.queryByLabelText("Start from")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Distribution")).toHaveValue("");
  });
});
