import { act, render, screen, waitFor, within, type BoundFunctions, type queries } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { cleanTargets, targetProblems } from "./BackupTargets";
import { fakeServer, reads, type Route } from "./fake-server";
import { addressRows, proxySummary } from "./Setup";
import { siteCARollText, withRoots } from "./setup-fields-company";
import { formOf, settings, setupFieldProblems, setupProblems, switchedBackOn, type SetupForm } from "./setup-form";

const form: SetupForm = {
  nodes: ["pve1"],
  imageDatastore: "local",
  vmDatastore: "local-lvm",
  bridge: "vmbr0",
  vlan: "",
  mtu: "",
  families: "ipv4",
  nodeAddresses: "192.0.2.11/24",
  nodeAddresses6: "",
  apiAddress: "192.0.2.10",
  gateway: "192.0.2.1",
  gateway6: "",
  dnsServers: "192.0.2.1, 1.1.1.1",
  searchDomains: "",
  timeServers: "",
  workloadDatastores: ["local-lvm"],
  workloadBridges: ["vmbr0"],
  bootstrapDatastore: "local",
  mirrors: "",
  chartMirrors: "",
  chartMirrorCA: "",
  releaseMirror: "",
  releaseMirrorCA: "",
  siteCA: "",
  timeZone: "",
  vmIDRange: "",
  proxyURL: "",
  proxyUser: "",
  proxyPassword: "",
  proxyPasswordSaved: false,
  proxyPasswordAction: "keep",
  proxyExceptions: "",
  proxyCA: "",
  podSubnets: "",
  serviceSubnets: "",
  clusterOIDC: [],
  proxmoxHA: false,
  offerHARules: false,
  backupTargets: [],
  etcdRestore: true,
  restoreLeftOff: false,
  refresh: true,
  refreshWeekday: "Sun",
  refreshTime: "01:00",
  refreshTimeZone: "UTC",
  refreshStorage: "",
  refreshNode: "",
  creatorBuilds: false,
  kubeadmPatches: true,
  clusterSysAudit: true,
  nodeBootLogs: true,
  apiAuditLog: true,
  extraClusterNamespaces: [],
  headlampSignIn: true,
  headlampActions: true,
  passphrase: "",
};

const administrator = { "GET /api/session": { body: { user: "root@pam", csrf: "c1" } } };

const administration = {
  "GET /api/appliance/upgrades": {
    body: { version: "0.1.0", available: [], settings: { policy: "off", hour: 3, timeZone: "UTC" } },
  },
  "GET /api/templates": { body: { templates: [] } },
};

const forClusters = (group: string): BoundFunctions<typeof queries> =>
  within(screen.getByRole("group", { name: group }));

const fieldOf = (control: HTMLElement): HTMLElement => control.closest<HTMLElement>(".field") ?? document.body;

const oneNode = {
  "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
  "GET /api/proxmox/storages": {
    body: [
      {
        storage: "local",
        node: "pve1",
        shared: false,
        content: ["iso", "import", "images"],
        avail: 10,
        total: 100,
        usable: true,
      },
      { storage: "local-lvm", node: "pve1", shared: false, content: ["images"], avail: 90, total: 100, usable: true },
    ],
  },
  "GET /api/proxmox/nodes/pve1/bridges": {
    body: [
      {
        bridge: "vmbr0",
        node: "pve1",
        vlanAware: false,
        usable: true,
        cidr: "192.0.2.5/24",
        gateway: "192.0.2.1",
        cidr6: "2001:db8::5/64",
        gateway6: "2001:db8::1",
      },
      { bridge: "vmbr1", node: "pve1", vlanAware: true, usable: true },
    ],
  },
  "GET /api/proxmox/nodes/pve1/dns": {
    body: { servers: ["192.0.2.53", "2001:db8::53", "198.51.100.53"], search: "corp.example" },
  },
};

const dualStack: Partial<SetupForm> = {
  families: "ipv6-ipv4",
  nodeAddresses6: "2001:db8::11/64",
  gateway6: "2001:db8::1",
  apiAddress: "2001:db8::10",
  dnsServers: "192.0.2.53, 2001:db8::53",
};
const ipv6Only: Partial<SetupForm> = { ...dualStack, families: "ipv6", dnsServers: "2001:db8::53" };

const addressesOf = (n: number, prefix: string): string =>
  Array.from({ length: n }, (_, i) => `${prefix}${11 + i}/24`).join(" ");
const six = (n: number): string => Array.from({ length: n }, (_, i) => `2001:db8::${11 + i}/64`).join(" ");

type NetworkKey = "nodes" | "nodeAddresses" | "nodeAddresses6" | "gateway" | "gateway6" | "apiAddress" | "dnsServers";
const networkKeys: NetworkKey[] = [
  "nodes",
  "nodeAddresses",
  "nodeAddresses6",
  "gateway",
  "gateway6",
  "apiAddress",
  "dnsServers",
];

function network(over: Partial<SetupForm>): Partial<Record<NetworkKey, string>> {
  const p = setupFieldProblems({ ...form, ...over });
  const out: Partial<Record<NetworkKey, string>> = {};
  for (const k of networkKeys) {
    const problem = p[k];
    if (problem !== undefined) {
      out[k] = problem;
    }
  }
  return out;
}

const next = async (user: UserEvent): Promise<void> => user.click(screen.getByRole("button", { name: "Next" }));

const withJob = (job: unknown): void => {
  fakeServer({
    ...administrator,
    "GET /api/setup": { body: { appliance: true, ready: false, allowed: true, job } },
    "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
    "GET /api/proxmox/storages": { body: [] },
    "GET /api/proxmox/nodes/pve1/bridges": { body: [] },
  });
};

const certificateIn = (days: number): void => {
  fakeServer({
    ...administrator,
    "GET /api/setup": {
      body: {
        appliance: true,
        ready: true,
        allowed: true,
        applianceVMID: 105,
        certificateExpires: new Date(Date.now() + days * 86_400_000).toISOString(),
      },
    },
    "GET /api/clusters": { body: [] },
  });
};

const problems = (over: Partial<SetupForm>) => setupFieldProblems({ ...form, ...over });

async function editStored(stored: object, busyClusters: string[] = []): Promise<void> {
  fakeServer({
    ...administrator,
    ...administration,
    ...oneNode,
    "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: stored, busyClusters } },
  });
  const user = userEvent.setup({ delay: null });
  render(<App />);
  await user.click(await screen.findByRole("button", { name: "Edit" }));
}

const pveStorage = (storage: string, content: string[]): Record<string, unknown> => ({
  storage,
  node: "pve1",
  shared: false,
  content,
  avail: 90,
  total: 100,
  usable: true,
});

const confirmApply = async (user: UserEvent): Promise<void> => {
  const ask = await screen.findByRole("dialog", { name: "Apply management cluster" });
  await user.click(within(ask).getByRole("button", { name: "Apply" }));
};

const copyALongLog = async (whole: Route): Promise<void> => {
  const job = {
    user: "root@pam",
    kind: "apply",
    started: "2026-01-01T10:20:30Z",
    state: "running",
    log: ["two"],
    lines: 2,
  };
  fakeServer({
    ...administrator,
    "GET /api/setup": { body: { appliance: true, ready: false, allowed: true, job } },
    "GET /api/setup?log=all": whole,
  });
  const user = userEvent.setup({ delay: null });
  render(<App />);
  await user.click(await screen.findByRole("button", { name: "Copy log" }));
};

