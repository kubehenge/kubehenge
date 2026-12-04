import { describe, expect, it } from "vitest";

import { emailProblems, newAlerting } from "./Alerting";
import { clusterActions } from "./cluster-paths";
import { hostnameProblem } from "./network";
import { hasBlankRow } from "./node-settings";
import { mirrorRowProblems, mirrorsOff } from "./NodeSite";
import { sizeProblem } from "./pool-machine";
import type { Cluster } from "./types";

describe("what the class refuses is refused in the form", () => {
  it("holds a machine to the most the class allows", () => {
    const min = { cores: 2, memoryMiB: 2048, diskGiB: 10 };
    expect(sizeProblem({ cores: 2, memoryMiB: 4096, diskGiB: 30 }, min)).toBeUndefined();
    expect(sizeProblem({ cores: 513, memoryMiB: 4096, diskGiB: 30 }, min)).toBe("At most 512 cores");
    expect(sizeProblem({ cores: 2, memoryMiB: 4_194_312, diskGiB: 30 }, min)).toMatch(/^At most 4096 GiB/u);
    expect(sizeProblem({ cores: 2, memoryMiB: 4096, diskGiB: 131_073 }, min)).toBe("At most 131072 GiB of disk");
  });

  it("refuses a host name with a scheme, a port or an underscore", () => {
    expect(hostnameProblem("")).toBeUndefined();
    expect(hostnameProblem("grafana.example.com")).toBeUndefined();
    for (const bad of ["https://grafana.example.com", "grafana.example.com:3000", "my_host.example", "a b"]) {
      expect(hostnameProblem(bad)).toBeDefined();
    }
  });

  it("asks an email receiver for its mail server, sender and an address", () => {
    const form = newAlerting();
    expect(emailProblems(form)).toStrictEqual({});
    form.email = { ...form.email, on: true };
    expect(Object.keys(emailProblems(form))).toStrictEqual(["smarthost", "from", "to"]);
    form.email = { ...form.email, smarthost: "mail.example.com:587", from: "a@example.com", to: "b@example.com" };
    expect(emailProblems(form)).toStrictEqual({});
  });
});

describe("what the forms say before they are sent", () => {
  it("puts a mirror's errors on its own fields and says why an empty mirror stops the button", () => {
    const row = { registry: "docker.io", endpoints: "mirror.example", caBundle: "" };
    expect(mirrorRowProblems([row, { registry: "", endpoints: "", caBundle: "" }])).toMatchObject([
      { endpoints: expect.stringMatching(/^Use http/u) as unknown },
      {},
    ]);
    const good = { ...row, endpoints: "https://mirror.example" };
    expect(mirrorsOff([good, { registry: "", endpoints: "", caBundle: "" }], true)).toBe(
      "Fill in the empty mirror or remove it",
    );
    expect(mirrorsOff([row], true)).toBe("Fix the mirror errors first");
    expect(mirrorsOff([good], true)).toBeUndefined();
  });

  it("finds a label or taint row left empty", () => {
    expect([
      hasBlankRow({ labels: [{ key: "", value: "" }], taints: [] }),
      hasBlankRow({ labels: [{ key: "a", value: "" }], taints: [] }),
    ]).toStrictEqual([true, false]);
  });
});

describe("the palette's actions on a cluster", () => {
  const base: Cluster = {
    namespace: "default",
    name: "web",
    class: "kubehenge-rke2",
    distribution: "rke2",
    version: "v1.36.5+rke2r1",
    generation: 1,
    created: "2026-01-01T00:00:00Z",
    deleting: false,
    phase: "Provisioned",
    available: true,
    conditions: [],
    controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
    workers: { desired: 2, ready: 2, available: 2, upToDate: 2 },
    workerPools: [{ name: "md-0", class: "worker", replicas: 2 }],
    variables: { backups: { enabled: true }, etcdSnapshots: { enabled: true } },
    pool: "/pool/kubehenge/default.web",
    allowed: { change: true, kubeconfig: true },
    machines: [],
  };

  it("offers adding a pool, backing up, a snapshot and a restore where they are on", () => {
    const intents = clusterActions(base).map((a) => a.intent);
    for (const want of ["addPool", "backUp", "etcdSnapshot", "restore"]) {
      expect(intents).toContain(want);
    }
  });

  it("leaves out backing up and snapshots where they are off", () => {
    const intents = clusterActions({ ...base, variables: {} }).map((a) => a.intent);
    expect(intents).toContain("addPool");
    for (const gone of ["backUp", "etcdSnapshot", "restore", "review"]) {
      expect(intents).not.toContain(gone);
    }
  });
});