describe("setup", () => {
  it("builds the settings", () => {
    expect(settings({ ...form, vlan: "30" })).toStrictEqual({
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      vlan: 30,
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1", "1.1.1.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
      templateRefresh: { enabled: true, weekday: "Sun", time: "01:00", timeZone: "UTC" },
    });
  });

  it("builds the templates again every week unless switched off", () => {
    const { templateRefresh: _, ...unnamed } = settings(form);
    expect(formOf(unnamed)).toHaveProperty("refresh", true);
    expect(settings({ ...form, refresh: false }).templateRefresh).toStrictEqual({ enabled: false });
    const saved = settings({
      ...form,
      refreshWeekday: "Wed",
      refreshStorage: "local-lvm",
      creatorBuilds: true,
    });
    expect(saved.templateRefresh).toStrictEqual({
      enabled: true,
      weekday: "Wed",
      time: "01:00",
      timeZone: "UTC",
      storage: "local-lvm",
      creatorBuilds: true,
    });
    expect(formOf(saved)).toMatchObject({
      refreshWeekday: "Wed",
      creatorBuilds: true,
      kubeadmPatches: true,
    });
    const off = settings({ ...form, kubeadmPatches: false });
    expect(off.templateRefresh).toMatchObject({ kubeadmPatches: false });
    expect(formOf(off)).toMatchObject({ kubeadmPatches: false });
  });

  it("reads registry mirrors and ranges", () => {
    const s = settings({
      ...form,
      mirrors: "ghcr.io=http://10.0.0.1:5000\ndocker.io = https://a\ndocker.io=https://b\n",
      serviceSubnets: "172.20.0.0/16",
    });
    expect(s.registryMirrors).toStrictEqual({
      "ghcr.io": ["http://10.0.0.1:5000"],
      "docker.io": ["https://a", "https://b"],
    });
    expect(s.serviceSubnets).toStrictEqual(["172.20.0.0/16"]);
    expect(s.podSubnets).toBeUndefined();
  });

  it("sends chart mirrors and their authority only when set", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    expect(settings(form)).not.toHaveProperty("chartRepositories");
    expect(settings({ ...form, chartMirrors: " \n" })).not.toHaveProperty("chartRepositories");
    expect(
      settings({
        ...form,
        chartMirrors:
          "ghcr.io = oci://registry.example.org/ghcr\ncharts.jetstack.io=https://charts.example.org/jetstack\n",
      }).chartRepositories,
    ).toStrictEqual({
      mirrors: {
        "ghcr.io": "oci://registry.example.org/ghcr",
        "charts.jetstack.io": "https://charts.example.org/jetstack",
      },
    });
    expect(
      settings({ ...form, chartMirrors: "ghcr.io=oci://m.example", chartMirrorCA: ` ${pem}\n\n` }).chartRepositories,
    ).toStrictEqual({ mirrors: { "ghcr.io": "oci://m.example" }, caBundle: `${pem}\n` });
  });

  it("reads saved chart mirrors back into the form", () => {
    const saved = {
      ...settings(form),
      chartRepositories: {
        mirrors: { "ghcr.io": "oci://m.example/ghcr", "charts.jetstack.io": "https://m.example/jetstack" },
        caBundle: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n",
      },
    };
    const again = formOf(saved);
    expect(again.chartMirrors).toBe("ghcr.io=oci://m.example/ghcr\ncharts.jetstack.io=https://m.example/jetstack");
    expect(again.chartMirrorCA).toBe(saved.chartRepositories.caBundle);
    expect(settings({ ...again, passphrase: "" }).chartRepositories).toStrictEqual(saved.chartRepositories);
    expect(formOf(settings(form)).chartMirrors).toBe("");
  });

  it("checks the chart mirrors and their authority", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    const ok = "ghcr.io=oci://registry.example.org/ghcr";
    expect(problems({ chartMirrors: `${ok}\ncharts.example=http://10.0.0.1:8080` })).toStrictEqual({});
    expect(problems({ chartMirrors: "ghcr.io oci://m.example" }).chartMirrors).toMatch(
      /^ghcr.io oci:\/\/m.example is not in the form host=/u,
    );
    const wrong = [
      "ghcr.io=",
      "=oci://m.example",
      "ghcr.io=registry.example.org",
      "ghcr.io=ftp://m.example",
      "ghcr.io=oci://m.example/",
      "ghcr.io=https://m.example/jetstack/",
      "ghcr.io=https://user:pw@m.example",
      "ghcr.io=oci://m.example/a b",
      "a/b=oci://m.example",
    ];
    const accepted = wrong.filter((line) => problems({ chartMirrors: line }).chartMirrors === undefined);
    expect(accepted).toStrictEqual([]);
    expect(problems({ chartMirrors: `${ok}\nbroken` }).chartMirrors).toMatch(/^broken is not/u);
    expect(problems({ chartMirrors: ok, chartMirrorCA: pem })).toStrictEqual({});
    expect(problems({ chartMirrors: ok, chartMirrorCA: "junk" }).chartMirrorCA).toBe("Holds no PEM certificate.");
    expect(problems({ chartMirrors: ok, chartMirrorCA: "-----BEGIN PRIVATE KEY-----\nx" }).chartMirrorCA).toBe(
      "Block 1 is not a complete PEM block.",
    );
    expect(problems({ chartMirrorCA: pem }).chartMirrorCA).toBe("Add a chart mirror first.");
    const authority = (chartMirrorCA: string): string | undefined =>
      problems({ chartMirrors: ok, chartMirrorCA }).chartMirrorCA;
    expect(
      authority(`##\n## Bundle of CA Root Certificates\n##\n\nISRG Root X1\n============\n${pem}`),
    ).toBeUndefined();
    expect(authority(`${pem}\n`.repeat(2000))).toBeUndefined();
    expect(authority(`${pem}\n`.repeat(5000))).toBe("At most 256 KiB.");
    expect(authority(`${pem.slice(1)}\n${pem}`)).toBe("Has a damaged BEGIN or END line on line 1.");
    expect(authority("# -----BEGIN CERTIFICATE----- follows")).toBe("Block 1 is not a complete PEM block.");
  });

  it("sends the release mirror and its authority only when set, and reads them back", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    expect(settings(form)).not.toHaveProperty("releaseMirror");
    const sent = settings({ ...form, releaseMirror: " https://m.example/github ", releaseMirrorCA: ` ${pem}\n\n` });
    expect(sent.releaseMirror).toStrictEqual({ url: "https://m.example/github", caBundle: `${pem}\n` });
    const again = formOf(sent);
    expect(again.releaseMirror).toBe("https://m.example/github");
    expect(settings({ ...again, passphrase: "" }).releaseMirror).toStrictEqual(sent.releaseMirror);
    expect(formOf(settings(form)).releaseMirror).toBe("");
  });

  it("checks the release mirror and its authority", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    for (const ok of ["https://m.example", "http://10.0.0.1:8080/github", "https://[2001:db8::1]:8443/gh"]) {
      expect(problems({ releaseMirror: ok })).toStrictEqual({});
    }
    const wrong = [
      "m.example",
      "ftp://m.example",
      "https://m.example/",
      "https://user:pw@m.example",
      "https://m.example/a b",
      "https://m.example/?a=b",
      "https://m.example/a;b",
    ];
    const accepted = wrong.filter((address) => problems({ releaseMirror: address }).releaseMirror === undefined);
    expect(accepted).toStrictEqual([]);
    expect(problems({ releaseMirror: "https://m.example", releaseMirrorCA: pem })).toStrictEqual({});
    expect(problems({ releaseMirror: "https://m.example", releaseMirrorCA: "junk" }).releaseMirrorCA).toBe(
      "Holds no PEM certificate.",
    );
    expect(problems({ releaseMirror: "http://m.example", releaseMirrorCA: pem }).releaseMirrorCA).toBe(
      "A certificate needs an https:// mirror.",
    );
    expect(problems({ releaseMirrorCA: pem }).releaseMirrorCA).toBe("Add a release mirror first.");
  });

  it("sends the site CA and time zone only when set, and reads them back", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    expect(settings(form)).not.toHaveProperty("siteCA");
    expect(settings(form)).not.toHaveProperty("timeZone");
    const sent = settings({ ...form, siteCA: ` ${pem}\n\n`, timeZone: " Europe/Zurich " });
    expect(sent.siteCA).toBe(`${pem}\n`);
    expect(sent.timeZone).toBe("Europe/Zurich");
    const again = formOf(sent);
    expect(again.siteCA).toBe(`${pem}\n`);
    expect(again.timeZone).toBe("Europe/Zurich");
    expect(formOf(settings(form)).siteCA).toBe("");
  });

  it("checks the site CA and time zone", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    expect(problems({ siteCA: pem, timeZone: "Europe/Zurich" })).toStrictEqual({});
    expect(problems({ timeZone: "UTC" })).toStrictEqual({});
    expect(problems({ siteCA: "junk" }).siteCA).toBe("Holds no PEM certificate.");
    const keyBlock = pem.replaceAll("CERTIFICATE", "PRIVATE KEY");
    const keyHead = keyBlock.slice(0, keyBlock.indexOf("\n"));
    expect(problems({ siteCA: keyHead }).siteCA).toBe("Block 1 is not a complete PEM block.");
    expect(problems({ siteCA: keyBlock }).siteCA).toBe("Holds a private key. Give certificates only.");
    const curl = `##\n## Bundle of CA Root Certificates\n##\n\nISRG Root X1\n============\n${pem}\n# ---------- Example Root CA ----------\n${pem}`;
    expect(problems({ siteCA: curl })).toStrictEqual({});
    expect(problems({ releaseMirror: "https://m.example", releaseMirrorCA: curl })).toStrictEqual({});
    expect(problems({ siteCA: `${pem}\nextra` }).siteCA).toBe("Has text after its last PEM block on line 4.");
    expect(problems({ siteCA: pem.replace("-----BEGIN", "----BEGIN") }).siteCA).toBe(
      "Has a damaged BEGIN or END line on line 1.",
    );
    for (const zone of ["Mars/Olympus", "Europe/zurich", "Factory", "Europe/Kyiv", "Etc/GMT+1"]) {
      expect(problems({ timeZone: zone })).toStrictEqual({});
    }
  });

  it("says how many clusters a site CA replaces, and when, in one short sentence", () => {
    expect(siteCARollText({ inherits: 3, now: 0, windows: 0, waiting: 0 })).toBe("");
    expect(siteCARollText({ inherits: 3, now: 2, windows: 1, waiting: 0 })).toBe(
      "Replaces nodes (2 now, 1 at window).",
    );
    expect(siteCARollText({ inherits: 6, now: 4, windows: 1, waiting: 1 })).toBe(
      "Replaces nodes (4 now, 1 at window, 1 queued).",
    );
    expect(siteCARollText({ inherits: 1, now: 0, windows: 1, waiting: 0 })).toBe("Replaces nodes (1 at window).");
    const longest = siteCARollText({ inherits: 99, now: 99, windows: 99, waiting: 99 });
    expect(longest.split(/\s+/u).length).toBeLessThanOrEqual(10);
    expect(longest).not.toContain(":");
  });

  it("sends a proxy only when it has an address", () => {
    expect(settings(form)).not.toHaveProperty("proxy");
    expect(settings({ ...form, proxyExceptions: "a.example.com", proxyCA: "x" })).not.toHaveProperty("proxy");
    expect(settings({ ...form, proxyURL: " http://proxy.example:3128 " }).proxy).toStrictEqual({
      url: "http://proxy.example:3128",
    });
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    expect(
      settings({ ...form, proxyURL: "https://proxy.example", proxyExceptions: ".corp, 10.0.0.0/8", proxyCA: pem })
        .proxy,
    ).toStrictEqual({ url: "https://proxy.example", noProxy: [".corp", "10.0.0.0/8"], caBundle: `${pem}\n` });
  });

  it("sends the proxy's user and password apart from its address", () => {
    const base = { ...form, proxyURL: "http://proxy.example:3128", proxyUser: " alice " };
    expect(settings({ ...base, proxyPassword: "hunter2" }).proxy).toStrictEqual({
      url: "http://proxy.example:3128",
      user: "alice",
      password: "hunter2",
    });
    expect(settings({ ...form, proxyURL: "http://proxy.example:3128", proxyPassword: "hunter2" }).proxy).toStrictEqual({
      url: "http://proxy.example:3128",
    });
    const saved = formOf({
      ...settings(base),
      proxy: { url: "http://proxy.example:3128", user: "alice", passwordSet: true },
    });
    expect(saved).toMatchObject({ proxyUser: "alice", proxyPassword: "", proxyPasswordSaved: true });
    expect(JSON.stringify(settings(saved).proxy)).not.toContain("password");
    expect(settings({ ...saved, proxyPasswordAction: "remove" }).proxy).toStrictEqual({
      url: "http://proxy.example:3128",
      user: "alice",
      clearPassword: true,
    });
    expect(settings({ ...saved, proxyPasswordAction: "replace", proxyPassword: "new" }).proxy).toMatchObject({
      password: "new",
    });
    expect(proxySummary({ url: "http://proxy.example:3128", user: "alice", passwordSet: true })).toBe(
      "http://proxy.example:3128, user alice, password set",
    );
    expect(proxySummary(undefined)).toBe("None");
  });

  it("checks the proxy without repeating what was typed", () => {
    const inside = problems({ proxyURL: "http://alice:hunter2@proxy.example:3128" });
    expect(inside.proxyURL).toBe("Leave the user name and password out. They have fields of their own.");
    expect(JSON.stringify(inside)).not.toContain("hunter2");
    expect(problems({ proxyURL: "http://proxy.example:3128", proxyPassword: "hunter2" }).proxyUser).toBe(
      "Enter the user name for the password.",
    );
    expect(problems({ proxyURL: "http://proxy.example:3128", proxyUser: "alice" })).toStrictEqual({});
    expect(problems({ proxyUser: "alice" }).proxyURL).toBe("Enter the proxy address.");
    const bad = problems({ proxyURL: "proxy.example" });
    expect(bad.proxyURL).toBe("Use an http:// or https:// address without a path.");
    expect(problems({ proxyURL: "http://proxy.example/pac" }).proxyURL).toMatch(/without a path/u);
    expect(problems({ proxyExceptions: ".corp" }).proxyURL).toBe("Enter the proxy address.");
    expect(problems({ proxyURL: "http://p.example", proxyExceptions: "ok.example, bad?" }).proxyExceptions).toBe(
      "bad? is no host, domain, address or network.",
    );
    expect(problems({ proxyURL: "http://p.example", proxyExceptions: ".corp, 10.0.0.0/8, [::1]" })).not.toHaveProperty(
      "proxyExceptions",
    );
    expect(problems({ proxyURL: "http://p.example", proxyCA: "junk" }).proxyCA).toBe("Holds no PEM certificate.");
    expect(problems({ proxyURL: "http://p.example", proxyCA: "-----BEGIN PRIVATE KEY-----\nx" }).proxyCA).toBe(
      "Block 1 is not a complete PEM block.",
    );
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n";
    const authority = (proxyCA: string): string | undefined =>
      problems({ proxyURL: "http://p.example", proxyCA }).proxyCA;
    expect(authority(`subject=CN=proxy\n${pem}`)).toBeUndefined();
    expect(authority(pem.repeat(2000))).toBeUndefined();
    expect(authority(pem.repeat(5000))).toBe("At most 256 KiB.");
    expect(authority(`${pem.slice(1)}${pem}`)).toBe("Has a damaged BEGIN or END line on line 1.");
  });

  it("asks for Proxmox VE HA only when it is switched on", () => {
    expect(settings({ ...form, proxmoxHA: true })).toHaveProperty("proxmoxHA", true);
    expect(settings(form)).not.toHaveProperty("proxmoxHA");
    expect([formOf(settings({ ...form, proxmoxHA: true })).proxmoxHA, formOf(settings(form)).proxmoxHA]).toStrictEqual([
      true,
      false,
    ]);
  });

  it("offers the HA rules to cluster creators only when an administrator says so", () => {
    expect(settings({ ...form, offerHARules: true })).toHaveProperty("offerHARules", true);
    expect(settings(form)).not.toHaveProperty("offerHARules");
    expect([
      formOf(settings({ ...form, offerHARules: true })).offerHARules,
      formOf(settings(form)).offerHARules,
    ]).toStrictEqual([true, false]);
  });

  it("gives clusters the HA rule labels unless it is switched off", () => {
    const off = settings({ ...form, clusterSysAudit: false });
    expect(off).toHaveProperty("clusterSysAudit", false);
    expect(settings(form)).not.toHaveProperty("clusterSysAudit");
    expect([formOf(settings(form)).clusterSysAudit, formOf(off).clusterSysAudit]).toStrictEqual([true, false]);
  });

  it("reads nodes' boot logs through the guest agent unless it is switched off", () => {
    const off = settings({ ...form, nodeBootLogs: false });
    expect(off).toHaveProperty("nodeBootLogs", false);
    expect(settings(form)).not.toHaveProperty("nodeBootLogs");
    expect([formOf(settings(form)).nodeBootLogs, formOf(off).nodeBootLogs]).toStrictEqual([true, false]);
  });

  it("keeps the API audit log on unless it is switched off", () => {
    const off = settings({ ...form, apiAuditLog: false });
    expect(off).toHaveProperty("apiAuditLog", false);
    expect(settings(form)).not.toHaveProperty("apiAuditLog");
    expect([formOf(settings(form)).apiAuditLog, formOf(off).apiAuditLog]).toStrictEqual([true, false]);
  });

  it("keeps the cluster namespaces set through the CLI", () => {
    const saved = settings({ ...form, extraClusterNamespaces: ["team-a"] });
    expect(saved).toHaveProperty("extraClusterNamespaces", ["team-a"]);
    expect(settings(formOf(saved))).toHaveProperty("extraClusterNamespaces", ["team-a"]);
    expect(settings(form)).not.toHaveProperty("extraClusterNamespaces");
  });

  it("leaves restores unchosen where the user's apply leaves them off", () => {
    const leftOff = formOf(settings(form), true);
    expect(leftOff).toMatchObject({ etcdRestore: false });
    expect(settings(leftOff)).not.toHaveProperty("etcdRestore");
  });

  it("sends restores through the guest agent only when they are switched off", () => {
    expect(settings({ ...form, etcdRestore: false })).toHaveProperty("etcdRestore", false);
    expect(settings(form)).not.toHaveProperty("etcdRestore");
    expect([
      formOf(settings({ ...form, etcdRestore: false })).etcdRestore,
      formOf(settings(form)).etcdRestore,
    ]).toStrictEqual([false, true]);
  });

  it("sends the Headlamp sign-in only when it is switched off", () => {
    expect(settings({ ...form, headlampSignIn: false })).toHaveProperty("headlampSignIn", false);
    expect(settings(form)).not.toHaveProperty("headlampSignIn");
    expect([
      formOf(settings({ ...form, headlampSignIn: false })).headlampSignIn,
      formOf(settings(form)).headlampSignIn,
    ]).toStrictEqual([false, true]);
  });

  it("sends the Headlamp actions only when they are switched off", () => {
    expect(settings({ ...form, headlampActions: false })).toHaveProperty("headlampActions", false);
    expect(settings(form)).not.toHaveProperty("headlampActions");
    expect([
      formOf(settings({ ...form, headlampActions: false })).headlampActions,
      formOf(settings(form)).headlampActions,
    ]).toStrictEqual([false, true]);
  });

  it("names a switch that is switched back on", () => {
    const off = settings({ ...form, etcdRestore: false, headlampSignIn: false, headlampActions: false });
    expect(switchedBackOn(form, off)).toMatchObject({ etcdRestore: true, headlampSignIn: true, headlampActions: true });
    expect(switchedBackOn(formOf(off), off)).toStrictEqual(settings(formOf(off)));
    expect(switchedBackOn(form, settings(form))).toStrictEqual(settings(form));
  });

  it("passes the clusters' identity providers on, empty fields left to the defaults", () => {
    const s = settings({
      ...form,
      clusterOIDC: [
        {
          issuerURL: " https://sso.example ",
          clientID: "kubernetes",
          usernameClaim: "",
          scopes: [],
          usernamePrefix: "",
        },
      ],
    });
    expect(s.clusterOIDC).toStrictEqual([
      { issuerURL: "https://sso.example", clientID: "kubernetes", usernamePrefix: "" },
    ]);
    expect(settings(form).clusterOIDC).toBeUndefined();
    const oidc = setupFieldProblems({
      ...form,
      clusterOIDC: [{ issuerURL: "http://sso.example", clientID: "" }],
    }).clusterOIDC;
    expect(oidc).toMatch(/https/u);
    expect(oidc).toMatch(/[Cc]lient/u);
  });

  it("finds what is missing", () => {
    expect(setupProblems(form)).toStrictEqual([]);
    expect(setupProblems({ ...form, nodeAddresses: "192.0.2.11/24\n192.0.2.12/24" })).toHaveLength(1);
    expect(setupProblems({ ...form, nodeAddresses: "192.0.2.11" })).toHaveLength(1);
    expect(setupProblems({ ...form, passphrase: "short" }, true)).toStrictEqual(["Use at least 16 characters."]);
    expect(setupProblems({ ...form, nodes: [] })).toStrictEqual(["Choose at least one Proxmox VE node."]);
    expect(setupProblems({ ...form, nodes: ["pve1", "pve2"] })).toStrictEqual(["Choose no more nodes than addresses."]);
  });

  it("asks for the passphrase only where the state needs one", () => {
    expect(setupFieldProblems(form)).not.toHaveProperty("passphrase");
    expect(setupFieldProblems(form, true).passphrase).toBe("Enter the state passphrase.");
    expect(setupFieldProblems({ ...form, passphrase: "short" }, true).passphrase).toBe("Use at least 16 characters.");
    expect(setupFieldProblems({ ...form, passphrase: "correct horse battery staple" }, true)).not.toHaveProperty(
      "passphrase",
    );
  });

  it("restores the management cluster from an imported export's backups before the first apply", async () => {
    const snapshot = "20270301T120000Z-v1.36.5.db.age";
    const calls = fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: false,
          allowed: true,
          settings: settings(form),
        },
      },
      "GET /api/appliance/etcd-backups": {
        body: {
          settings: { target: "minio", everyHours: 6, keep: 28, by: "root@pam", since: "2027-03-01T12:00:00Z" },
          targets: ["minio"],
          keysStored: true,
        },
      },
      "GET /api/appliance/etcd-backups/snapshots": {
        body: { snapshots: [{ name: snapshot, time: "2027-03-01T12:00:00Z", kubernetesVersion: "v1.36.5" }] },
      },
      [`POST /api/appliance/etcd-backups/snapshots/${snapshot}/restore`]: {
        status: 202,
        body: { user: "root@pam", kind: "etcd-restore", started: "2027-03-01T19:00:00Z", state: "running", log: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("heading", { name: "Restore management cluster" });
    await user.click(await screen.findByRole("button", { name: `Restore from ${snapshot}` }));
    const dialog = within(screen.getByRole("dialog", { name: "Restore etcd snapshot" }));
    await user.click(dialog.getByRole("button", { name: "Restore" }));
    await waitFor(() =>
      expect(calls.map((c) => c.key)).toContain(`POST /api/appliance/etcd-backups/snapshots/${snapshot}/restore`),
    );
  });

  it("takes node addresses without a prefix length and sends the bridge network's", async () => {
    const routes: Record<string, Route> = {
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup": { status: 202, body: { user: "root@pam", started: "2026-01-01T00:00:00Z", state: "running" } },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const disks = await screen.findByLabelText("VM disks");
    await waitFor(() => expect(disks).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await next(user);
    expect(screen.getByRole("button", { name: "Clusters" })).toHaveAttribute("aria-current", "step");
    await next(user);
    await next(user);
    await user.click(screen.getByRole("button", { name: "Create management cluster" }));
    await waitFor(() => expect(calls.find((c) => c.key === "POST /api/setup")).toBeDefined());
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      settings: { nodeAddresses: ["192.0.2.11/24"] },
    });
  });

  it("starts on IPv6 when the uplink has no IPv4 network, and leaves a tie of uplinks to the user", async () => {
    const base = {
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
    };
    const only6 = {
      bridge: "vmbr0",
      node: "pve1",
      vlanAware: false,
      usable: true,
      cidr6: "2001:db8::5/64",
      gateway6: "2001:db8::1",
    };
    fakeServer({ ...base, "GET /api/proxmox/nodes/pve1/bridges": { body: [only6] } });
    const user = userEvent.setup({ delay: null });
    const first = render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Address families")).toHaveValue("ipv6"));
    first.unmount();

    const both = [
      { bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true, cidr: "192.0.2.5/24", gateway: "192.0.2.1" },
      {
        bridge: "vmbr1",
        node: "pve1",
        vlanAware: false,
        usable: true,
        cidr: "198.51.100.5/24",
        gateway: "198.51.100.1",
      },
    ];
    fakeServer({ ...base, "GET /api/proxmox/nodes/pve1/bridges": { body: both } });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    const bridge = await screen.findByLabelText("Bridge");
    await waitFor(() => expect(within(bridge).getByRole("option", { name: "vmbr1" })).toBeInTheDocument());
    expect(bridge).toHaveValue("");
    expect(screen.getByLabelText("Address families")).toHaveValue("ipv4");
  });

  it("gives a bare node address on a VLAN no prefix from the untagged bridge", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Gateway")).toHaveValue("192.0.2.1"));
    await user.type(screen.getByLabelText("VLAN tag"), "20");
    await user.clear(screen.getByLabelText("Gateway"));
    await user.type(screen.getByLabelText("Gateway"), "10.20.0.1");
    await user.type(screen.getByLabelText("Node addresses"), "10.20.0.11");
    await next(user);
    expect(screen.getByLabelText("Node addresses")).toHaveAccessibleDescription(
      /is not in the form 192\.0\.2\.11\/24/u,
    );
    expect(screen.getByRole("button", { name: "Network" })).toHaveAttribute("aria-current", "step");
  });

  it("starts a node without a storage named local, and a bridge not named vmbr0, from what the node has", async () => {
    const job = { user: "root@pam", started: new Date().toISOString(), state: "running", log: ["Applying"] };
    const routes: Record<string, Route> = {
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup": () => {
        routes["GET /api/setup"] = { body: { appliance: true, ready: false, allowed: true, job } };
        return { status: 202, body: job };
      },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          {
            storage: "tank",
            node: "pve1",
            shared: false,
            content: ["iso", "import", "images"],
            avail: 90,
            total: 100,
            usable: true,
          },
        ],
      },
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [
          { bridge: "lan0", node: "pve1", vlanAware: true, usable: true, cidr: "192.0.2.5/24", gateway: "192.0.2.1" },
        ],
      },
      "GET /api/proxmox/nodes/pve1/dns": { body: { servers: ["192.0.2.53"], search: "" } },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("tank"));
    expect(screen.getByLabelText("Talos image")).toHaveValue("tank");
    expect(screen.getByLabelText("Cloud-init images")).toHaveValue("tank");
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Bridge")).toHaveValue("lan0"));
    expect(screen.getByLabelText("Gateway")).toHaveValue("192.0.2.1");
    await user.type(screen.getByLabelText("VLAN tag"), "30");
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await next(user);
    await next(user);
    await next(user);
    await user.click(screen.getByRole("button", { name: "Create management cluster" }));
    await waitFor(() => expect(calls.find((c) => c.key === "POST /api/setup")).toBeDefined());
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      settings: {
        vmDatastore: "tank",
        imageDatastore: "tank",
        bootstrapDatastore: "tank",
        bridge: "lan0",
        vlan: 30,
        workloadDatastores: ["tank"],
        workloadBridges: ["lan0"],
      },
    });
  });

  it("starts the cloud-init images on a storage that allows nothing else", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [pveStorage("local", ["iso", "import", "images"]), pveStorage("kubehenge-iso", ["iso"])],
      },
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [{ bridge: "lan0", node: "pve1", vlanAware: true, usable: true }],
      },
      "GET /api/proxmox/nodes/pve1/dns": { body: { servers: [], search: "" } },
    });
    render(<App />);

    await waitFor(() => expect(screen.getByLabelText("Cloud-init images")).toHaveValue("kubehenge-iso"));
    expect(screen.getByLabelText("Talos image")).toHaveValue("local");
  });

  it("starts the cloud-init images on the one shared storage that holds ISOs", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          pveStorage("local", ["iso", "import", "images"]),
          pveStorage("kubehenge-iso", ["iso"]),
          { ...pveStorage("nas", ["iso", "images"]), shared: true, active: true },
        ],
      },
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [{ bridge: "lan0", node: "pve1", vlanAware: true, usable: true }],
      },
      "GET /api/proxmox/nodes/pve1/dns": { body: { servers: [], search: "" } },
    });
    render(<App />);

    await waitFor(() => expect(screen.getByLabelText("Cloud-init images")).toHaveValue("nas"));
  });

  it("leaves the cloud-init images to choose when several shared storages hold ISOs", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          pveStorage("local", ["iso", "import", "images"]),
          { ...pveStorage("nas", ["iso", "images"]), shared: true, active: true },
          { ...pveStorage("nas2", ["iso", "images"]), shared: true, active: true },
        ],
      },
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [{ bridge: "lan0", node: "pve1", vlanAware: true, usable: true }],
      },
      "GET /api/proxmox/nodes/pve1/dns": { body: { servers: [], search: "" } },
    });
    render(<App />);

    await waitFor(() => expect(screen.getByLabelText("Cloud-init images")).toHaveValue(""));
    expect(screen.getByLabelText("Talos image")).toHaveValue("local");
  });

  it("counts no storage as shared when no node answers", async () => {
    const calls = fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: false }] },
      "GET /api/proxmox/storages": {
        body: [
          pveStorage("local", ["iso", "import", "images"]),
          { ...pveStorage("nas", ["iso", "images"]), shared: true, active: true },
        ],
      },
    });
    render(<App />);

    await waitFor(() => expect(calls.find((c) => c.key === "GET /api/proxmox/storages")).toBeDefined());
    await act(() => Promise.resolve());
    expect(screen.getByLabelText("Cloud-init images")).toHaveValue("local");
  });

  it("keeps the cloud-init images off a shared storage that is not active", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          pveStorage("local", ["iso", "import", "images"]),
          { ...pveStorage("nas", ["iso", "images"]), shared: true, active: false },
        ],
      },
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [{ bridge: "lan0", node: "pve1", vlanAware: true, usable: true }],
      },
      "GET /api/proxmox/nodes/pve1/dns": { body: { servers: [], search: "" } },
    });
    render(<App />);

    await waitFor(() => expect(screen.getByLabelText("Talos image")).toHaveValue("local"));
    expect(screen.getByLabelText("Cloud-init images")).toHaveValue("local");
  });

  it("preselects up to three Proxmox VE nodes that answer", async () => {
    const others = ["pve2", "pve3", "pve4"];
    const routes: Record<string, Route> = {
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": {
        body: [...["pve1", ...others].map((node) => ({ node, online: true })), { node: "pve5", online: false }],
      },
    };
    for (const node of others) {
      routes[`GET /api/proxmox/nodes/${node}/bridges`] = { body: [] };
      routes[`GET /api/proxmox/nodes/${node}/dns`] = { body: { servers: [] } };
    }
    fakeServer(routes);
    render(<App />);
    const first = await screen.findByRole("checkbox", { name: "pve1" });
    await waitFor(() => expect(first).toBeChecked());
    expect(screen.getByRole("checkbox", { name: "pve2" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "pve3" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "pve4" })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: /^pve5/u })).not.toBeChecked();
  });

  it("fills the addresses of the chosen nodes and the API address from the free range, and asks for no more", async () => {
    const calls = fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": {
        body: [
          { node: "pve1", online: true },
          { node: "pve2", online: true },
        ],
      },
      "GET /api/proxmox/storages": {
        body: oneNode["GET /api/proxmox/storages"].body.flatMap((s) => [s, { ...s, node: "pve2" }]),
      },
      "GET /api/proxmox/nodes/pve2/bridges": {
        body: [
          { bridge: "vmbr0", node: "pve2", vlanAware: false, usable: true, cidr: "192.0.2.6/24", gateway: "192.0.2.1" },
        ],
      },
      "GET /api/proxmox/nodes/pve2/dns": { body: { servers: [] } },
      "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free": {
        body: { network: "192.0.2.0/24", endpoint: "192.0.2.10", addresses: "192.0.2.11-192.0.2.13", answering: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Node addresses")).toHaveValue("192.0.2.11"), {
      timeout: 3000,
    });
    expect(screen.getByLabelText("Node 2 IPv4")).toHaveValue("192.0.2.12");
    expect(screen.getByLabelText("Node 3 IPv4")).toHaveValue("192.0.2.13");
    expect(screen.getByLabelText("API address")).toHaveValue("192.0.2.10");
    expect(calls.find((c) => c.key === "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free")?.body).toMatchObject({
      nodes: 3,
    });

    await user.clear(screen.getByLabelText("API address"));
    await user.type(screen.getByLabelText("API address"), "192.0.2.50");
    await user.click(screen.getByRole("button", { name: "Placement" }));
    await user.click(screen.getByRole("checkbox", { name: "pve2" }));
    await next(user);
    expect(screen.getByLabelText("API address")).toHaveValue("192.0.2.50");
  });

  it("chooses the node count, and fills the time zone from the earlier answers", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": {
        body: { appliance: true, ready: false, allowed: true, timeServers: ["ntp1.corp.example", "192.0.2.123"] },
      },
      "GET /api/proxmox/nodes/pve1/timezone": { body: { timeZone: "Europe/Zurich" } },
      "POST /api/setup/time-zone": { body: {} },
      "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free": {
        body: { network: "192.0.2.0/24", endpoint: "192.0.2.10", addresses: "192.0.2.11-192.0.2.14", answering: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    expect(screen.getByLabelText("Time servers")).toHaveValue("ntp1.corp.example, 192.0.2.123");
    await waitFor(() => expect(screen.getByLabelText("Node addresses")).toHaveValue("192.0.2.11"), { timeout: 3000 });
    expect(screen.getByLabelText("Node count")).toHaveValue("1");
    expect(screen.queryByLabelText("Node 2 IPv4")).toBeNull();
    await user.selectOptions(screen.getByLabelText("Node count"), "3");
    await waitFor(() => expect(screen.getByLabelText("Node 3 IPv4")).toHaveValue("192.0.2.13"), { timeout: 3000 });
    expect(screen.getByLabelText("Time zone")).toHaveValue("Europe/Zurich");
    await next(user);
    expect(screen.getByRole("heading", { name: "Clusters" })).toHaveFocus();
    expect(screen.queryByLabelText("Build address")).toBeNull();
    const zone = screen.getByLabelText("Time zone");
    expect(zone).toHaveValue("Europe/Zurich");
    await user.clear(zone);
    await user.type(zone, "Mars/Base");
    expect(zone).toHaveAccessibleDescription("Choose a time zone from the list.");
    await user.clear(zone);
    await user.type(zone, "Europe/Berlin");
    expect(zone).not.toHaveAttribute("aria-invalid");
  });

  it("fills the addresses again in the network of a gateway typed over the bridge's", async () => {
    const calls = fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free": freeByGateway,
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Node addresses")).toHaveValue("192.0.2.11"), { timeout: 3000 });
    await user.clear(screen.getByLabelText("Gateway"));
    await user.type(screen.getByLabelText("Gateway"), "198.51.100.1");
    await waitFor(() => expect(screen.getByLabelText("Node addresses")).toHaveValue("198.51.100.11"), {
      timeout: 3000,
    });
    expect(screen.getByLabelText("API address")).toHaveValue("198.51.100.10");
    expect(calls.findLast((c) => c.key.endsWith("/free"))?.body).toMatchObject({ gateway: "198.51.100.1", prefix: 24 });
    await next(user);
    expect(screen.getByRole("button", { name: "Network" })).not.toHaveAttribute("aria-current", "step");
  });

  it("replaces the node of a management node that left the Proxmox VE cluster", async () => {
    window.history.replaceState(null, "", "/administration/management");
    fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/proxmox/nodes": {
        body: [
          { node: "pve1", online: true },
          { node: "pve2", online: true },
        ],
      },
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: true,
          allowed: true,
          managementMembers: [
            { name: "kubehenge-cp-0", node: "pve1", removed: false },
            { name: "kubehenge-cp-1", node: "pve3", removed: true },
            { name: "kubehenge-cp-2", node: "pve1", removed: false },
          ],
          settings: {
            nodes: ["pve1", "pve3"],
            imageDatastore: "local",
            vmDatastore: "local-lvm",
            bridge: "vmbr0",
            nodeAddresses: ["192.0.2.11/24", "192.0.2.12/24", "192.0.2.13/24"],
            apiAddress: "192.0.2.10",
            gateway: "192.0.2.1",
            dnsServers: ["192.0.2.1"],
            workloadDatastores: ["local-lvm"],
            workloadBridges: ["vmbr0"],
            bootstrapDatastore: "local",
          },
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    const second = await wizard.findByLabelText("kubehenge-cp-1");
    expect(second).toHaveValue("pve3");
    expect(within(second).getByRole("option", { name: "pve3 (removed)" })).toBeInTheDocument();
    await user.selectOptions(second, "pve2");
    expect(wizard.getByLabelText("kubehenge-cp-1")).toHaveValue("pve2");
    expect(wizard.getByLabelText("kubehenge-cp-0")).toHaveValue("pve1");
    expect(wizard.getByLabelText("kubehenge-cp-2")).toHaveValue("pve1");
  });

  it("shows a stored management cluster as it is saved, past a node that does not answer", async () => {
    window.history.replaceState(null, "", "/administration/management");
    fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/proxmox/nodes": {
        body: [
          { node: "pve1", online: true },
          { node: "pve3", online: false, fault: "HTTP 596: certificate verify failed" },
        ],
      },
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: true,
          allowed: true,
          settings: {
            nodes: ["pve1", "pve3"],
            imageDatastore: "local-lvm",
            vmDatastore: "local-lvm",
            bridge: "vmbr0",
            nodeAddresses: ["192.0.2.11/24", "192.0.2.12/24", "192.0.2.13/24"],
            apiAddress: "192.0.2.10",
            gateway: "192.0.2.1",
            dnsServers: ["192.0.2.1"],
            workloadDatastores: ["local-lvm"],
            workloadBridges: ["vmbr0"],
            bootstrapDatastore: "local",
          },
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    await waitFor(() => expect(wizard.getByLabelText("Bridge")).toHaveValue("vmbr0"));
    expect(wizard.getByLabelText("Talos image")).toHaveValue("local-lvm");
    expect(within(wizard.getByLabelText("Talos image")).getByRole("option", { name: "local" })).toBeInTheDocument();
    await user.click(wizard.getByRole("button", { name: "Apply" }));
    expect(wizard.getByText("local-lvm is not offered here. Choose another.")).toBeInTheDocument();
  });

  it("reaches Apply and every section from anywhere on the Administration page", async () => {
    window.history.replaceState(null, "", "/administration/management");
    await editStored({
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
    });
    await screen.findByRole("heading", { name: "Services" });
    expect(screen.getByRole("navigation", { name: "Sections" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Apply" }).parentElement).toHaveClass("actions-sticky");
    expect(screen.getByLabelText("VM ID range")).not.toBeVisible();
    expect(screen.getByLabelText("Proxy address")).not.toBeVisible();
    expect(screen.getByLabelText("Registry mirrors")).not.toBeVisible();
    expect(screen.getByLabelText("Site CA")).not.toBeVisible();
  });

  it("offers the Proxmox VE host's proxy as the proxy address, and keeps what is typed", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": {
        body: { appliance: true, ready: false, allowed: true, hostProxy: "http://proxy.corp.example:3128" },
      },
      "GET /api/proxmox/nodes/pve1/timezone": { body: { timeZone: "Europe/Zurich" } },
      "POST /api/proxmox/nodes/pve1/bridges/vmbr0/free": {
        body: { network: "192.0.2.0/24", endpoint: "192.0.2.10", addresses: "192.0.2.11-192.0.2.14", answering: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("Node addresses")).toHaveValue("192.0.2.11"), { timeout: 3000 });
    expect(screen.getByLabelText("Proxy address")).toHaveValue("http://proxy.corp.example:3128");
    await user.clear(screen.getByLabelText("Proxy address"));
    expect(screen.getByLabelText("Proxy address")).toHaveValue("");
  });

  it("holds Apply while a field is wrong, and asks before it applies or discards", async () => {
    window.history.replaceState(null, "", "/administration/management");
    await editStored(
      {
        nodes: ["pve1"],
        imageDatastore: "local",
        vmDatastore: "local-lvm",
        bridge: "vmbr0",
        nodeAddresses: ["192.0.2.11/24"],
        apiAddress: "192.0.2.10",
        gateway: "192.0.2.1",
        dnsServers: ["192.0.2.1"],
        workloadDatastores: ["local-lvm"],
        workloadBridges: ["vmbr0"],
        bootstrapDatastore: "local",
      },
      ["db", "web"],
    );
    const user = userEvent.setup({ delay: null });
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    const vlan = await wizard.findByLabelText("VLAN tag");
    await user.type(vlan, "99999");
    expect(wizard.getByRole("button", { name: "Apply" })).toHaveAttribute("aria-disabled", "true");
    expect(wizard.getByText("Fix what is marked above.")).toBeInTheDocument();

    await user.click(wizard.getByRole("button", { name: "Cancel" }));
    const discard = screen.getByRole("dialog", { name: "Discard changes" });
    await user.click(within(discard).getByRole("button", { name: "Keep editing" }));

    await user.clear(vlan);
    await user.click(wizard.getByRole("button", { name: "Apply" }));
    const ask = await screen.findByRole("dialog", { name: "Apply management cluster" });
    expect(ask).toHaveTextContent("Takes 10 to 20 minutes.");
    expect(ask).toHaveTextContent("Busy clusters: db, web. This may disturb them.");
  });

  it("says the site CA reaches the management cluster's downloads", async () => {
    window.history.replaceState(null, "", "/administration/management");
    await editStored({
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
    });
    const info = await screen.findByText(/^Trusted wherever no other CA is set/u);
    expect(info).toHaveTextContent("Proxmox VE does not use it.");
  });

  it("says where the site CA is in force and which node refused a certificate", async () => {
    window.history.replaceState(null, "", "/administration/management");
    fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: true,
          allowed: true,
          settings: {
            nodes: ["pve1"],
            imageDatastore: "local",
            vmDatastore: "local-lvm",
            bridge: "vmbr0",
            nodeAddresses: ["192.0.2.11/24"],
            apiAddress: "192.0.2.10",
            gateway: "192.0.2.1",
            dnsServers: ["192.0.2.1"],
            workloadDatastores: ["local-lvm"],
            workloadBridges: ["vmbr0"],
            bootstrapDatastore: "local",
          },
          siteCAPlaces: [
            { place: "Appliance", state: "In use" },
            { place: "Management nodes", state: "From the next apply" },
          ],
          siteFault: "Node 10.0.0.11 refused tuf-repo-cdn.sigstore.dev's certificate. Check the Site CA.",
          job: { kind: "apply", state: "failed", started: "2027-03-01T12:00:00Z", user: "admin@pve", lines: 0 },
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    const places = within(await screen.findByRole("list", { name: "Site CA in force" })).getAllByRole("listitem");
    expect(places.map((p) => p.textContent)).toStrictEqual([
      "Appliance: In use",
      "Management nodes: From the next apply",
    ]);
    expect(screen.getByText(/^Node 10\.0\.0\.11 refused tuf-repo-cdn\.sigstore\.dev's certificate/u)).toBeVisible();
  });

  it("shows no places without a site CA", async () => {
    window.history.replaceState(null, "", "/administration/management");
    await editStored({
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
    });
    await screen.findByLabelText("Site CA");
    expect(screen.queryByRole("list", { name: "Site CA in force" })).not.toBeInTheDocument();
  });

  it("tells users without the rights that an administrator has to set it up", async () => {
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c1" } },
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: false } },
    });
    render(<App />);
    await expect(screen.findByText("Not set up yet")).resolves.toBeInTheDocument();
  });

  it.each<[string, (user: UserEvent) => Promise<void>]>([
    ["the button", (user) => user.click(screen.getByRole("button", { name: "Create management cluster" }))],
    [
      "Enter",
      async (user) => {
        screen.getByRole("button", { name: "Create management cluster" }).focus();
        await user.keyboard("{Enter}");
      },
    ],
  ])("starts the run from %s and follows it", async (_how, submit) => {
    const job = {
      user: "root@pam",
      started: new Date().toISOString(),
      state: "running",
      log: ["Applying the management cluster"],
    };
    const routes: Record<string, Route> = {
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup": () => {
        routes["GET /api/setup"] = { body: { appliance: true, ready: false, allowed: true, job } };
        return { status: 202, body: job };
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);

    const disks = await screen.findByLabelText("VM disks");
    await waitFor(() => expect(disks).toHaveValue("local-lvm"));
    expect(screen.getByRole("button", { name: "Placement" })).toHaveAttribute("aria-current", "step");
    await next(user);
    expect(screen.getByRole("heading", { name: "Network" })).toHaveFocus();

    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    expect(screen.getByLabelText("Search domains")).toHaveValue("corp.example");
    expect(screen.getByLabelText("Bridge")).toHaveValue("vmbr0");
    expect(screen.getByLabelText("Gateway")).toHaveValue("192.0.2.1");
    const addresses = screen.getByLabelText("Node addresses");
    expect(addresses).toHaveAccessibleDescription("In 192.0.2.0/24");
    await next(user);
    expect(screen.getByRole("button", { name: "Network" })).toHaveAttribute("aria-current", "step");
    expect(addresses).toHaveAccessibleDescription("Enter 1, 3 or 5 addresses. In 192.0.2.0/24");
    expect(addresses).toHaveFocus();
    expect(screen.getByRole("button", { name: "Services" })).toBeDisabled();
    await user.type(addresses, "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await next(user);

    expect(forClusters("Storages").getByRole("checkbox", { name: "local-lvm" })).toBeChecked();
    expect(forClusters("Storages").getByRole("checkbox", { name: "local" })).not.toBeChecked();
    expect(forClusters("Bridges").getByRole("checkbox", { name: "vmbr0" })).toBeChecked();
    expect(forClusters("HA rule labels").getByRole("checkbox", { name: "Label nodes' HA rules" })).toBeChecked();
    await user.click(forClusters("Storages").getByRole("checkbox", { name: "local" }));
    expect(forClusters("Storages").getByRole("checkbox", { name: "local-lvm" })).toBeChecked();
    expect(forClusters("HA rule labels").getByRole("checkbox", { name: "Label nodes' HA rules" })).toBeChecked();
    await next(user);

    const signIn = screen.getByLabelText("Sign in as cluster-admin");
    expect(signIn).toBeChecked();
    expect(signIn).toHaveAccessibleDescription(/gets full rights in Headlamp/u);
    const actions = screen.getByLabelText("Helm and Prometheus charts");
    expect(actions).toBeChecked();
    expect(actions).toHaveAccessibleDescription(/own cluster credentials/u);
    await next(user);
    await submit(user);

    await expect(
      screen.findByRole("heading", { name: "Applying the management cluster" }),
    ).resolves.toBeInTheDocument();
    expect(screen.getByText("Starting…")).toBeInTheDocument();
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      passphrase: "",
      settings: {
        nodes: ["pve1"],
        vmDatastore: "local-lvm",
        imageDatastore: "local",
        bootstrapDatastore: "local",
        bridge: "vmbr0",
        gateway: "192.0.2.1",
        dnsServers: ["192.0.2.53", "198.51.100.53"],
        searchDomains: ["corp.example"],
        workloadDatastores: ["local-lvm", "local"],
        workloadBridges: ["vmbr0"],
      },
    });
  });

  it("sends the management VMs' MTU", async () => {
    const job = { user: "root@pam", started: new Date().toISOString(), state: "running", log: ["Applying"] };
    const routes: Record<string, Route> = {
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup": () => {
        routes["GET /api/setup"] = { body: { appliance: true, ready: false, allowed: true, job } };
        return { status: 202, body: job };
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await user.type(screen.getByLabelText("MTU"), "1279");
    await user.clear(screen.getByLabelText("MTU"));
    await user.type(screen.getByLabelText("MTU"), "1450");
    await next(user);
    await next(user);
    await next(user);
    await user.click(screen.getByRole("button", { name: "Create management cluster" }));

    await screen.findByText("Starting…");
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({ settings: { mtu: 1450 } });
  });

  it("loads the saved MTU, and leaves it empty when none is saved", () => {
    expect(formOf(settings({ ...form, mtu: "9000" })).mtu).toBe("9000");
    expect(formOf(settings(form)).mtu).toBe("");
    expect(formOf().mtu).toBe("");
    expect(settings(form)).not.toHaveProperty("mtu");
    expect(settings({ ...form, mtu: "1450" })).toMatchObject({ mtu: 1450 });
  });

  it("holds the MTU to the bounds the module takes", () => {
    for (const mtu of ["1279", "65521", "abc", "1450.5"]) {
      expect(setupFieldProblems({ ...form, mtu }).mtu).toBe("A whole number from 1280 to 65520.");
    }
    for (const mtu of ["", "1280", "65520"]) {
      expect(setupFieldProblems({ ...form, mtu }).mtu).toBeUndefined();
    }
  });

  it("sends the node the template build is given", async () => {
    const job = { user: "root@pam", started: new Date().toISOString(), state: "running", log: ["Applying"] };
    const routes: Record<string, Route> = {
      ...administrator,
      ...oneNode,
      "GET /api/proxmox/nodes": {
        body: [
          { node: "pve1", online: true },
          { node: "pve2", online: true },
        ],
      },
      "GET /api/proxmox/nodes/pve2/bridges": { body: [] },
      "GET /api/proxmox/nodes/pve2/dns": { body: { servers: [] } },
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup": () => {
        routes["GET /api/setup"] = { body: { appliance: true, ready: false, allowed: true, job } };
        return { status: 202, body: job };
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);

    const second = await screen.findByRole("checkbox", { name: "pve2" });
    await waitFor(() => expect(second).toBeChecked());
    await user.click(second);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await next(user);
    await user.click(forClusters("Bridges").getByRole("checkbox", { name: "vmbr1" }));

    expect(screen.getByLabelText("Build node")).toHaveValue("");
    await user.selectOptions(screen.getByLabelText("Build node"), "pve2");
    expect(screen.queryByLabelText("Build bridge")).toBeNull();
    expect(screen.queryByLabelText("Build VLAN")).toBeNull();
    await next(user);
    await next(user);
    await user.click(screen.getByRole("button", { name: "Create management cluster" }));

    await screen.findByText("Starting…");
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      settings: { templateRefresh: { enabled: true, node: "pve2" } },
    });
  });

  it("loads the template build's node from the saved settings", () => {
    const saved = settings({ ...form, refreshNode: "pve2" });
    expect(saved.templateRefresh).toMatchObject({ node: "pve2" });
    expect(formOf(saved)).toMatchObject({ refreshNode: "pve2" });
    expect(formOf(settings(form))).toMatchObject({ refreshNode: "" });
  });

  it.each([
    ["a node without a search domain", { servers: ["192.0.2.53"], search: "" }, ""],
    ["a node with one", { servers: ["192.0.2.53"], search: "corp.example" }, "corp.example"],
  ])("prefills Search domains from %s", async (_kind, dns, expected) => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/proxmox/nodes/pve1/dns": { body: dns },
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const disks = await screen.findByLabelText("VM disks");
    await waitFor(() => expect(disks).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53"));
    expect(screen.getByLabelText("Search domains")).toHaveValue(expected);
  });

  it("keeps Search domains as the user left them", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const disks = await screen.findByLabelText("VM disks");
    await waitFor(() => expect(disks).toHaveValue("local-lvm"));
    await next(user);
    const search = screen.getByLabelText("Search domains");
    await waitFor(() => expect(search).toHaveValue("corp.example"));
    await user.clear(search);
    expect(search).toHaveValue("");
    await user.type(search, "lab.example");
    expect(search).toHaveValue("lab.example");
  });

  it("lists VNets with their alias and zone and sends the one chosen as zone/vnet", async () => {
    const job = { user: "root@pam", started: new Date().toISOString(), state: "running", log: ["Applying"] };
    const routes: Record<string, Route> = {
      ...administrator,
      ...oneNode,
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [
          { bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true, cidr: "192.0.2.5/24", gateway: "192.0.2.1" },
          { bridge: "web", node: "pve1", vlanAware: false, usable: true, zone: "evpn1", alias: "Web tier" },
        ],
      },
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup": () => {
        routes["GET /api/setup"] = { body: { appliance: true, ready: false, allowed: true, job } };
        return { status: 202, body: job };
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    const bridge = screen.getByLabelText("Bridge");
    await waitFor(() =>
      expect(within(bridge).getByRole("option", { name: "web (Web tier), zone evpn1" })).toBeInTheDocument(),
    );
    await user.selectOptions(bridge, "evpn1/web");
    await user.clear(screen.getByLabelText("Gateway"));
    await user.type(screen.getByLabelText("Gateway"), "192.0.2.1");
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await next(user);

    expect(forClusters("Bridges").getByRole("checkbox", { name: "web (Web tier), zone evpn1" })).toBeChecked();
    expect(forClusters("Bridges").getByRole("checkbox", { name: "vmbr0" })).not.toBeChecked();
    await next(user);
    await next(user);
    await user.click(screen.getByRole("button", { name: "Create management cluster" }));

    await screen.findByText("Starting…");
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      settings: { bridge: "evpn1/web", workloadBridges: ["evpn1/web"] },
    });
  });

  it.each<
    [string, { findings: { errors: string[]; warnings: string[] }; message: string; disabled: boolean; reason: string }]
  >([
    [
      "errors",
      {
        findings: { errors: ["Address 192.0.2.11 answers already."], warnings: [] },
        message: "Address 192.0.2.11 answers already.",
        disabled: true,
        reason: "Fix the errors above to create.",
      },
    ],
    [
      "warnings",
      {
        findings: { errors: [], warnings: ["3 management VMs share 1 Proxmox VE node."] },
        message: "3 management VMs share 1 Proxmox VE node.",
        disabled: false,
        reason: "",
      },
    ],
  ])("lets %s decide whether Apply is possible", async (_kind, { findings, message, disabled, reason }) => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup/check": { body: findings },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const disks = await screen.findByLabelText("VM disks");
    await waitFor(() => expect(disks).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await next(user);
    await next(user);
    await next(user);

    const create = screen.getByRole("button", { name: "Create management cluster" });
    await expect(screen.findByText(message)).resolves.toBeInTheDocument();
    expect(create).toHaveProperty("disabled", disabled);
    expect(create).toHaveAccessibleDescription(reason);
  });

  it("shows a storage's fault beside its field and the shared nodes beside the nodes, with no Back on the first step", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "POST /api/setup/check": {
        body: {
          errors: [
            "Storage local-lvm is not active on node pve1. Check its connection there, or choose another storage.",
          ],
          warnings: ["3 management VMs share 1 Proxmox VE node. Choose 3 nodes."],
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await user.click(screen.getByRole("button", { name: "Back" }));
    await expect(screen.findByText(/^Storage local-lvm is not active on node pve1/u)).resolves.toBeInTheDocument();
    expect(fieldOf(screen.getByLabelText("VM disks"))).toHaveTextContent(/not active on node pve1/u);
    expect(screen.getByText(/^3 management VMs share 1 Proxmox VE node/u)).toBeInTheDocument();
  });

  it("warns of a DNS server outside the network a changed gateway gives", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    expect(screen.queryByText(/^Outside /u)).toBeNull();
    const gateway = screen.getByLabelText("Gateway");
    await user.clear(gateway);
    await user.type(gateway, "203.0.113.1");
    expect(screen.getByText("Outside 203.0.113.0/24: 192.0.2.53, 198.51.100.53")).toBeInTheDocument();
    expect(screen.getByLabelText("Node addresses")).toHaveAccessibleDescription("In 203.0.113.0/24");
  });

  it("reviews placement, addresses and storage before the cluster is created", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await next(user);
    await next(user);
    await next(user);
    expect(screen.getByRole("button", { name: "Review" })).toHaveAttribute("aria-current", "step");
    expect(screen.getByText("192.0.2.10")).toBeInTheDocument();
    expect(screen.getAllByText("local-lvm").length).toBeGreaterThan(0);
    expect(screen.getByRole("heading", { name: "Network" })).toBeInTheDocument();
    expect(screen.getByText("Defaults", { selector: "summary" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create management cluster" })).toBeInTheDocument();
  });

  it("offers a jump to the review once every step is right, and Create from there", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: false,
          allowed: true,
          managementVM: { cores: 4, memoryMiB: 4096, diskGiB: 32 },
        },
      },
      "GET /api/appliance/upgrades": {
        body: {
          appliance: true,
          version: "0.1.0",
          available: [],
          settings: { policy: "off", hour: 3, timeZone: "UTC" },
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    await waitFor(() => expect(screen.getByLabelText("DNS servers")).toHaveValue("192.0.2.53, 198.51.100.53"));
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await user.click(screen.getByRole("button", { name: "Back" }));
    await user.click(screen.getByRole("button", { name: "Skip to review" }));
    expect(screen.getByRole("button", { name: "Review" })).toHaveAttribute("aria-current", "step");
    expect(screen.queryByRole("button", { name: "Skip to review" })).not.toBeInTheDocument();
    expect(screen.getByText("1 × 4 vCPU, 4 GiB memory, 32 GiB disk")).toBeVisible();
    const policy = await screen.findByText("Automatic upgrades", { selector: "dt" });
    expect(policy.nextElementSibling).toHaveTextContent("Off");
  });

  it("offers the management cluster only what every chosen node has, and clusters what any node has", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
      "GET /api/proxmox/nodes": {
        body: [
          { node: "pve1", online: true },
          { node: "pve2", online: true },
        ],
      },
      "GET /api/proxmox/storages": {
        body: [
          { storage: "local-lvm", node: "pve1", shared: false, content: ["images"], avail: 0, total: 0, usable: true },
          { storage: "local-lvm", node: "pve2", shared: false, content: ["images"], avail: 0, total: 0, usable: true },
          { storage: "fast", node: "pve1", shared: false, content: ["images"], avail: 0, total: 0, usable: true },
          {
            storage: "local",
            node: "pve1",
            shared: false,
            content: ["iso", "import"],
            avail: 0,
            total: 0,
            usable: true,
          },
          {
            storage: "local",
            node: "pve2",
            shared: false,
            content: ["iso", "import"],
            avail: 0,
            total: 0,
            usable: true,
          },
        ],
      },
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [
          { bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true },
          { bridge: "vmbr1", node: "pve1", vlanAware: false, usable: true },
        ],
      },
      "GET /api/proxmox/nodes/pve2/bridges": {
        body: [{ bridge: "vmbr0", node: "pve2", vlanAware: false, usable: true }],
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const second = await screen.findByRole("checkbox", { name: "pve2" });
    await waitFor(() => expect(second).toBeChecked());
    await user.click(second);
    const disks = await screen.findByLabelText("VM disks");
    await waitFor(() => expect(within(disks).getByRole("option", { name: "fast" })).toBeInTheDocument());
    await user.selectOptions(disks, "fast");
    await next(user);
    const bridge = screen.getByLabelText("Bridge");
    await waitFor(() => expect(within(bridge).getByRole("option", { name: "vmbr1" })).toBeInTheDocument());
    expect(bridge).toHaveValue("");
    await user.selectOptions(bridge, "vmbr1");

    await user.click(screen.getByRole("button", { name: "Back" }));
    await user.click(screen.getByRole("checkbox", { name: "pve2" }));
    expect(screen.queryByRole("option", { name: "fast" })).not.toBeInTheDocument();
    expect(screen.getByRole("option", { name: "local-lvm" })).toBeInTheDocument();
    expect(screen.getByLabelText("VM disks")).toHaveValue("");
    await user.selectOptions(screen.getByLabelText("VM disks"), "local-lvm");
    await next(user);
    expect(screen.queryByRole("option", { name: "vmbr1" })).not.toBeInTheDocument();
    expect(screen.getByLabelText("Bridge")).toHaveValue("");
    await user.selectOptions(screen.getByLabelText("Bridge"), "vmbr0");
    await user.type(screen.getByLabelText("Node addresses"), "192.0.2.11/24");
    await user.type(screen.getByLabelText("API address"), "192.0.2.10");
    await user.type(screen.getByLabelText("Gateway"), "192.0.2.1");
    await user.type(screen.getByLabelText("DNS servers"), "192.0.2.1");
    await next(user);

    expect(forClusters("Bridges").getByRole("checkbox", { name: "vmbr1" })).toHaveAccessibleDescription("(on pve1)");
    expect(forClusters("Bridges").getByRole("checkbox", { name: "vmbr0" })).toHaveAccessibleDescription(
      "(on pve1, pve2)",
    );
    expect(forClusters("Storages").getByRole("checkbox", { name: "fast" })).toHaveAccessibleDescription("(on pve1)");
  });

  it("checks addresses as the appliance does", () => {
    const problemsOf = (f: Partial<SetupForm>): ReturnType<typeof setupFieldProblems> =>
      setupFieldProblems({ ...form, ...f });
    expect(problemsOf({ gateway: "gw" }).gateway).toBe("Enter an IPv4 address.");
    expect(problemsOf({ nodeAddresses: "192.0.2.0/24" }).nodeAddresses).toMatch(/a network or broadcast address/u);
    expect(problemsOf({ nodeAddresses: "198.51.100.11/24" }).nodeAddresses).toMatch(/outside the gateway's network/u);
    expect(
      problemsOf({ nodeAddresses: "192.0.2.11/24 192.0.2.11/24 192.0.2.12/24", nodes: ["pve1"] }).nodeAddresses,
    ).toMatch(/listed twice/u);
    expect(problemsOf({ apiAddress: "192.0.2.11" }).apiAddress).toMatch(/unused/u);
    expect(problemsOf({ apiAddress: "198.51.100.10" }).apiAddress).toBe("Use an address in the nodes' network.");
    expect(problemsOf({ dnsServers: "dns.example" }).dnsServers).toBe("Enter IP addresses only.");
    expect(problemsOf({ dnsServers: "2001:db8::53" }).dnsServers).toBe("Enter IPv4 addresses only.");
    expect(problemsOf({ searchDomains: "corp.example, example.org" }).searchDomains).toBeUndefined();
    expect(problemsOf({ searchDomains: "corp example." }).searchDomains).toBe("Enter domain names like corp.example");
    expect(problemsOf({ searchDomains: "a b c d e f g" }).searchDomains).toBe("At most 6 domains");
    expect(settings({ ...form, searchDomains: "corp.example example.org" }).searchDomains).toStrictEqual([
      "corp.example",
      "example.org",
    ]);
    expect(settings(form)).not.toHaveProperty("searchDomains");
    expect(problemsOf({ vlan: "4095" }).vlan).toBe("A whole number from 1 to 4094.");
    expect(problemsOf({ podSubnets: "10.244.0.0/16, 10.245.0.1/16" }).podSubnets).toMatch(
      /^10.245.0.1\/16 is not a network address/u,
    );
    expect(problemsOf({ mirrors: "ghcr.io=mirror:5000" }).mirrors).toMatch(/^ghcr.io=mirror:5000 is not in the form/u);
    expect(problemsOf({ mirrors: "ghcr.io=https://mirror.example:5000/v2" }).mirrors).toBeUndefined();
    const was = settings(form);
    expect(setupFieldProblems({ ...form, nodeAddresses: "192.0.2.12/24" }, false, was).nodeAddresses).toMatch(
      /^Keep 192.0.2.11\/24 first/u,
    );
    expect(
      setupFieldProblems({ ...form, nodeAddresses: "192.0.2.11/24 192.0.2.12/24 192.0.2.13/24" }, false, was)
        .nodeAddresses,
    ).toBeUndefined();
  });

  it("takes 1, 3 or 5 node addresses and refuses other counts", () => {
    for (const n of [1, 3, 5]) {
      expect(
        setupFieldProblems({ ...form, nodeAddresses: addressesOf(n, "192.0.2.") }, true).nodeAddresses,
      ).toBeUndefined();
    }
    for (const n of [0, 2, 4, 6]) {
      expect(setupFieldProblems({ ...form, nodeAddresses: addressesOf(n, "192.0.2.") }, true).nodeAddresses).toBe(
        "Enter 1, 3 or 5 addresses.",
      );
    }
  });

  it("takes 5 IPv6 node addresses and holds them to IPv4's count", () => {
    const five = {
      ...form,
      ...dualStack,
      nodeAddresses: addressesOf(5, "192.0.2."),
      nodeAddresses6: six(5),
      nodes: ["pve1"],
    };
    expect(setupFieldProblems(five, true).nodeAddresses6).toBeUndefined();
    expect(setupFieldProblems({ ...five, nodeAddresses6: six(3) }, true).nodeAddresses6).toBe(
      "Enter as many IPv6 as IPv4 addresses.",
    );
    expect(setupFieldProblems({ ...five, nodeAddresses6: six(4) }, true).nodeAddresses6).toBe(
      "Enter 1, 3 or 5 addresses.",
    );
  });

  it("lets an existing management cluster grow to 3 or 5 after its nodes", () => {
    for (const [was, now] of [
      [1, 3],
      [1, 5],
      [3, 5],
    ] as const) {
      const kept = settings({ ...form, nodeAddresses: addressesOf(was, "192.0.2.") });
      expect(
        setupFieldProblems({ ...form, nodeAddresses: addressesOf(now, "192.0.2.") }, false, kept).nodeAddresses,
      ).toBeUndefined();
    }
    const kept = settings({ ...form, nodeAddresses: addressesOf(5, "192.0.2.") });
    expect(
      setupFieldProblems({ ...form, nodeAddresses: addressesOf(3, "192.0.2.") }, false, kept).nodeAddresses,
    ).toMatch(/^Keep 192.0.2.11\/24, /u);
  });

  it("sends and reads back the network of each family choice", () => {
    expect(settings(form)).not.toHaveProperty("ipFamilies");
    expect(settings(form)).not.toHaveProperty("nodeAddressesIPv6");
    const saved = settings({ ...form, ...dualStack });
    expect(saved).toMatchObject({
      ipFamilies: ["IPv6", "IPv4"],
      nodeAddresses: ["192.0.2.11/24"],
      gateway: "192.0.2.1",
      nodeAddressesIPv6: ["2001:db8::11/64"],
      gatewayIPv6: "2001:db8::1",
      apiAddress: "2001:db8::10",
    });
    expect(formOf(saved)).toMatchObject({
      families: "ipv6-ipv4",
      nodeAddresses6: "2001:db8::11/64",
      gateway6: "2001:db8::1",
    });
    expect(settings({ ...form, ...ipv6Only, gateway: "192.0.2.1" })).toMatchObject({
      ipFamilies: ["IPv6"],
      nodeAddresses: [],
      gateway: "",
      nodeAddressesIPv6: ["2001:db8::11/64"],
    });
  });

  it("checks each family's addresses as the appliance does", () => {
    expect(network(dualStack)).toStrictEqual({});
    expect(network(ipv6Only)).toStrictEqual({});
    expect(network({ ...ipv6Only, gateway: "nonsense", nodeAddresses: "" })).toStrictEqual({});
    expect(network({ ...ipv6Only, nodeAddresses6: "192.0.2.11/24" }).nodeAddresses6).toBe(
      "192.0.2.11/24 is not in the form 2001:db8::11/64.",
    );
    expect(network({ ...ipv6Only, nodeAddresses6: "2001:db8::/64" }).nodeAddresses6).toBe(
      "2001:db8::/64 is its network's own address.",
    );
    expect(network({ ...ipv6Only, nodeAddresses6: "2001:db9::11/64" }).nodeAddresses6).toMatch(
      /outside the gateway's network/u,
    );
    expect(network({ ...ipv6Only, gateway6: "fe80::1" })).toStrictEqual({});
    expect(network({ ...ipv6Only, gateway6: "192.0.2.1" }).gateway6).toBe("Enter an IPv6 address.");
    expect(network({ ...ipv6Only, apiAddress: "192.0.2.10" }).apiAddress).toBe("Enter an IPv6 address.");
    expect(network({ ...ipv6Only, apiAddress: "2001:db8::11" }).apiAddress).toMatch(/unused/u);
    expect(network({ ...ipv6Only, dnsServers: "192.0.2.53" }).dnsServers).toBe("Enter IPv6 addresses only.");
    expect(network({ ...dualStack, dnsServers: "192.0.2.53" }).dnsServers).toBe("Add an IPv6 DNS server too.");
    expect(network({ ...dualStack, apiAddress: "192.0.2.10" }).apiAddress).toBe("Enter an IPv6 address.");
    expect(
      network({ ...dualStack, nodeAddresses: "192.0.2.11/24 192.0.2.12/24 192.0.2.13/24", nodes: ["pve1"] })
        .nodeAddresses6,
    ).toBe("Enter as many IPv6 as IPv4 addresses.");
    expect(network({ ...ipv6Only, nodeAddresses: "", nodes: ["pve1", "pve2"] }).nodes).toBe(
      "Choose no more nodes than addresses.",
    );
  });

  it("keeps a management cluster's IPv6 addresses and families", () => {
    const was = settings({ ...form, ...dualStack });
    expect(
      setupFieldProblems({ ...form, ...dualStack, nodeAddresses6: "2001:db8::12/64" }, false, was).nodeAddresses6,
    ).toBe("Keep 2001:db8::11/64 first and add new addresses after.");
    expect(addressRows(was)).toStrictEqual([
      ["Address families", "Dual stack, IPv6 primary"],
      ["IPv4 node addresses", "192.0.2.11/24"],
      ["IPv6 node addresses", "2001:db8::11/64"],
      ["API address", "2001:db8::10"],
      ["IPv4 gateway", "192.0.2.1"],
      ["IPv6 gateway", "2001:db8::1"],
    ]);
    expect(addressRows(settings(form)).map(([label]) => label)).toStrictEqual([
      "Node addresses",
      "API address",
      "Gateway",
    ]);
  });

  it("shows the fields of the families chosen", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await waitFor(() => expect(screen.getByLabelText("VM disks")).toHaveValue("local-lvm"));
    await next(user);
    const families = screen.getByLabelText("Address families");
    expect(families).toHaveValue("ipv4");
    expect(screen.getByLabelText("Gateway")).toHaveValue("192.0.2.1");
    expect(screen.queryByLabelText("IPv6 node addresses")).toBeNull();
    expect(screen.queryByLabelText("IPv4 node addresses")).toBeNull();
    await user.selectOptions(families, "Dual stack, IPv6 primary");
    expect(screen.getByLabelText("IPv6 node addresses")).toHaveAccessibleDescription("In 2001:db8::/64");
    expect(screen.getByLabelText("IPv6 gateway")).toHaveValue("2001:db8::1");
    expect(screen.getByLabelText("IPv4 gateway")).toHaveValue("192.0.2.1");
    expect(screen.queryByLabelText("Gateway")).toBeNull();
    await user.selectOptions(families, "IPv6");
    expect(screen.getByLabelText("Node addresses")).toHaveAccessibleDescription("In 2001:db8::/64");
    expect(screen.getByLabelText("Gateway")).toHaveValue("2001:db8::1");
    expect(screen.queryByLabelText("IPv4 gateway")).toBeNull();
    expect(screen.queryByLabelText("IPv6 gateway")).toBeNull();
    expect(screen.getByLabelText("DNS servers")).toHaveValue("2001:db8::53");
  });

  it("follows a run that has logged nothing yet", async () => {
    withJob({ user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running", log: null });
    render(<App />);
    await expect(
      screen.findByRole("heading", { name: "Applying the management cluster" }),
    ).resolves.toBeInTheDocument();
  });

  it("cancels a run once confirmed, and keeps it running when not", async () => {
    const job = {
      user: "root@pam",
      kind: "apply",
      started: new Date().toISOString(),
      state: "running",
      log: ["Applying"],
    };
    const calls = fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true, job } },
      "POST /api/setup/cancel": { status: 204 },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Cancel" }));
    let dialog = within(screen.getByRole("dialog", { name: "Cancel the apply?" }));
    await user.click(dialog.getByRole("button", { name: "Keep running" }));
    expect(calls.map((c) => c.key)).not.toContain("POST /api/setup/cancel");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    dialog = within(screen.getByRole("dialog", { name: "Cancel the apply?" }));
    await user.click(dialog.getByRole("button", { name: "Cancel run" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("POST /api/setup/cancel"));
    await expect(screen.findByRole("button", { name: "Cancelling…" })).resolves.toBeDisabled();
  });

  it("shows a refused cancel in the dialog", async () => {
    const job = {
      user: "root@pam",
      kind: "apply",
      started: new Date().toISOString(),
      state: "running",
      log: ["Applying"],
    };
    fakeServer({
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true, job } },
      "POST /api/setup/cancel": {
        status: 409,
        body: { error: "no apply or removal of the management cluster is running" },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Cancel" }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Cancel run" }));
    await expect(screen.findByText(/No apply or removal/u)).resolves.toBeInTheDocument();
  });

  it("copies and saves the log of a run, and of a failed one", async () => {
    const started = "2026-01-01T10:20:30Z";
    const job = { user: "root@pam", kind: "apply", started, state: "running", log: ["one", "two"] };
    const routes: Record<string, Route> = {
      ...administrator,
      "GET /api/setup": { body: { appliance: true, ready: false, allowed: true, job } },
    };
    fakeServer(routes);
    const blobs: Blob[] = [];
    const names: string[] = [];
    vi.stubGlobal(
      "URL",
      Object.assign(URL, {
        createObjectURL: (b: Blob) => {
          blobs.push(b);
          return "blob:log";
        },
        revokeObjectURL: vi.fn<() => void>(),
      }),
    );
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function saveClick(
      this: HTMLAnchorElement,
    ) {
      names.push(this.download);
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Copy log" }));
    await expect(navigator.clipboard.readText()).resolves.toBe("one\ntwo\n");
    expect(screen.getByRole("button", { name: "Copied" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Download log" }));
    expect(names).toStrictEqual(["apply-2026-01-01T10-20-30Z.log"]);
    await expect(blobs[0]?.text()).resolves.toBe("one\ntwo\n");
    click.mockRestore();
    vi.unstubAllGlobals();
  });

  it("saves the whole log of a run that is longer than what the page shows", async () => {
    const started = "2026-01-01T10:20:30Z";
    const job = { user: "root@pam", kind: "apply", started, state: "running", log: ["two"], lines: 2 };
    const status = { appliance: true, ready: false, allowed: true, job };
    fakeServer({
      ...administrator,
      "GET /api/setup": { body: status },
      "GET /api/setup?log=all": { body: { ...status, job: { ...job, log: ["one", "two"] } } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Copy log" }));
    await expect(navigator.clipboard.readText()).resolves.toBe("one\ntwo\n");
  });

  it("says why the whole log could not be read", async () => {
    await copyALongLog({ status: 500, body: { error: "no log today" } });
    await expect(screen.findByText("no log today")).resolves.toBeInTheDocument();
  });

  it("keeps the shown run's lines when a newer run has replaced it", async () => {
    await copyALongLog({ body: { job: { started: "2026-01-02T00:00:00Z", log: ["newer"] } } });
    await expect(screen.findByRole("button", { name: "Copied" })).resolves.toBeInTheDocument();
    await expect(navigator.clipboard.readText()).resolves.toBe("two\n");
  });

  it("offers the log of a failed run, cancelled or not", async () => {
    withJob({
      user: "root@pam",
      kind: "apply",
      started: "2026-01-01T10:20:30Z",
      state: "failed",
      error: "the run was cancelled, so run it again: tofu apply: signal: interrupt",
      log: ["Cancelled by root@pam"],
    });
    render(<App />);
    const label = await screen.findByText("Last run failed");
    const failed = label.closest("[role=alert]");
    expect(failed).toHaveTextContent("was cancelled");
    expect(screen.queryByRole("button", { name: "Cancel" })).not.toBeInTheDocument();
    await userEvent.setup({ delay: null }).click(screen.getByText("Details"));
    expect(screen.getByRole("button", { name: "Copy log" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Download log" })).toBeInTheDocument();
  });

  it("shows the end of a failed run's log once Details opens, and keeps a later scroll", async () => {
    const sizes = { scrollHeight: 0, clientHeight: 100 };
    Object.defineProperty(HTMLElement.prototype, "scrollHeight", { configurable: true, get: () => sizes.scrollHeight });
    Object.defineProperty(HTMLElement.prototype, "clientHeight", { configurable: true, get: () => sizes.clientHeight });
    try {
      withJob({
        user: "root@pam",
        kind: "apply",
        started: "2026-01-01T10:20:30Z",
        state: "failed",
        error: "tofu apply: exit status 1",
        log: ["one", "two"],
      });
      render(<App />);
      const user = userEvent.setup({ delay: null });
      const summary = await screen.findByText("Details");
      const log = screen.getByRole("region", { name: "Log", hidden: true });
      expect(log).toHaveClass("confirm");
      sizes.scrollHeight = 500;
      await user.click(summary);
      await waitFor(() => expect(log.scrollTop).toBe(500));
      log.scrollTop = 100;
      log.dispatchEvent(new Event("scroll"));
      await user.click(summary);
      await user.click(summary);
      expect(log.scrollTop).toBe(100);
    } finally {
      Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
      Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    }
  });

  it("says in plain words that a refused clipboard took no log", async () => {
    withJob({
      user: "root@pam",
      kind: "apply",
      started: "2026-01-01T10:20:30Z",
      state: "failed",
      log: ["one"],
    });
    const user = userEvent.setup({ delay: null });
    const refusal = new DOMException("Write permission denied.", "NotAllowedError");
    const write = vi.spyOn(navigator.clipboard, "write").mockRejectedValue(refusal);
    const writeText = vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(refusal);
    render(<App />);
    await user.click(await screen.findByText("Details"));
    await user.click(screen.getByRole("button", { name: "Copy log" }));
    await expect(screen.findByText("Log not copied. Download it instead.")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Copied" })).not.toBeInTheDocument();
    write.mockRestore();
    writeText.mockRestore();
  });

  it("names the stages of a run under way, with the count of what the apply has changed", async () => {
    withJob({
      user: "root@pam",
      kind: "apply",
      started: new Date().toISOString(),
      state: "running",
      log: ["module.talos: Creating..."],
      stages: [
        { name: "Prepare", state: "done" },
        { name: "Plan", state: "done" },
        { name: "Apply", state: "running", done: 2, total: 14, awaits: "cert-manager 1m0s" },
        { name: "Finish", state: "waiting" },
      ],
    });
    render(<App />);
    const steps = await screen.findByRole("list", { name: "Steps" });
    expect(
      within(steps)
        .getAllByRole("listitem")
        .map((s) => s.className),
    ).toStrictEqual(["stage stage-done", "stage stage-done", "stage stage-running", "stage stage-waiting"]);
    expect(within(steps).getByText("2 of 14, cert-manager 1m0s")).toBeInTheDocument();
  });

  it("shows a failed run without a log", async () => {
    withJob({
      user: "root@pam",
      kind: "remove",
      started: new Date().toISOString(),
      state: "failed",
      error: "wrong passphrase",
      log: null,
    });
    render(<App />);
    const label = await screen.findByText("Last run failed");
    const alert = label.closest("[role=alert]");
    expect(alert).toHaveTextContent("wrong passphrase");
  });

  it("offers to take over when a newer state changed the management cluster", async () => {
    withJob({
      user: "root@pam",
      automatic: true,
      kind: "apply",
      started: new Date().toISOString(),
      state: "failed",
      error: "this appliance's state is from apply 2, and the management cluster is at apply 3",
      stale: { local: 2, cluster: 3 },
      log: [],
    });
    render(<App />);
    const alert = await screen.findByText(/A newer state changed the management cluster\./u);
    expect(alert).toHaveTextContent("This appliance's state is from apply 2.");
    expect(within(alert).getByRole("button", { name: "Take over…" })).toBeInTheDocument();
    expect(screen.queryByText(/retries at the next upgrade hour/u)).not.toBeInTheDocument();
  });

  it("warns administrators of a certificate about to run out, and no one long before", async () => {
    certificateIn(10);
    const { unmount } = render(<App />);
    await expect(screen.findByText(/certificate expires on/u)).resolves.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Certificates" })).toHaveAttribute("href", "/administration/certificates");
    unmount();

    certificateIn(300);
    render(<App />);
    await expect(screen.findByRole("link", { name: "Administration" })).resolves.toBeInTheDocument();
    expect(screen.queryByText(/certificate expires on/u)).not.toBeInTheDocument();
  });

  it("warns administrators that the appliance's address moved away from its certificate's", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: true,
          allowed: true,
          applianceVMID: 105,
          addressMoved: { from: ["192.0.2.40"], to: ["192.0.2.41"] },
        },
      },
      "GET /api/clusters": { body: [] },
    });
    render(<App />);
    const alert = await screen.findByText(/Appliance address moved from 192\.0\.2\.40 to 192\.0\.2\.41\./u);
    expect(within(alert).getByRole("link", { name: "Certificates" })).toHaveAttribute(
      "href",
      "/administration/certificates",
    );
  });

  it("reconnects with the state passphrase once the token has run out", async () => {
    const calls = fakeServer({
      ...administrator,
      "GET /api/setup": {
        body: { appliance: true, ready: true, allowed: true, passphrase: true, tokenRefused: true },
      },
      "GET /api/clusters": { body: [] },
      "POST /api/setup/reconnect": { status: 204 },
    });
    // React reports a dialog nested in a paragraph only on the console.
    const consoleErrors = vi.spyOn(console, "error");
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Reconnect…" }));
    const dialog = within(screen.getByRole("dialog", { name: "Reconnect" }));
    expect(dialog.getByText("Gets the appliance new access to the management cluster.")).toBeInTheDocument();
    await user.type(dialog.getByLabelText("State passphrase"), "correct horse battery staple{Enter}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.map((c) => c.key)).toContain("POST /api/setup/reconnect");
    expect(consoleErrors).not.toHaveBeenCalled();
  });

  it("warns administrators that the appliance's disk fills up", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: true,
          allowed: true,
          applianceVMID: 105,
          diskFull: { usedPercent: 86, freeMiB: 1192 },
        },
      },
      "GET /api/clusters": { body: [] },
    });
    render(<App />);
    const alert = await screen.findByText(/Appliance disk 86 % full, 1\.2 GiB free\./u);
    expect(within(alert).getByText("pct resize 105 rootfs +4G")).toBeInTheDocument();
  });

  it("warns administrators that the management cluster's credentials run out", async () => {
    fakeServer({
      ...administrator,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: true,
          allowed: true,
          credentialsExpire: new Date(Date.now() - 86_400_000).toISOString(),
        },
      },
      "GET /api/clusters": { body: [] },
    });
    render(<App />);
    const warning = await screen.findByText(/Management cluster credentials expired on/u);
    expect(warning).toHaveTextContent(/Apply the settings in Administration to renew them\.$/u);
  });

  it("shows administrators that the Proxmox VE API's certificate goes unverified, and nothing when it is checked", async () => {
    window.history.replaceState(null, "", "/administration/management");
    const routes: Record<string, Route> = {
      ...administrator,
      ...administration,
      "GET /api/setup": {
        body: { appliance: true, ready: true, allowed: true, applianceVMID: 105, proxmoxInsecure: true },
      },
    };
    fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    const { unmount } = render(<App />);
    const pages = await screen.findByRole("navigation", { name: "Administration pages" });
    await user.click(within(pages).getByRole("link", { name: "Proxmox VE" }));
    await expect(screen.findByRole("heading", { name: "Connection" })).resolves.toBeInTheDocument();
    expect(window.location.pathname).toBe("/administration/proxmox");
    expect(screen.getByText("Certificate check").nextElementSibling).toHaveTextContent("Off");
    expect(screen.getByText("sh install.sh --upgrade --proxmox-ca <file>")).toBeInTheDocument();
    unmount();

    routes["GET /api/setup"] = { body: { appliance: true, ready: true, allowed: true } };
    window.history.replaceState(null, "", "/administration/proxmox");
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Connection" })).resolves.toBeInTheDocument();
    expect(screen.getByText("Certificate check").nextElementSibling).toHaveTextContent("On");
    expect(screen.queryByText(/--proxmox-ca/u)).not.toBeInTheDocument();
  });

  it("asks about the setup every few seconds only while a run goes on", async () => {
    window.history.replaceState(null, "", "/administration/management");
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const routes: Record<string, Route> = {
      ...administrator,
      ...administration,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true } },
    };
    const calls = fakeServer(routes);
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Management cluster" })).resolves.toBeInTheDocument();
    const idle = reads(calls, "GET /api/setup");
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(reads(calls, "GET /api/setup")).toBe(idle);
    routes["GET /api/setup"] = {
      body: {
        appliance: true,
        ready: true,
        allowed: true,
        job: { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running", log: [] },
      },
    };
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    expect(reads(calls, "GET /api/setup")).toBe(idle + 1);
    await act(() => vi.advanceTimersByTimeAsync(3000));
    expect(reads(calls, "GET /api/setup")).toBe(idle + 2);
  });

  it.each([
    [{ etcdRestoreOff: true }, "By hand, on with the next apply"],
    [{ etcdRestoreLeftOff: true }, "By hand, needs VM.GuestAgent.Unrestricted on /"],
  ])("says that etcd restores do not run: %o", async (flags, shown) => {
    window.history.replaceState(null, "", "/administration/backups");
    const saved = {
      nodes: ["pve1"],
      nodeAddresses: ["192.0.2.11/24"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      dnsServers: ["192.0.2.1"],
    };
    fakeServer({
      ...administrator,
      ...administration,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: saved, ...flags } },
    });
    render(<App />);
    await expect(screen.findByText(shown)).resolves.toBeInTheDocument();
  });

  it("shows the management cluster's settings and applies them again with the passphrase alone", async () => {
    window.history.replaceState(null, "", "/administration/management");
    const saved = {
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
    };
    const calls = fakeServer({
      ...administrator,
      ...administration,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: saved } },
      "POST /api/setup": {
        status: 202,
        body: { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running", log: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Management cluster" })).resolves.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Administration" })).toHaveAttribute("aria-current", "page");
    expect(document.title).toBe("Administration: Management cluster · Kubehenge");
    await expect(screen.findByText("192.0.2.11/24")).resolves.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Apply again…" }));
    const dialog = screen.getByRole("dialog", { name: "Apply settings again" });
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "POST /api/setup")?.body).toStrictEqual({
        settings: saved,
        passphrase: "",
      }),
    );

    await user.click(screen.getByRole("button", { name: "Edit" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    const sections = wizard.getAllByRole("region").filter((r) => r.classList.contains("setup-section"));
    expect(sections.map((r) => r.getAttribute("aria-label"))).toStrictEqual([
      "Placement",
      "Network",
      "Clusters",
      "Services",
    ]);
    expect(wizard.queryByRole("navigation", { name: "Steps" })).not.toBeInTheDocument();
    expect(wizard.queryByLabelText("State passphrase")).not.toBeInTheDocument();
    expect(wizard.getByLabelText("API address")).toHaveAttribute("readonly");
    expect(wizard.getByLabelText("VM disks")).toHaveValue("local-lvm");
    await user.click(wizard.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("button", { name: "Apply again…" })).toBeInTheDocument();
  });

  it("keeps the admin credentials with the management cluster, and edits the settings on a view of their own", async () => {
    fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: true,
          allowed: true,
          settings: {
            nodes: ["pve1"],
            imageDatastore: "local",
            vmDatastore: "local-lvm",
            bridge: "vmbr0",
            nodeAddresses: ["192.0.2.11/24"],
            apiAddress: "192.0.2.10",
            gateway: "192.0.2.1",
            dnsServers: ["192.0.2.1"],
            workloadDatastores: ["local-lvm"],
            workloadBridges: ["vmbr0"],
            bootstrapDatastore: "local",
          },
        },
      },
    });
    window.history.replaceState(null, "", "/administration/management");
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("button", { name: "Download admin kubeconfig" });
    expect(screen.getByRole("button", { name: "Download admin talosconfig" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /^State passphrase/u })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Danger zone" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await screen.findByRole("heading", { level: 2, name: "Edit settings" });
    expect(screen.queryByRole("heading", { name: "Health" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Download admin kubeconfig" })).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Danger zone" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await expect(screen.findByRole("button", { name: "Download admin kubeconfig" })).resolves.toBeInTheDocument();

    window.history.replaceState(null, "", "/administration/certificates");
    const pages = screen.getByRole("navigation", { name: "Administration pages" });
    await user.click(within(pages).getByRole("link", { name: "Certificates" }));
    await screen.findByRole("heading", { name: "Interface certificate" });
    expect(screen.queryByRole("button", { name: "Download admin kubeconfig" })).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /^State passphrase/u })).not.toBeInTheDocument();
  });

  it("shows the faults of the hosts' chains beside the Site CA field", async () => {
    window.history.replaceState(null, "", "/administration/management");
    const saved = {
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
    };
    const faults = [
      'factory.talos.dev, ghcr.io: Intermediate "CN=Inspect Two" is not presented. Have the device send it.',
      'registry.k8s.io: "CN=Inspect Old" expired on 2026-11-25. Renew it on the device.',
    ];
    fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: saved } },
      "POST /api/setup/check": { body: { errors: faults.map((f) => `Site CA: ${f}`), warnings: [] } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    const field = wizard.getByLabelText("Site CA");
    await waitFor(() => {
      expect(field.closest(".field")?.querySelector(".field-error")?.textContent).toBe(faults.join("\n"));
    });
    expect(field).toHaveAttribute("aria-invalid", "true");
    expect(wizard.queryByRole("alert", { name: "Errors" })).not.toBeInTheDocument();
    expect(within(fieldOf(field)).queryByRole("button", { name: /^Add /u })).not.toBeInTheDocument();
  });

  it("adds each root a host presented to the Site CA with its own button", async () => {
    window.history.replaceState(null, "", "/administration/management");
    const root = "-----BEGIN CERTIFICATE-----\nQUJD\n-----END CERTIFICATE-----\n";
    const second = "-----BEGIN CERTIFICATE-----\nR0hJ\n-----END CERTIFICATE-----\n";
    const own = "-----BEGIN CERTIFICATE-----\nREVG\n-----END CERTIFICATE-----\n";
    const saved = {
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
      siteCA: own,
    };
    fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: saved } },
      "POST /api/setup/check": {
        body: {
          errors: [
            'Site CA: ghcr.io: Chain ends at "CN=Internal-R1" (SHA-256 AB:CD). Add that root to the Site CA.',
            'Site CA: registry.k8s.io: Chain ends at "CN=Internal-R2" (SHA-256 EF:01). Add that root to the Site CA.',
          ],
          warnings: [],
          missingRoots: [
            { name: "Internal-R1", pem: root },
            { name: "Internal-R2", pem: second },
          ],
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    await user.click(await wizard.findByRole("button", { name: "Add Internal-R2" }));
    const field = wizard.getByLabelText("Site CA");
    expect(field).toHaveValue(`${own}${second}`);
    await user.click(await wizard.findByRole("button", { name: "Add Internal-R1" }));
    expect(field).toHaveValue(`${own}${second}${root}`);
  });

  it("appends roots to a Site CA without repeating one", () => {
    const a = "-----BEGIN CERTIFICATE-----\nQUJD\n-----END CERTIFICATE-----\n";
    const b = "-----BEGIN CERTIFICATE-----\nREVG\n-----END CERTIFICATE-----\n";
    expect(withRoots("", [a])).toBe(a);
    expect(withRoots(a, [a, b])).toBe(`${a}${b}`);
    expect(withRoots(a.trim(), [b])).toBe(`${a}${b}`);
  });

  it("edits the backup targets and identity providers where they are shown, not in the settings", async () => {
    window.history.replaceState(null, "", "/administration/management");
    await editStored({
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
    });
    await screen.findByRole("heading", { name: "Services" });
    expect(screen.queryByRole("heading", { name: "Backup targets" })).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Identity providers" })).not.toBeInTheDocument();
  });

  it("shows a saved proxy password as set, and replaces or removes it without ever holding it", async () => {
    window.history.replaceState(null, "", "/administration/network");
    const saved = {
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
      proxy: { url: "http://proxy.example:3128", user: "alice", passwordSet: true },
    };
    const calls = fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: saved } },
      "POST /api/setup": {
        status: 202,
        body: { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running", log: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("heading", { name: "Company network" });
    expect(screen.getByText("http://proxy.example:3128, user alice, password set")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Change Company network" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    expect(wizard.getByLabelText("Proxy user")).toBeVisible();
    expect(wizard.getByLabelText("Proxy user")).toHaveValue("alice");
    expect(wizard.getByLabelText("Proxy password")).not.toHaveAttribute("type", "password");
    expect(wizard.getByRole("button", { name: "Replace proxy password" })).toBeInTheDocument();

    await user.click(wizard.getByRole("button", { name: "Replace proxy password" }));
    expect(wizard.getByLabelText("Proxy password")).toHaveAttribute("type", "password");
    await user.click(wizard.getByRole("button", { name: "Cancel replacing proxy password" }));
    await user.click(wizard.getByRole("button", { name: "Remove proxy password" }));
    expect(wizard.getByText("Removed when you apply")).toBeInTheDocument();
    await user.click(wizard.getByRole("button", { name: "Apply" }));
    await confirmApply(user);
    await waitFor(() => expect(calls.find((c) => c.key === "POST /api/setup")).toBeDefined());
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      settings: { proxy: { url: "http://proxy.example:3128", user: "alice", clearPassword: true } },
    });
  });

  it("loads saved chart mirrors into the form and sends them back", async () => {
    window.history.replaceState(null, "", "/administration/network");
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n";
    const saved = {
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
      chartRepositories: { mirrors: { "ghcr.io": "oci://registry.example.org/ghcr" }, caBundle: pem },
    };
    const calls = fakeServer({
      ...administrator,
      ...administration,
      ...oneNode,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: saved } },
      "POST /api/setup": {
        status: 202,
        body: { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running", log: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("heading", { name: "Company network" });
    expect(screen.getByText("ghcr.io=oci://registry.example.org/ghcr")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Change Company network" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    const mirrors = wizard.getByLabelText("Chart mirrors");
    expect(mirrors).toHaveValue("ghcr.io=oci://registry.example.org/ghcr");
    expect(wizard.getByLabelText("Chart mirror certificate")).toHaveValue(pem);
    await user.type(mirrors, "{Enter}charts.example");
    await expect(wizard.findByText(/charts.example is not in the form host=/u)).resolves.toBeInTheDocument();
    await user.type(mirrors, "=https://charts.example.org/jetstack");
    expect(wizard.queryByText(/is not in the form host=/u)).not.toBeInTheDocument();
    await user.click(wizard.getByRole("button", { name: "Apply" }));
    await confirmApply(user);
    await waitFor(() => expect(calls.find((c) => c.key === "POST /api/setup")).toBeDefined());
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      settings: {
        chartRepositories: {
          mirrors: {
            "ghcr.io": "oci://registry.example.org/ghcr",
            "charts.example": "https://charts.example.org/jetstack",
          },
          caBundle: pem,
        },
      },
    });
  });

  it("switches restores through the guest agent on only once what they grant is confirmed", async () => {
    window.history.replaceState(null, "", "/administration/backups");
    const saved = {
      nodes: ["pve1"],
      imageDatastore: "local",
      vmDatastore: "local-lvm",
      bridge: "vmbr0",
      nodeAddresses: ["192.0.2.11/24"],
      apiAddress: "192.0.2.10",
      gateway: "192.0.2.1",
      dnsServers: ["192.0.2.1"],
      workloadDatastores: ["local-lvm"],
      workloadBridges: ["vmbr0"],
      bootstrapDatastore: "local",
      etcdRestore: false,
    };
    const calls = fakeServer({
      ...administrator,
      ...administration,
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings: saved } },
      "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
      "GET /api/proxmox/storages": {
        body: [
          {
            storage: "local",
            node: "pve1",
            shared: false,
            content: ["iso", "import", "images"],
            avail: 0,
            total: 0,
            usable: true,
          },
          { storage: "local-lvm", node: "pve1", shared: false, content: ["images"], avail: 0, total: 0, usable: true },
        ],
      },
      "GET /api/proxmox/nodes/pve1/bridges": {
        body: [{ bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true }],
      },
      "POST /api/setup": {
        status: 202,
        body: { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running", log: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await expect(screen.findByText("By hand")).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Change etcd in clusters" }));
    const wizard = within(screen.getByRole("region", { name: "Edit settings" }));
    const choice = wizard.getByLabelText("Restore through guest agent");

    await user.click(choice);
    let dialog = screen.getByRole("dialog", { name: "Allow guest agent restores" });
    expect(dialog).toHaveTextContent("VM.GuestAgent.Unrestricted");
    expect(dialog).toHaveTextContent("root shell");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(choice).not.toBeChecked();

    await user.click(choice);
    dialog = screen.getByRole("dialog", { name: "Allow guest agent restores" });
    await user.click(within(dialog).getByRole("button", { name: "Allow" }));
    expect(choice).toBeChecked();
    expect(calls.map((c) => c.key)).not.toContain("POST /api/setup");

    await user.click(wizard.getByRole("button", { name: "Apply" }));
    await confirmApply(user);
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("POST /api/setup"));
    expect(calls.find((c) => c.key === "POST /api/setup")?.body).toHaveProperty("settings.etcdRestore", true);
  });

  it("says so for an address with no page, and tells of an upgrade under the page", async () => {
    window.history.replaceState(null, "", "/nowhere");
    const headers = { "X-Kubehenge-Version": "0.1.0" };
    fakeServer(
      {
        "GET /api/session": { body: { user: "dev@pve", csrf: "c1" } },
        "GET /api/setup": { body: { appliance: true, ready: true, allowed: false } },
        "GET /api/clusters": { body: [] },
      },
      headers,
    );
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Page not found" })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Administration" })).not.toBeInTheDocument();
    headers["X-Kubehenge-Version"] = "0.2.0";
    await user.click(screen.getByRole("link", { name: "Go to clusters" }));
    await expect(screen.findByText(/Kubehenge upgraded to 0.2.0/u)).resolves.toBeInTheDocument();
    expect(screen.getByRole("main")).toHaveFocus();
  });

  it("shows the cluster list at /clusters too", async () => {
    window.history.replaceState(null, "", "/clusters");
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c1" } },
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: false } },
      "GET /api/clusters": { body: [] },
    });
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Clusters" })).resolves.toBeInTheDocument();
    expect(
      within(screen.getByRole("navigation", { name: "Pages" })).getByRole("link", { name: "Clusters" }),
    ).toHaveAttribute("aria-current", "page");
  });

  it("asks for the passphrase once when the state needs one", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: false,
          allowed: true,
          resumes: true,
          passphrase: true,
          settings: settings(form),
          job: {
            user: "root@pam",
            kind: "apply",
            started: new Date().toISOString(),
            state: "failed",
            error: "tofu apply: timeout",
            log: [],
          },
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit settings" }));
    const step = await screen.findByRole("button", { name: "Passphrase" });
    await waitFor(() => expect(step).toBeEnabled());
    await user.click(step);
    const passphrase = screen.getByLabelText("State passphrase");
    expect(passphrase).toHaveAttribute("autocomplete", "current-password");
    expect(screen.queryByLabelText("Repeat passphrase")).not.toBeInTheDocument();
  });

  it("shows a failed first run with Retry and Edit settings, its message behind Details", async () => {
    fakeServer({
      ...administrator,
      ...oneNode,
      "GET /api/setup": {
        body: {
          appliance: true,
          ready: false,
          allowed: true,
          settings: settings(form),
          job: {
            user: "root@pam",
            kind: "apply",
            started: new Date().toISOString(),
            state: "failed",
            error: "tofu apply: timeout",
            log: [],
          },
        },
      },
    });
    render(<App />);
    await expect(screen.findByRole("button", { name: "Retry" })).resolves.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit settings" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Next" })).not.toBeInTheDocument();
    expect(screen.getByText("tofu apply: timeout")).not.toBeVisible();
  });

  it("offers the setup again once the management cluster has been removed", async () => {
    withJob({
      user: "root@pam",
      kind: "remove",
      started: new Date().toISOString(),
      finished: new Date().toISOString(),
      state: "succeeded",
      log: ["removed"],
      leftBehind: ["Left behind in Proxmox VE: API token ann@pve!kubehenge-mcp-a"],
    });
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Set up Kubehenge" })).resolves.toBeInTheDocument();
    expect(screen.getByText(/^Management cluster removed .* by root@pam$/u)).toBeInTheDocument();
    expect(screen.getByText("Left behind in Proxmox VE: API token ann@pve!kubehenge-mcp-a")).toBeInTheDocument();
  });
});

describe("backup targets", () => {
  it("are checked as the appliance checks them", () => {
    expect(targetProblems([{ name: "store", bucket: "backups", endpoint: "https://s3.example.org" }])).toStrictEqual(
      [],
    );
    expect(
      targetProblems([
        { name: "Store", bucket: "b", endpoint: "http://s3.example.org", prefix: "/x" },
        { name: "aws", bucket: "aws-backups", region: "EU" },
      ]),
    ).toStrictEqual([
      "Backup target 1: use lowercase letters, digits and dashes.",
      "Backup target 1: enter an https:// URL, or tick Allow http.",
      "Backup target 1: use 3 to 63 lowercase letters, digits, dots and dashes.",
      "Backup target 1: use letters, digits and !_.*'()-, no folder starting with a dot, with / only between folders, at most 256.",
      "Backup target 2: enter a region like eu-central-2.",
    ]);
    expect(
      cleanTargets([{ name: "aws", bucket: "aws-backups", endpoint: "", region: " ", noChecksums: false }]),
    ).toStrictEqual([{ name: "aws", bucket: "aws-backups" }]);
  });

  it("take http only ticked, without saving a No SSE-C tick", () => {
    const lan = { name: "lan", bucket: "backups", endpoint: "http://192.0.2.10:8333" };
    expect(targetProblems([lan])).toStrictEqual(["Backup target 1: enter an https:// URL, or tick Allow http."]);
    expect(targetProblems([{ ...lan, allowHTTP: true }])).toStrictEqual([]);
    expect(cleanTargets([{ ...lan, allowHTTP: true }])).toStrictEqual([{ ...lan, allowHTTP: true }]);
  });

  it("are part of the appliance's settings", () => {
    const store = { name: "store", bucket: "backups", endpoint: "https://s3.example.org", noChecksums: true };
    const saved = settings({ ...formOf(), backupTargets: [store] });
    expect(saved.backupTargets).toStrictEqual([store]);
    expect(formOf(saved).backupTargets).toStrictEqual([store]);
    expect(settings(formOf())).not.toHaveProperty("backupTargets");
    expect(setupFieldProblems({ ...formOf(), backupTargets: [{ name: "", bucket: "backups" }] }).backupTargets).toBe(
      "Backup target 1: use lowercase letters, digits and dashes.",
    );
  });
});

const freeByGateway: Route = (body) => {
  const net = JSON.stringify(body).includes('"gateway":"198.51.100.1"') ? "198.51.100" : "192.0.2";
  return { body: { network: `${net}.0/24`, endpoint: `${net}.10`, addresses: `${net}.11`, answering: [] } };
};
